package httpapi

// 站点自定义素材（Logo / Favicon / 社交分享图）的读写接口。
//
//   GET  /api/v1/site/assets/{kind}              公开只读（营销页/控制台直接引用）
//   HEAD /api/v1/site/assets/{kind}
//   GET  /api/v1/admin/site/assets              管理端列表（只回元数据，不回字节）
//   POST /api/v1/admin/site/assets/{kind}       上传/覆盖（body 就是图片字节）
//   DELETE /api/v1/admin/site/assets/{kind}     删除（回落到 settings 里的外链配置）
//
// 上传是本仓库除易支付回调外唯一的「非 JSON 请求体」写入口（见 middleware.requireJSONBody），
// 因此鉴权、CORS、Origin 校验一个都不能少：它挂在 admin 组里。

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/siteassets"
)

// siteAssetsRepo 站点素材仓储（装配层注入；未装配时相关接口返回 503）。
var siteAssetsRepo siteassets.Repo

// SetSiteAssets 注入站点素材仓储。
func SetSiteAssets(repo siteassets.Repo) { siteAssetsRepo = repo }

// siteAssetReady 就绪守卫：未装配素材能力时明确 503，而不是假装「没有素材」。
func siteAssetReady(w http.ResponseWriter) bool {
	if siteAssetsRepo == nil {
		writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "站点素材能力未装配"))
		return false
	}
	return true
}

// siteAssetKindFromRequest 解析并校验路径里的槽位。
func siteAssetKindFromRequest(w http.ResponseWriter, r *http.Request) (siteassets.Kind, bool) {
	kind, err := siteassets.ParseKind(urlParam(r, "kind"))
	if err != nil {
		writeError(w, model.BadRequest("素材类型只能是 logo / favicon / og").WithParam("kind"))
		return "", false
	}
	return kind, true
}

// handleSiteAssetGet GET|HEAD /api/v1/site/assets/{kind}
//
// 长缓存 + 强 ETag：URL 上带 ?v=<sha256 前 12 位>，内容一改 URL 就变，
// 因此可以安全地 immutable；同 URL 的重复请求靠 ETag 走 304。
func (s *Server) handleSiteAssetGet(w http.ResponseWriter, r *http.Request) {
	if !siteAssetReady(w) {
		return
	}
	kind, ok := siteAssetKindFromRequest(w, r)
	if !ok {
		return
	}
	asset, err := siteAssetsRepo.Get(r.Context(), kind)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		writeError(w, model.Internal(err))
		return
	}

	etag := `"` + asset.SHA256 + `"`
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", asset.ContentType)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	// 素材是纯图片：禁止内联脚本/插件，禁止被当作文档打开（纵深防御）。
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Content-Disposition", "inline")
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, asset.SHA256) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	http.ServeContent(w, r, "asset", asset.UpdatedAt, bytes.NewReader(asset.Bytes))
}

// adminSiteAsset 管理端素材元数据（不含字节）。
type adminSiteAsset struct {
	Kind        string `json:"kind"`
	ContentType string `json:"content_type"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	UpdatedAt   string `json:"updated_at"`
	URL         string `json:"url"`
}

func toAdminSiteAsset(a *siteassets.Asset) adminSiteAsset {
	return adminSiteAsset{
		Kind:        string(a.Kind),
		ContentType: a.ContentType,
		SHA256:      a.SHA256,
		Size:        a.Size,
		UpdatedAt:   a.UpdatedAt.UTC().Format(time.RFC3339),
		URL:         a.URLPath(),
	}
}

// handleAdminListSiteAssets GET /api/v1/admin/site/assets
func (s *Server) handleAdminListSiteAssets(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	if !siteAssetReady(w) {
		return
	}
	list, err := siteAssetsRepo.List(r.Context())
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	out := make([]adminSiteAsset, 0, len(list))
	for _, a := range list {
		out = append(out, toAdminSiteAsset(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data":      out,
		"max_bytes": siteassets.MaxBytes,
		"kinds":     []string{"logo", "favicon", "og"},
	})
}

// handleAdminUploadSiteAsset POST /api/v1/admin/site/assets/{kind}
//
// 请求体就是图片字节；只按魔数判定真实类型（不信任 Content-Type），
// 单文件上限 512KB，SVG 一律拒绝（同源返回 SVG 等于 XSS 通道）。
func (s *Server) handleAdminUploadSiteAsset(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	if !siteAssetReady(w) {
		return
	}
	kind, ok := siteAssetKindFromRequest(w, r)
	if !ok {
		return
	}

	// 多读 1 字节用于判断「是否超限」，避免把超大 body 全读进内存。
	raw, err := io.ReadAll(io.LimitReader(r.Body, siteassets.MaxBytes+1))
	if err != nil {
		writeError(w, model.BadRequest("读取上传内容失败"))
		return
	}
	if len(raw) > siteassets.MaxBytes {
		writeError(w, model.BadRequest("文件超过上限 512KB").WithParam("file"))
		return
	}

	asset, err := siteassets.New(kind, raw, time.Now())
	if err != nil {
		writeError(w, model.BadRequest(err.Error()).WithParam("file"))
		return
	}

	// 审计先行（与其它管理写操作一致：审计写失败即拒绝）。
	if !s.mustAudit(w, r, "admin.site_asset_upload", "site_asset", map[string]any{
		"kind":         string(kind),
		"content_type": asset.ContentType,
		"sha256":       asset.SHA256,
		"size":         asset.Size,
	}) {
		return
	}
	if err := siteAssetsRepo.Put(r.Context(), asset); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, toAdminSiteAsset(asset))
}

// handleAdminDeleteSiteAsset DELETE /api/v1/admin/site/assets/{kind}
func (s *Server) handleAdminDeleteSiteAsset(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	if !siteAssetReady(w) {
		return
	}
	kind, ok := siteAssetKindFromRequest(w, r)
	if !ok {
		return
	}
	existing, err := siteAssetsRepo.Get(r.Context(), kind)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			writeError(w, model.NotFound("该槽位没有上传过素材"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	if !s.mustAudit(w, r, "admin.site_asset_delete", "site_asset", map[string]any{
		"kind":   string(kind),
		"sha256": existing.SHA256,
	}) {
		return
	}
	if err := siteAssetsRepo.Delete(r.Context(), kind); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
