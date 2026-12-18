package siteassets

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// pngBytes 一个最小合法 PNG 头（只校验魔数，不校验像素）。
func pngBytes() []byte {
	return append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, bytes.Repeat([]byte{0x00}, 64)...)
}

func jpegBytes() []byte {
	return append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x11}, 40)...)
}

func webpBytes() []byte {
	out := []byte("RIFF")
	out = append(out, 0x24, 0x00, 0x00, 0x00)
	out = append(out, []byte("WEBP")...)
	out = append(out, []byte("VP8 ")...)
	return append(out, bytes.Repeat([]byte{0x00}, 32)...)
}

func icoBytes() []byte {
	return append([]byte{0x00, 0x00, 0x01, 0x00}, bytes.Repeat([]byte{0x00}, 32)...)
}

func TestValidateAcceptsRasterOnly(t *testing.T) {
	cases := []struct {
		name    string
		kind    Kind
		raw     []byte
		wantCT  string
		wantErr bool
	}{
		{"png as logo", KindLogo, pngBytes(), "image/png", false},
		{"png as favicon", KindFavicon, pngBytes(), "image/png", false},
		{"jpeg as og", KindOG, jpegBytes(), "image/jpeg", false},
		{"webp as logo", KindLogo, webpBytes(), "image/webp", false},
		{"ico as favicon", KindFavicon, icoBytes(), "image/x-icon", false},
		// ICO 只对 favicon 放行：logo 用 ico 说明上传错了东西。
		{"ico as logo", KindLogo, icoBytes(), "", true},
		// SVG 是脚本载体，同源返回即 XSS，任何槽位都不接受。
		{"svg rejected", KindLogo, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "", true},
		{"html rejected", KindFavicon, []byte("<html></html>"), "", true},
		{"empty rejected", KindOG, nil, "", true},
		{"oversize rejected", KindLogo, append(pngBytes(), bytes.Repeat([]byte{0}, MaxBytes)...), "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ct, err := Validate(tc.kind, tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望报错，实际通过且 ct=%q", ct)
				}
				return
			}
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if ct != tc.wantCT {
				t.Fatalf("content-type = %q；want %q", ct, tc.wantCT)
			}
		})
	}
}

// TestValidateRejectsUnknownKind 槽位必须是 logo|favicon|og。
func TestValidateRejectsUnknownKind(t *testing.T) {
	if _, err := Validate(Kind("banner"), pngBytes()); err == nil {
		t.Fatal("未知槽位应当报错")
	}
	if _, err := ParseKind("  LOGO "); err != nil {
		t.Fatalf("ParseKind 应容忍大小写与空白: %v", err)
	}
}

// TestNewComputesVersionedURL 哈希与 URL 版本参数同源：内容变 → URL 变。
func TestNewComputesVersionedURL(t *testing.T) {
	a, err := New(KindLogo, pngBytes(), time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if len(a.SHA256) != 64 {
		t.Fatalf("sha256 长度 = %d", len(a.SHA256))
	}
	if a.Size != int64(len(pngBytes())) {
		t.Fatalf("size = %d", a.Size)
	}
	if !strings.HasPrefix(a.URLPath(), "/api/v1/site/assets/logo?v=") {
		t.Fatalf("URLPath = %q", a.URLPath())
	}
	if !strings.HasSuffix(a.URLPath(), a.SHA256[:12]) {
		t.Fatalf("URL 版本参数应取 sha256 前 12 位: %q", a.URLPath())
	}

	// 内容变一个字节 → 哈希与 URL 都变（长缓存的正确性依赖这一点）。
	other, err := New(KindLogo, append(pngBytes(), 0x01), time.Now())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if other.SHA256 == a.SHA256 {
		t.Fatal("不同内容不应产生相同哈希")
	}
	if other.URLPath() == a.URLPath() {
		t.Fatal("不同内容的 URL 版本参数不应相同")
	}
}
