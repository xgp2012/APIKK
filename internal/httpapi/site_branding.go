package httpapi

// 站点品牌信息（标题 / 徽标 / 页脚 / 联系方式 …）的统一出口。
//
// 设计约束（与营销页「数字必须真实」同源）：**默认值只在服务端这一处定义**。
// 前端不保留任何站点名/标题/页脚的常量兜底——它拿到的就是最终值；
// 拿不到 `/api/v1/site` 时，页面显示加载态或站点自身的静态构建标题，而不是编一份。
//
// 配置来源：
//   - 文本类：settings 的 site:* / seo:* 键（后台「系统设置」可改）；
//   - 图片类：优先用上传到 site_assets 的素材（URL 带内容哈希，可长缓存），
//     没有上传时回落到 settings 里的外部链接（便于接 CDN/图床）。

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/siteassets"
)

const (
	// defaultBrandName 未配置站点名时的兜底品牌（与 nuxt.config 的静态标题一致）。
	defaultBrandName = "GateHub"
	// defaultTitleTemplate 浏览器标题模板：{page} 是页面名，{site} 是站点名。
	defaultTitleTemplate = "{page} · {site}"
	// maxBrandTextLen 单条品牌文本上限（防止把整篇文案塞进 settings 打爆 header）。
	maxBrandTextLen = 200
	// maxSocialLinks 页脚社交链接条数上限。
	maxSocialLinks = 8
)

// siteSocialLink 页脚社交链接。
type siteSocialLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// branding 推荐 /api/v1/site 的 branding 段落（键名与前端 SiteBranding 一一对应）。
type branding struct {
	Name          string           `json:"name"`
	TitleTemplate string           `json:"title_template"`
	Description   string           `json:"description"`
	LogoURL       string           `json:"logo_url"`
	LogoSource    string           `json:"logo_source"` // asset|url|none
	FaviconURL    string           `json:"favicon_url"`
	FaviconSource string           `json:"favicon_source"`
	OGImageURL    string           `json:"og_image_url"`
	OGImageSource string           `json:"og_image_source"`
	FooterText    string           `json:"footer_text"`
	ICP           string           `json:"icp"`
	SupportEmail  string           `json:"support_email"`
	Social        []siteSocialLink `json:"social"`
	// Assets 上传素材的元数据（没有上传的槽位为 null），后台用它显示「已上传/可删除」。
	Assets map[string]*siteAssetMeta `json:"assets"`
}

// siteAssetMeta 素材元数据（不含字节）。
type siteAssetMeta struct {
	URL         string `json:"url"`
	ContentType string `json:"content_type"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	UpdatedAt   string `json:"updated_at"`
}

// buildBranding 由设置快照 + 素材仓储组装品牌信息。
//
// 该函数是纯函数（除仓储读取外不做 IO），便于单测直接喂 map。
func buildBranding(ctx context.Context, settings map[string]string, assets siteassets.Repo) branding {
	get := func(key string) string {
		if settings == nil {
			return ""
		}
		return strings.TrimSpace(settingText(settings[key]))
	}

	name := get("site:name")
	if name == "" {
		name = defaultBrandName
	}

	tmpl := get("site:title")
	if tmpl == "" {
		tmpl = defaultTitleTemplate
	}

	b := branding{
		Name:          truncateBytes(name, maxBrandTextLen),
		TitleTemplate: truncateBytes(tmpl, maxBrandTextLen),
		Description:   truncateBytes(get("site:description"), maxBrandTextLen),
		ICP:           truncateBytes(get("site:icp"), 64),
		SupportEmail:  truncateBytes(get("site:support_email"), 128),
		Social:        parseSocial(get("site:social")),
		Assets:        map[string]*siteAssetMeta{},
	}

	// 页脚：未配置时给一句可用的默认文案（{site}/{year} 在这里就地展开，前端不再做字符串拼接）。
	footer := get("site:footer_text")
	if footer == "" {
		footer = "© {year} {site} · 保留所有权利"
	}
	b.FooterText = renderFooter(footer, b.Name, time.Now().UTC().Year())

	// 图片类：上传素材优先，其次外部链接。
	if assets != nil {
		if list, err := assets.List(ctx); err == nil {
			for _, a := range list {
				if a == nil {
					continue
				}
				meta := &siteAssetMeta{
					URL:         a.URLPath(),
					ContentType: a.ContentType,
					SHA256:      a.SHA256,
					Size:        a.Size,
					UpdatedAt:   a.UpdatedAt.UTC().Format(time.RFC3339),
				}
				b.Assets[string(a.Kind)] = meta
			}
		}
	}

	if meta, ok := b.Assets[string(siteassets.KindLogo)]; ok {
		b.LogoURL, b.LogoSource = meta.URL, "asset"
	} else if raw := get("site:logo_url"); validAssetURL(raw) {
		b.LogoURL, b.LogoSource = raw, "url"
	} else {
		b.LogoSource = "none"
	}

	if meta, ok := b.Assets[string(siteassets.KindFavicon)]; ok {
		b.FaviconURL, b.FaviconSource = meta.URL, "asset"
	} else if raw := get("site:favicon_url"); validAssetURL(raw) {
		b.FaviconURL, b.FaviconSource = raw, "url"
	} else {
		b.FaviconSource = "none"
	}

	if meta, ok := b.Assets[string(siteassets.KindOG)]; ok {
		b.OGImageURL, b.OGImageSource = meta.URL, "asset"
	} else if raw := get("site:og_image_url"); validAssetURL(raw) {
		b.OGImageURL, b.OGImageSource = raw, "url"
	} else {
		b.OGImageSource = "none"
	}

	return b
}

// settingText 读取设置值的文本形式：兼容历史/直接写库留下的 JSON 字符串（`"Acme"`）。
//
// 现在内存与 MySQL 两个仓储都已在读取时展开 JSON 字符串（见 store/mem settingValueOut、
// store/mysql jsonValueOut），这里再兜一层是为了「库里有旧格式数据」时不至于把引号
// 显示在站点标题上。
func settingText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, `"`) {
		return trimmed
	}
	var out string
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return trimmed
	}
	return strings.TrimSpace(out)
}

// renderFooter 展开页脚里的 {site} / {year} 占位符（未知占位符原样保留，不猜）。
func renderFooter(tmpl, siteName string, year int) string {
	out := strings.ReplaceAll(tmpl, "{site}", siteName)
	out = strings.ReplaceAll(out, "{year}", strconv.Itoa(year))
	return truncateBytes(out, 2*maxBrandTextLen)
}

// parseSocial 解析 site:social（JSON 数组）。坏数据整体丢弃，不猜、不补。
func parseSocial(raw string) []siteSocialLink {
	out := []siteSocialLink{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var list []siteSocialLink
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return out
	}
	for _, item := range list {
		label := strings.TrimSpace(item.Label)
		link := strings.TrimSpace(item.URL)
		if label == "" || !validAssetURL(link) || strings.HasPrefix(link, "/") {
			continue // 社交链接必须是外部 http(s) 地址
		}
		out = append(out, siteSocialLink{Label: truncateBytes(label, 40), URL: link})
		if len(out) >= maxSocialLinks {
			break
		}
	}
	return out
}

// validAssetURL 图片/链接地址白名单：https、http（本地联调）或站内绝对路径。
// 拒绝 data:、javascript: 等协议（data: 会绕过上传校验，把任意字节塞进 <img>）。
func validAssetURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return false
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return true // 站内路径
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return u.Host != ""
}

// truncateBytes 按字节上限截断（中文按整字符切，避免半个字符变乱码）。
func truncateBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

// utf8Start 判断某字节是否是 UTF-8 字符的首字节（截断点对齐用）。
func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// brandingURLKeys 只接受图片/站内地址的设置键。
var brandingURLKeys = map[string]struct{}{
	"site:logo_url":     {},
	"site:favicon_url":  {},
	"site:og_image_url": {},
}

// brandingTextLimits 文本类品牌键的字节上限。
var brandingTextLimits = map[string]int{
	"site:name":          maxBrandTextLen,
	"site:title":         maxBrandTextLen,
	"site:description":   2 * maxBrandTextLen,
	"site:footer_text":   2 * maxBrandTextLen,
	"site:icp":           64,
	"site:support_email": 128,
}

// validateBrandingSettings 校验品牌相关设置项（其它键一律放行，保持后台的自由度）。
//
// 只做「明显写坏」的拦截：地址协议、标题占位符、社交链接 JSON 结构、控制字符。
func validateBrandingSettings(updates map[string]string) error {
	for key, raw := range updates {
		key = strings.TrimSpace(key)
		value := strings.TrimSpace(raw)

		if limit, ok := brandingTextLimits[key]; ok {
			if len(value) > limit {
				return model.BadRequest("内容过长，最多 " + strconv.Itoa(limit) + " 字节").WithParam(key)
			}
			// 允许换行（公告/页脚可能多行），但不允许其它控制字符。
			if hasControlChars(value) {
				return model.BadRequest("包含不可见的控制字符").WithParam(key)
			}
		}

		switch {
		case key == "site:title":
			if value != "" && !strings.Contains(value, "{page}") && !strings.Contains(value, "{site}") {
				return model.BadRequest("标题模板必须包含 {page} 或 {site} 占位符").WithParam(key)
			}
		case key == "site:support_email":
			if value != "" && (!strings.Contains(value, "@") || strings.ContainsAny(value, " \t\n")) {
				return model.BadRequest("客服邮箱格式不正确").WithParam(key)
			}
		case key == "site:social":
			if value != "" {
				var list []siteSocialLink
				if err := json.Unmarshal([]byte(value), &list); err != nil {
					return model.BadRequest(`社交链接必须是 JSON 数组，如 [{"label":"GitHub","url":"https://github.com/x"}]`).WithParam(key)
				}
				if len(list) > maxSocialLinks {
					return model.BadRequest("社交链接最多 " + strconv.Itoa(maxSocialLinks) + " 条").WithParam(key)
				}
				for _, item := range list {
					if strings.TrimSpace(item.Label) == "" || !validAssetURL(strings.TrimSpace(item.URL)) {
						return model.BadRequest("每条社交链接都需要 label 与合法的 url").WithParam(key)
					}
				}
			}
		default:
			if _, ok := brandingURLKeys[key]; ok && value != "" && !validAssetURL(value) {
				return model.BadRequest("只允许 https://、http:// 或站内 / 开头的地址").WithParam(key)
			}
		}
	}
	return nil
}

// hasControlChars 除换行/制表符外是否含控制字符。
func hasControlChars(s string) bool {
	for _, r := range s {
		if r == '\n' || r == '\t' || r == '\r' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
