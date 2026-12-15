package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gatehub/gatehub/internal/model"
)

func TestClientIPIgnoresForwardHeadersFromUntrustedPeer(t *testing.T) {
	SetTrustedProxies([]string{"127.0.0.1/32", "10.0.0.0/8"})
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.RemoteAddr = "203.0.113.9:54321" // 公网直连（不在信任段）
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	r.Header.Set("CF-Connecting-IP", "5.6.7.8")
	r.Header.Set("X-Real-IP", "9.9.9.9")
	if got := ClientIP(r); got != "203.0.113.9" {
		t.Fatalf("非信任对端的转发头必须被忽略，期望 TCP 对端 IP，实际 %q", got)
	}
}

func TestClientIPUsesCFHeaderFromTrustedProxy(t *testing.T) {
	SetTrustedProxies([]string{"127.0.0.1/32"})
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("CF-Connecting-IP", "198.51.100.7")
	r.Header.Set("X-Forwarded-For", "198.51.100.7, 127.0.0.1")
	if got := ClientIP(r); got != "198.51.100.7" {
		t.Fatalf("信任代理下应优先 CF-Connecting-IP，实际 %q", got)
	}
}

func TestClientIPSkipsTrustedHopsInXFF(t *testing.T) {
	SetTrustedProxies([]string{"127.0.0.1/32", "10.0.0.0/8"})
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.RemoteAddr = "127.0.0.1:9999"
	r.Header.Set("X-Forwarded-For", "203.0.113.5, 10.1.2.3, 127.0.0.1")
	if got := ClientIP(r); got != "203.0.113.5" {
		t.Fatalf("应取最左非信任段，实际 %q", got)
	}
}

func TestBearerTokenExtraction(t *testing.T) {
	cases := []struct {
		name   string
		header string
		query  string
		apiKey string
		want   string
	}{
		{name: "bearer", header: "Bearer sk-abc", want: "sk-abc"},
		{name: "lowercase bearer", header: "bearer sk-abc", want: "sk-abc"},
		{name: "x-api-key", apiKey: "sk-xyz", want: "sk-xyz"},
		{name: "query", query: "sk-q", want: "sk-q"},
		{name: "none", want: ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		if c.header != "" {
			r.Header.Set("Authorization", c.header)
		}
		if c.apiKey != "" {
			r.Header.Set("x-api-key", c.apiKey)
		}
		if c.query != "" {
			q := r.URL.Query()
			q.Set("key", c.query)
			r.URL.RawQuery = q.Encode()
		}
		if got := bearerToken(r); got != c.want {
			t.Fatalf("%s: want %q got %q", c.name, c.want, got)
		}
	}
}

func TestValidRequestID(t *testing.T) {
	if !validRequestID("abc12345") {
		t.Fatal("8 位字母数字应合法")
	}
	if validRequestID("short") {
		t.Fatal("过短应拒绝（由服务端生成）")
	}
	if validRequestID("bad id with space") {
		t.Fatal("含空格应拒绝（防日志注入）")
	}
	if !validRequestID(newRequestID()) {
		t.Fatal("自动生成的请求 ID 必须合法")
	}
}

func TestErrorBodyShape(t *testing.T) {
	rec := httptest.NewRecorder()
	writeError(rec, model.BadRequest("参数不合法"))
	if rec.Code != 400 {
		t.Fatalf("want 400 got %d", rec.Code)
	}
	if got := rec.Header().Get("X-GateHub-Error-Code"); got == "" {
		t.Fatal("错误响应必须带 X-GateHub-Error-Code")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type 不符: %q", ct)
	}
}
