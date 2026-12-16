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
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"
)

// embeddedSite 是编进二进制的站点根目录（单二进制不分离形态）。
// 为空表示该构建未内嵌前端产物；由装配层通过 SetEmbeddedSite 注入。
var embeddedSite fs.FS

// SetEmbeddedSite 注册内嵌站点根（进程启动早期调用，参数 nil 表示禁用）。
//
// 与 server.static_dir 的关系：static_dir 显式配置且目录可用时优先使用外部目录
// （便于不重建二进制的前提下在线替换站点）；否则回退到内嵌站点。
func SetEmbeddedSite(root fs.FS) { embeddedSite = root }

// mountStaticSite 在路由末尾挂载静态站点。
//
// 站点来源优先级：
//  1. server.static_dir 指向的可用目录（外部站点，可热替换）；
//  2. 编进二进制的内嵌站点（单二进制不分离形态，默认发布方式）；
//  3. 都没有 → 不挂载（纯 API 形态）。
func (s *Server) mountStaticSite(r chi.Router) {
	dir := ""
	if s.Cfg != nil {
		dir = strings.TrimSpace(s.Cfg.Server.StaticDir)
	}
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err == nil && dirExists(abs) && fileExists(filepath.Join(abs, "index.html")) {
			if s.Log != nil {
				s.Log.Info("静态站点使用外部目录", "dir", abs)
			}
			handler := func(w http.ResponseWriter, r *http.Request) {
				s.serveStaticFile(abs, w, r)
			}
			r.Get("/*", handler)
			r.Head("/*", handler)
			return
		}
		if s.Log != nil {
			s.Log.Warn("静态站点目录不可用，尝试内嵌站点", "dir", dir, "err", errString(err))
		}
	}

	if embeddedSite == nil {
		return
	}
	if st, err := fs.Stat(embeddedSite, "index.html"); err != nil || st.IsDir() {
		if s.Log != nil {
			s.Log.Warn("内嵌站点缺少 index.html，已跳过挂载", "err", errString(err))
		}
		return
	}
	if s.Log != nil {
		s.Log.Info("静态站点使用二进制内嵌产物（单二进制形态）")
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		s.serveEmbeddedSite(embeddedSite, w, r)
	}
	r.Get("/*", handler)
	r.Head("/*", handler)
}

// serveEmbeddedSite 处理单个内嵌资源请求，语义与 serveStaticFile 保持一致：
// 长缓存哈希资源、no-cache 页面、页面导航回退 index.html、其余 404。
func (s *Server) serveEmbeddedSite(root fs.FS, w http.ResponseWriter, r *http.Request) {
	reqPath := r.URL.Path
	if reqPath == "" || reqPath == "/" {
		reqPath = "/index.html"
	}
	if !safeStaticPath(reqPath) {
		http.NotFound(w, r)
		return
	}

	rel := strings.TrimPrefix(path.Clean("/"+reqPath), "/")
	if rel == "" || rel == "." {
		rel = "index.html"
	}
	name := rel
	if st, err := fs.Stat(root, rel); err == nil && st.IsDir() {
		name = path.Join(rel, "index.html")
	}
	if serveEmbeddedFile(root, name, w, r) {
		return
	}
	s.embeddedFallback(root, w, r)
}

// serveEmbeddedFile 命中内嵌文件则写出并返回 true；未命中/不可读返回 false。
func serveEmbeddedFile(root fs.FS, name string, w http.ResponseWriter, r *http.Request) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		return false
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", staticCacheControl(name))
	if ct := contentTypeFor(name); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	// 内嵌文件的 ModTime 为零值，ServeContent 会自动省略 Last-Modified；
	// Range/条件请求仍由它处理。
	http.ServeContent(w, r, path.Base(name), st.ModTime(), rs)
	return true
}

// embeddedFallback 内嵌站点的 SPA 回退：仅对页面导航请求返回 index.html，其余 404。
func (s *Server) embeddedFallback(root fs.FS, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	if !wantsHTML(r) || looksLikeAsset(r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	if serveEmbeddedFile(root, "index.html", w, r) {
		return
	}
	http.NotFound(w, r)
}

// contentTypeFor 按扩展名推断 Content-Type；未知扩展名返回空串交给上层嗅探。
func contentTypeFor(name string) string {
	ext := path.Ext(name)
	if ext == "" {
		return ""
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	switch strings.ToLower(ext) {
	case ".json":
		return "application/json; charset=utf-8"
	case ".xml":
		return "application/xml; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	case ".woff2":
		return "font/woff2"
	case ".mjs":
		return "text/javascript; charset=utf-8"
	}
	return ""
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
