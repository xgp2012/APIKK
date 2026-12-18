// Package siteassets 管理「站点自定义素材」：Logo / Favicon / 社交分享图（OG）。
//
// 为什么放库里而不是文件系统：
//   - 发布形态是单二进制 + 内嵌前端产物，磁盘上不该再有需要备份的运行时状态；
//   - 备份/迁移只要带走数据库即可带走向标；
//   - 素材很少（每个槽位 1 张），读取走进程内直读 + 长缓存 ETag，不需要对象存储。
//
// 安全约束（上传时强制，见 Validate）：
//   - 只接受位图（PNG / JPEG / WebP；favicon 额外允许 ICO），**不接受 SVG**——
//     SVG 可以内嵌脚本，作为图片同源返回即是 XSS；
//   - 单文件 ≤ 512KB，按魔数而不是 Content-Type 判定真实类型；
//   - 对外响应统一 X-Content-Type-Options: nosniff。
package siteassets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Kind 素材槽位。
type Kind string

const (
	KindLogo    Kind = "logo"
	KindFavicon Kind = "favicon"
	KindOG      Kind = "og"
)

// AllKinds 全部合法槽位（顺序即后台展示顺序）。
var AllKinds = []Kind{KindLogo, KindFavicon, KindOG}

// MaxBytes 单文件上限（512KB）。Logo/Favicon 这个尺寸绰绰有余，再大就是上传了照片。
const MaxBytes = 512 << 10

// ErrUnknownKind 槽位不认识。
var ErrUnknownKind = errors.New("siteassets: 未知素材类型")

// ParseKind 解析并规范化槽位名。
func ParseKind(raw string) (Kind, error) {
	switch Kind(strings.ToLower(strings.TrimSpace(raw))) {
	case KindLogo:
		return KindLogo, nil
	case KindFavicon:
		return KindFavicon, nil
	case KindOG:
		return KindOG, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownKind, raw)
	}
}

// Asset 一份素材（字节只在上传/读取时存在，后台列表接口不返回字节）。
type Asset struct {
	Kind        Kind      `json:"kind"`
	ContentType string    `json:"content_type"`
	Bytes       []byte    `json:"-"`
	SHA256      string    `json:"sha256"`
	Size        int64     `json:"size"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Version 返回用于 URL 版本化的短哈希（缓存击穿用，取 sha256 前 12 位）。
func (a *Asset) Version() string {
	if a == nil || len(a.SHA256) < 12 {
		return ""
	}
	return a.SHA256[:12]
}

// URLPath 素材的公开访问路径（带版本参数，内容变了 URL 就变，可放心长缓存）。
func (a *Asset) URLPath() string {
	if a == nil || a.Kind == "" {
		return ""
	}
	return "/api/v1/site/assets/" + string(a.Kind) + "?v=" + a.Version()
}

// Repo 素材仓储。Put 覆盖同一槽位（每个槽位只有一张）。
type Repo interface {
	Put(ctx context.Context, a *Asset) error
	Get(ctx context.Context, kind Kind) (*Asset, error)
	List(ctx context.Context) ([]*Asset, error)
	Delete(ctx context.Context, kind Kind) error
}

// magicRule 一个可接受的「魔数 → Content-Type」规则；onlyKind 非空表示只对该槽位放行。
type magicRule struct {
	contentType string
	magic       []byte
	offset      int
	onlyKind    Kind
}

var magicTable = []magicRule{
	{contentType: "image/png", magic: []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}},
	{contentType: "image/jpeg", magic: []byte{0xFF, 0xD8, 0xFF}},
	{contentType: "image/webp", magic: []byte("WEBP"), offset: 8}, // RIFF....WEBP
	{contentType: "image/x-icon", magic: []byte{0x00, 0x00, 0x01, 0x00}, onlyKind: KindFavicon},
}

// Validate 校验上传内容并按魔数确定真实 Content-Type。
//
// 只按字节判定，不采信调用方声明的 Content-Type（浏览器可伪造）。
func Validate(kind Kind, raw []byte) (string, error) {
	if _, err := ParseKind(string(kind)); err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", errors.New("文件为空")
	}
	if len(raw) > MaxBytes {
		return "", fmt.Errorf("文件过大：%d 字节，上限 %d 字节（512KB）", len(raw), MaxBytes)
	}
	for _, rule := range magicTable {
		if rule.onlyKind != "" && rule.onlyKind != kind {
			continue
		}
		if len(raw) < rule.offset+len(rule.magic) {
			continue
		}
		if !bytes.Equal(raw[rule.offset:rule.offset+len(rule.magic)], rule.magic) {
			continue
		}
		// WEBP 必须是 RIFF 容器（避免把同样偏移出现 "WEBP" 的其它格式放进来）。
		if rule.contentType == "image/webp" && !bytes.HasPrefix(raw, []byte("RIFF")) {
			continue
		}
		return rule.contentType, nil
	}
	hint := "只允许 PNG / JPEG / WebP"
	if kind == KindFavicon {
		hint = "只允许 PNG / JPEG / WebP / ICO"
	}
	return "", fmt.Errorf("不支持的文件类型（%s）：为防 XSS 不接受 SVG", hint)
}

// New 由原始字节构造素材（校验 + 计算哈希）。
func New(kind Kind, raw []byte, now time.Time) (*Asset, error) {
	ct, err := Validate(kind, raw)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return &Asset{
		Kind:        kind,
		ContentType: ct,
		Bytes:       raw,
		SHA256:      hex.EncodeToString(sum[:]),
		Size:        int64(len(raw)),
		UpdatedAt:   now.UTC(),
	}, nil
}
