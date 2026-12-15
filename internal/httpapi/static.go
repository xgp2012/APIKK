package httpapi

// 静态站点托管：把 Nuxt 构建产物（.output/public）挂到同一进程，
// 使「单二进制 + 一个静态目录」即可对外提供站点 + 数据面 + 控制面（plan 16.1 lite 形态）。
//
// 行为：
//   - /_nuxt/** 等带内容哈希的资源 → 长缓存 + immutable；
//   - *.html 与 SPA 回退 → no-cache，保证发版后立刻生效；
//   - 未命中且看起来是页面请求（GET/HEAD、Accept 含 text/html、路径无扩展名）→ 回退 index.html；
//   - /v1、/v1beta、/api 前缀不参与静态匹配（由各自路由先命中）；
//   - 路径穿越（..、反斜杠、NUL）一律 404，隐藏文件（. 开头段）不对外。

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"
)

// mountStaticSite 在路由末尾挂载静态站点（仅在配置了 server.static_dir 时生效）。
func (s *Server) mountStaticSite(r chi.Router) {
	dir := ""
	if s.Cfg != nil {
		dir = strings.TrimSpace(s.Cfg.Server.StaticDir)
	}
	if dir == "" {
		return
	}
	abs, err := filepath.Abs(dir)
	if err != nil || !dirExists(abs) {
		if s.Log != nil {
			s.Log.Warn("静态站点目录不可用，已跳过挂载", "dir", dir, "err", errString(err))
		}
		return
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		s.serveStaticFile(abs, w, r)
	}
	r.Get("/*", handler)
	r.Head("/*", handler)
}

// dirExists 判断目录存在且确实是目录。
func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// errString 安全取错误文本（nil 安全）。
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// serveStaticFile 处理单个静态资源请求。
func (s *Server) serveStaticFile(root string, w http.ResponseWriter, r *http.Request) {
	reqPath := r.URL.Path
	if reqPath == "" || reqPath == "/" {
		reqPath = "/index.html"
	}

	// 路径穿越与隐藏文件防线：只允许干净的、无 .. 的相对路径。
	if !safeStaticPath(reqPath) {
		http.NotFound(w, r)
		return
	}

	rel := strings.TrimPrefix(path.Clean("/"+reqPath), "/")
	if rel == "" || rel == "." {
		rel = "index.html"
	}
	full := filepath.Join(root, filepath.FromSlash(rel))

	// 目标必须是 root 之下的普通文件；目录请求按 index.html 处理。
	if !strings.HasPrefix(full, root+string(os.PathSeparator)) && full != root {
		http.NotFound(w, r)
		return
	}
	st, statErr := os.Stat(full)
	if statErr != nil || st.IsDir() {
		if st != nil && st.IsDir() {
			idx := filepath.Join(full, "index.html")
			if ist, ierr := os.Stat(idx); ierr == nil && !ist.IsDir() {
				full = idx
				st = ist
			} else {
				s.staticFallback(root, w, r)
				return
			}
		} else {
			s.staticFallback(root, w, r)
			return
		}
	}

	// 缓存策略按「最终命中的文件」判定，目录请求落到 index.html 时同样 no-cache。
	finalRel, relErr := filepath.Rel(root, full)
	if relErr != nil {
		finalRel = rel
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", staticCacheControl(filepath.ToSlash(finalRel)))
	http.ServeFile(w, r, full)
}

// staticFallback SPA 回退：仅对页面导航请求返回 index.html，其余 404。
func (s *Server) staticFallback(root string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	if !wantsHTML(r) || looksLikeAsset(r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	idx := filepath.Join(root, "index.html")
	if !dirExists(root) || !fileExists(idx) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, idx)
}

// wantsHTML 判断客户端是否在请求页面（而不是脚本/图片/接口）。
func wantsHTML(r *http.Request) bool {
	accept := strings.ToLower(r.Header.Get("Accept"))
	if accept == "" {
		// 部分爬虫/健康检查不带 Accept，按页面处理更利于 SEO。
		return true
	}
	return strings.Contains(accept, "text/html") || strings.Contains(accept, "*/*")
}

// looksLikeAsset 路径最后一段是否带扩展名（视为静态资源，不做 SPA 回退）。
func looksLikeAsset(p string) bool {
	base := path.Base(strings.TrimSuffix(p, "/"))
	return path.Ext(base) != ""
}

// staticCacheControl 按资源类型给出缓存策略。
func staticCacheControl(rel string) string {
	rel = strings.ToLower(rel)
	switch {
	case strings.HasPrefix(rel, "_nuxt/"), strings.Contains(rel, "/_nuxt/"),
		strings.HasSuffix(rel, ".woff2"), strings.HasSuffix(rel, ".png"),
		strings.HasSuffix(rel, ".jpg"), strings.HasSuffix(rel, ".jpeg"),
		strings.HasSuffix(rel, ".webp"), strings.HasSuffix(rel, ".svg"),
		strings.HasSuffix(rel, ".ico"), strings.HasSuffix(rel, ".css"), strings.HasSuffix(rel, ".js"):
		return "public, max-age=31536000, immutable"
	case strings.HasSuffix(rel, ".html"), rel == "index.html":
		return "no-cache"
	default:
		return "public, max-age=3600"
	}
}

// safeStaticPath 拒绝穿越、隐藏文件与控制字符。
func safeStaticPath(p string) bool {
	if strings.Contains(p, "\x00") || strings.Contains(p, "\\") {
		return false
	}
	if strings.Contains(p, "..") {
		return false
	}
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if strings.HasPrefix(seg, ".") && seg != "" {
			return false
		}
	}
	return true
}

// fileExists 判断普通文件是否存在。
func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
