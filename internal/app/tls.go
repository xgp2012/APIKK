package app

// 自动 TLS（ACME）——lite 形态不依赖 Caddy 也能拿到证书并强制 HTTPS。
//
// 触发条件：server.auto_tls=true 且 auto_tls_domain 非空（install.sh --lite 会写入）。
// 工作方式：
//   - 证书缓存落在 server.acme_cache_dir（默认 <os.UserCacheDir>/gatehub/acme），
//     重启不重复申请，避免打爆 Let's Encrypt 的每周限额；
//   - 监听 server.addr（lite 默认 :443）时提供 TLS，HTTP-01 挑战由额外起的 :80 处理器完成；
//     :80 已被占用（如已有 Caddy/Nginx）时只走 TLS-ALPN-01，不影响主站；
//   - HTTP 请求一律 301 到 https，HSTS 只在 HTTPS 响应上由 httpapi 中间件补（此处不加，避免
//     HTTP→HTTPS 的 301 响应被缓存成 HSTS）。
//
// 未开启时行为与之前完全一致（明文 HTTP），因此本地开发与反代部署不受影响。

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"crypto/tls"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// tlsConfigured 是否需要接管 TLS。
func (a *App) tlsConfigured() bool {
	if a.Cfg == nil || !a.Cfg.Server.AutoTLS {
		return false
	}
	return strings.TrimSpace(a.Cfg.Server.AutoTLSDomain) != ""
}

// acmeCacheDir 解析证书缓存目录，必要时回退到用户缓存目录。
func (a *App) acmeCacheDir() string {
	if d := strings.TrimSpace(a.Cfg.Server.AutoTLSCacheDir); d != "" {
		return d
	}
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "gatehub", "acme")
	}
	return filepath.Join(os.TempDir(), "gatehub-acme")
}

// newACMEManager 构造 autocert 管理器（TOS 已接受、仅白名单域名可签发）。
func (a *App) newACMEManager() (*autocert.Manager, error) {
	domain := strings.ToLower(strings.TrimSpace(a.Cfg.Server.AutoTLSDomain))
	dir := a.acmeCacheDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建 ACME 证书缓存目录失败: %w", err)
	}
	// 目录含私钥：已存在时 MkdirAll 不会修正权限，这里显式收紧（Windows 上为空操作）。
	if err := os.Chmod(dir, 0o700); err != nil {
		a.Log.Warn("ACME 缓存目录权限收紧失败（请手工 chmod 700）", "dir", dir, "err", err)
	}
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(domain),
		Cache:      autocert.DirCache(dir),
		Email:      strings.TrimSpace(a.Cfg.Site.AdminEmail),
	}
	a.Log.Info("自动 TLS 已启用（ACME）", "domain", domain, "cache_dir", dir)
	return m, nil
}

// serve 启动监听：配置了自动 TLS 走 HTTPS + 可选 :80 挑战/跳转，否则明文 HTTP。
func (a *App) serve(errCh chan<- error) {
	if !a.tlsConfigured() {
		if err := a.http.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		return
	}

	m, err := a.newACMEManager()
	if err != nil {
		errCh <- err
		return
	}

	// 证书通过 GetCertificate 按需加载（autocert 内部缓存 + 续期）。
	a.http.TLSConfig = &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: m.GetCertificate,
		NextProtos:     []string{acme.ALPNProto, "h2", "http/1.1"},
	}

	// :80 用于 HTTP-01 挑战与 301 跳转；端口被占用时降级为仅 TLS-ALPN-01。
	a.startHTTPChallengeServer(m)

	if err := a.http.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
		errCh <- err
	}
}

// httpChallengeServer 保存 :80 处理器，优雅退出时一并关闭。
type httpChallengeServer struct{ srv *http.Server }

// startHTTPChallengeServer 尝试在 :80 上提供 ACME 挑战与 HTTPS 跳转。
func (a *App) startHTTPChallengeServer(m *autocert.Manager) {
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(strings.TrimSpace(a.Cfg.Server.AutoTLSDomain))
		target := "https://" + host + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	})
	srv := &http.Server{
		Addr:              ":80",
		Handler:           m.HTTPHandler(redirect),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	ln, err := net.Listen("tcp", ":80")
	if err != nil {
		a.Log.Warn(":80 不可用，仅使用 TLS-ALPN-01 完成 ACME 挑战（HTTP→HTTPS 跳转由反代负责）", "err", err)
		return
	}
	a.challenge = &httpChallengeServer{srv: srv}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			a.Log.Warn("ACME 挑战服务退出", "err", err)
		}
	}()
}

// stopHTTPChallengeServer 关闭 :80 服务（Run 退出时调用）。
func (a *App) stopHTTPChallengeServer(ctx context.Context) {
	if a.challenge == nil || a.challenge.srv == nil {
		return
	}
	if err := a.challenge.srv.Shutdown(ctx); err != nil {
		a.Log.Warn("ACME 挑战服务关闭超时", "err", err)
	}
}
