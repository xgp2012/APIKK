package payment

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
)

// newTestEpayMD5 构造 MD5 模式客户端（测试固定 KEY=abcdef）。
func newTestEpayMD5(t *testing.T, key string) *Epay {
	t.Helper()
	e, err := NewEpay(config.EpayConfig{
		Gateway:   "https://pay.example.com",
		PID:       "1000",
		Key:       key,
		SignType:  "MD5",
		Methods:   []string{"alipay", "wxpay", "qqpay"},
		NotifyURL: "https://n.example.com/notify",
		ReturnURL: "https://c.example.com/r",
		OrderTTL:  15 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewEpay: %v", err)
	}
	return e
}

// signOf 按规范重算签名（与实现走同一入口，但测试侧重「签名串 + KEY」的正确性）。
func signOf(t *testing.T, e *Epay, form map[string]string) string {
	t.Helper()
	sig, err := e.sign(signaturePayload(form))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return sig
}

// TestSignaturePayloadMD5 校验签名串剔除规则、ASCII 升序与固定输入下的 MD5 期望值。
// 期望值用独立实现（.NET MD5 over UTF-8）预先算出，不是由被测代码自证。
func TestSignaturePayloadMD5(t *testing.T) {
	e := newTestEpayMD5(t, "testkey")

	// 用例 1：空值与 sign/sign_type 必须剔除，key 顺序无关（ASCII 升序后 a=1&b=2）。
	params := map[string]string{
		"b": "2", "a": "1", "c": "", "sign": "deadbeef", "sign_type": "MD5",
	}
	payload := signaturePayload(params)
	if payload != "a=1&b=2" {
		t.Fatalf("payload = %q, want %q", payload, "a=1&b=2")
	}
	if got, want := signOf(t, e, params), "39ddd851e9507eab5e89eae92cfc33e9"; got != want {
		t.Fatalf("md5(签名串)=%s, want %s", got, want)
	}

	// 用例 2：完整下单参数（含中文 name 与 URL 值，值不做 urlencode）的固定期望值。
	full := map[string]string{
		"money":        "10.00",
		"name":         "额度充值-100点",
		"notify_url":   "https://api.example.com/api/v1/pay/epay/notify",
		"out_trade_no": "GH20261215AB12CD34",
		"pid":          "1000",
		"type":         "alipay",
	}
	e2 := newTestEpayMD5(t, "testkey123")
	if got, want := signOf(t, e2, full), "1d96aab6dedad59bc9205bb5ff9280cf"; got != want {
		t.Fatalf("full md5=%s, want %s", got, want)
	}
}

// TestParseMoneyMicro 表驱动校验「元字符串 → 微元」的严格换算（禁止 float 乘 1e6）。
func TestParseMoneyMicro(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    int64
		wantErr bool
	}{
		{name: "两位小数", in: "10.00", want: 10_000_000},
		{name: "一分", in: "0.01", want: 10_000},
		{name: "整数", in: "1", want: 1_000_000},
		{name: "零", in: "0", want: 0},
		{name: "六位小数最小单位", in: "0.000001", want: 1},
		{name: "六位小数", in: "1.234567", want: 1_234_567},
		{name: "前后空白", in: " 9.90 ", want: 9_900_000},
		{name: "千元", in: "1000.00", want: 1_000_000_000},
		{name: "空串", in: "", wantErr: true},
		{name: "非数字", in: "abc", wantErr: true},
		{name: "负数", in: "-1", wantErr: true},
		{name: "多个小数点", in: "1.2.3", wantErr: true},
		{name: "科学计数法", in: "1e3", wantErr: true},
		{name: "七位小数", in: "10.0000001", wantErr: true},
		{name: "小数点后为空", in: "10.", wantErr: true},
		{name: "缺少整数部分", in: ".5", wantErr: true},
		{name: "整数部分溢出", in: "10000000000000000", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMoneyMicro(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseMoneyMicro(%q) = %d, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseMoneyMicro(%q) error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("parseMoneyMicro(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

// TestBuildPayURL 校验 GET 下单地址的路径、参数完整性与签名值。
func TestBuildPayURL(t *testing.T) {
	e := newTestEpayMD5(t, "abcdef")
	raw, err := e.BuildPayURL("GH20260101ZZZZZZZZ", 10_000, "wxpay", "test")
	if err != nil {
		t.Fatalf("BuildPayURL: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if u.Scheme != "https" || u.Host != "pay.example.com" || u.Path != "/submit.php" {
		t.Fatalf("unexpected endpoint: %s", raw)
	}
	q := u.Query()
	want := map[string]string{
		"money":        "0.01",
		"name":         "test",
		"notify_url":   "https://n.example.com/notify",
		"pid":          "1000",
		"return_url":   "https://c.example.com/r",
		"out_trade_no": "GH20260101ZZZZZZZZ",
		"sitename":     "GateHub",
		"type":         "wxpay",
		"sign":         "f1ecb4b0b3550c3b50f0f0d6b025f88d",
		"sign_type":    "MD5",
	}
	for k, wantVal := range want {
		if got := q.Get(k); got != wantVal {
			t.Fatalf("param %s = %q, want %q", k, got, wantVal)
		}
	}
	if len(q) != len(want) {
		t.Fatalf("参数个数 = %d, want %d (%v)", len(q), len(want), q)
	}
}

// TestBuildPayURLInputs 校验下单参数的业务校验与空参数缺省。
func TestBuildPayURLInputs(t *testing.T) {
	e := newTestEpayMD5(t, "abcdef")

	t.Run("空支付方式默认 alipay", func(t *testing.T) {
		raw, err := e.BuildPayURL("GH1", 1_000_000, "", "额度充值")
		if err != nil {
			t.Fatalf("BuildPayURL: %v", err)
		}
		if got := parseQuery(t, raw).Get("type"); got != "alipay" {
			t.Fatalf("type = %q, want alipay", got)
		}
		if got := parseQuery(t, raw).Get("money"); got != "1.00" {
			t.Fatalf("money = %q, want 1.00", got)
		}
	})

	t.Run("金额非正", func(t *testing.T) {
		if _, err := e.BuildPayURL("GH1", 0, "alipay", "x"); err == nil {
			t.Fatal("want error for zero amount")
		}
	})

	t.Run("订单号为空", func(t *testing.T) {
		if _, err := e.BuildPayURL("  ", 1_000_000, "alipay", "x"); err == nil {
			t.Fatal("want error for empty order no")
		}
	})

	t.Run("不在白名单的支付方式", func(t *testing.T) {
		if _, err := e.BuildPayURL("GH1", 1_000_000, "usdt", "x"); err == nil {
			t.Fatal("want error for unsupported method")
		}
	})

	t.Run("标题为空使用默认", func(t *testing.T) {
		raw, err := e.BuildPayURL("GH1", 1_000_000, "alipay", "")
		if err != nil {
			t.Fatalf("BuildPayURL: %v", err)
		}
		if got := parseQuery(t, raw).Get("name"); got != "GateHub 充值" {
			t.Fatalf("name = %q", got)
		}
	})
}

// TestBuildSubmitForm POST 表单与 GET 地址必须使用同一套签名。
func TestBuildSubmitForm(t *testing.T) {
	e := newTestEpayMD5(t, "abcdef")
	form, err := e.BuildSubmitForm("GH20260101ZZZZZZZZ", 10_000, "wxpay", "test")
	if err != nil {
		t.Fatalf("BuildSubmitForm: %v", err)
	}
	raw, err := e.BuildPayURL("GH20260101ZZZZZZZZ", 10_000, "wxpay", "test")
	if err != nil {
		t.Fatalf("BuildPayURL: %v", err)
	}
	if form["sign"] != parseQuery(t, raw).Get("sign") {
		t.Fatalf("POST/GET 签名不一致: %q vs %q", form["sign"], parseQuery(t, raw).Get("sign"))
	}
	if form["sign_type"] != SignTypeMD5 {
		t.Fatalf("sign_type = %q", form["sign_type"])
	}
	if _, ok := form["signature"]; ok {
		t.Fatal("form 不应包含非法字段")
	}
	for _, k := range []string{"money", "name", "pid", "notify_url", "out_trade_no", "return_url", "sitename", "type"} {
		if form[k] == "" {
			t.Fatalf("form 缺少参数 %s: %v", k, form)
		}
	}
}

// TestVerifyNotify 覆盖验签、pid、交易状态与金额换算，以及各种拒绝路径。
func TestVerifyNotify(t *testing.T) {
	e := newTestEpayMD5(t, "abcdef")

	baseForm := func() map[string]string {
		return map[string]string{
			"pid":          "1000",
			"trade_no":     "T20261215001",
			"out_trade_no": "GH20260101ZZZZZZZZ",
			"type":         "wxpay",
			"name":         "额度充值",
			"money":        "10.00",
			"trade_status": TradeSuccess,
			"sign_type":    "MD5",
		}
	}
	signed := func(f map[string]string) map[string]string {
		f["sign"] = signOf(t, e, f)
		return f
	}

	t.Run("成功", func(t *testing.T) {
		res, err := e.VerifyNotify(signed(baseForm()))
		if err != nil {
			t.Fatalf("VerifyNotify: %v", err)
		}
		if res.OrderNo != "GH20260101ZZZZZZZZ" || res.ProviderTradeNo != "T20261215001" {
			t.Fatalf("unexpected ids: %+v", res)
		}
		if res.MoneyMicro != 10_000_000 {
			t.Fatalf("money = %d, want 10000000", res.MoneyMicro)
		}
		if res.PayType != "wxpay" || res.TradeStatus != TradeSuccess || !res.SignVerified {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.Raw["trade_no"] != "T20261215001" {
			t.Fatalf("Raw 未保留原始报文: %+v", res.Raw)
		}
	})

	t.Run("金额被篡改", func(t *testing.T) {
		f := signed(baseForm())
		f["money"] = "10.01"
		_, err := e.VerifyNotify(f)
		assertPaymentError(t, err, "签名不匹配")
	})

	t.Run("pid 不一致", func(t *testing.T) {
		f := baseForm()
		f["pid"] = "9999"
		_, err := e.VerifyNotify(signed(f))
		assertPaymentError(t, err, "pid")
	})

	t.Run("交易未成功", func(t *testing.T) {
		f := baseForm()
		f["trade_status"] = "TRADE_WAIT"
		_, err := e.VerifyNotify(signed(f))
		assertPaymentError(t, err, "trade_status")
	})

	t.Run("金额格式非法", func(t *testing.T) {
		f := baseForm()
		f["money"] = "abc"
		_, err := e.VerifyNotify(signed(f))
		assertPaymentError(t, err, "金额")
	})

	t.Run("空回调", func(t *testing.T) {
		_, err := e.VerifyNotify(nil)
		assertPaymentError(t, err, "为空")
	})

	t.Run("缺少 sign", func(t *testing.T) {
		f := baseForm()
		_, err := e.VerifyNotify(f)
		assertPaymentError(t, err, "sign")
	})

	t.Run("sign_type 不匹配", func(t *testing.T) {
		f := baseForm()
		f["sign_type"] = "RSA"
		_, err := e.VerifyNotify(signed(f))
		assertPaymentError(t, err, "sign_type")
	})

	t.Run("不改动调用方 map", func(t *testing.T) {
		f := signed(baseForm())
		before := f["sign"]
		if _, err := e.VerifyNotify(f); err != nil {
			t.Fatalf("VerifyNotify: %v", err)
		}
		if f["sign"] != before || len(f) != 9 {
			t.Fatalf("回调 map 被修改: %v", f)
		}
	})
}

// TestQueryOrderSuccess 用 httptest 模拟 api.php?act=order，校验请求参数与响应解析。
func TestQueryOrderSuccess(t *testing.T) {
	var gotQuery url.Values
	firstHit := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api.php" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if firstHit {
			firstHit = false
			_, _ = io.WriteString(w, `{"code":1,"msg":"ok","status":1,"money":"10.00","trade_no":"T20261215001","out_trade_no":"GH20260101ZZZZZZZZ","type":"wxpay"}`)
			return
		}
		// 第二次：数字形态的 money + 未支付状态，校验兼容性。
		_, _ = io.WriteString(w, `{"code":1,"msg":"ok","status":0,"money":10.5,"out_trade_no":"GH20260101ZZZZZZZZ","type":"alipay"}`)
	}))
	defer srv.Close()

	e, err := NewEpay(config.EpayConfig{
		Gateway:   srv.URL,
		PID:       "1000",
		Key:       "abcdef",
		SignType:  "MD5",
		NotifyURL: "https://n.example.com/notify",
	})
	if err != nil {
		t.Fatalf("NewEpay: %v", err)
	}

	res, err := e.QueryOrder(context.Background(), "GH20260101ZZZZZZZZ")
	if err != nil {
		t.Fatalf("QueryOrder: %v", err)
	}
	if gotQuery.Get("act") != "order" || gotQuery.Get("pid") != "1000" ||
		gotQuery.Get("key") != "abcdef" || gotQuery.Get("out_trade_no") != "GH20260101ZZZZZZZZ" {
		t.Fatalf("查单请求参数不符: %v", gotQuery)
	}
	if res.MoneyMicro != 10_000_000 {
		t.Fatalf("money = %d, want 10000000", res.MoneyMicro)
	}
	if res.TradeStatus != TradeSuccess || res.ProviderTradeNo != "T20261215001" ||
		res.PayType != "wxpay" || !res.SignVerified {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.OrderNo != "GH20260101ZZZZZZZZ" {
		t.Fatalf("order no = %q", res.OrderNo)
	}

	// 第二跳：数字 money 且 status=0 → 未支付。
	res2, err := e.QueryOrder(context.Background(), "GH20260101ZZZZZZZZ")
	if err != nil {
		t.Fatalf("QueryOrder #2: %v", err)
	}
	if res2.TradeStatus != TradePending {
		t.Fatalf("status = %q, want %q", res2.TradeStatus, TradePending)
	}
	if res2.MoneyMicro != 10_500_000 {
		t.Fatalf("money = %d, want 10500000", res2.MoneyMicro)
	}
}

// TestQueryOrderFailures 覆盖上游业务失败与 HTTP 失败。
func TestQueryOrderFailures(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			name: "code != 1",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"code":0,"msg":"订单不存在"}`)
			},
		},
		{
			name: "HTTP 500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
		},
		{
			name: "非法 JSON",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `<html>502</html>`)
			},
		},
		{
			name: "金额非法",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"code":1,"status":1,"money":"abc"}`)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			e, err := NewEpay(config.EpayConfig{Gateway: srv.URL, PID: "1000", Key: "abcdef"})
			if err != nil {
				t.Fatalf("NewEpay: %v", err)
			}
			res, err := e.QueryOrder(context.Background(), "GH1")
			if err == nil {
				t.Fatalf("want error, got %+v", res)
			}
			var ge *model.GatewayError
			if !errors.As(err, &ge) {
				t.Fatalf("want *model.GatewayError, got %T: %v", err, err)
			}
			if ge.Code != model.ErrUpstreamError && ge.Code != model.ErrUpstreamTimeout {
				t.Fatalf("code = %s, want upstream_error", ge.Code)
			}
		})
	}

	t.Run("订单号为空本地拒绝", func(t *testing.T) {
		e := newTestEpayMD5(t, "abcdef")
		if _, err := e.QueryOrder(context.Background(), " "); err == nil {
			t.Fatal("want error for empty order no")
		}
	})
}

// TestRSASignAndVerify 校验 RSA 模式的私钥签名与平台公钥验签往返。
func TestRSASignAndVerify(t *testing.T) {
	dir := t.TempDir()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	keyPath := filepath.Join(dir, "merchant.key")
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	pubPath := filepath.Join(dir, "platform.pub")
	if err := os.WriteFile(pubPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), 0o600); err != nil {
		t.Fatalf("write pub: %v", err)
	}

	e, err := NewEpay(config.EpayConfig{
		Gateway:               "https://pay.example.com",
		PID:                   "1000",
		SignType:              "RSA",
		KeyFile:               keyPath,
		PlatformPublicKeyFile: pubPath,
		NotifyURL:             "https://n.example.com/notify",
	})
	if err != nil {
		t.Fatalf("NewEpay: %v", err)
	}

	form := map[string]string{
		"pid":          "1000",
		"trade_no":     "T20261215001",
		"out_trade_no": "GH20260101ZZZZZZZZ",
		"type":         "alipay",
		"money":        "88.88",
		"trade_status": TradeSuccess,
		"sign_type":    "RSA",
	}
	form["sign"] = signOf(t, e, form)

	res, err := e.VerifyNotify(form)
	if err != nil {
		t.Fatalf("VerifyNotify: %v", err)
	}
	if res.MoneyMicro != 88_880_000 || !res.SignVerified {
		t.Fatalf("unexpected result: %+v", res)
	}

	// 篡改 money 后 RSA 验签必须失败。
	form["money"] = "88.89"
	if _, err := e.VerifyNotify(form); err == nil {
		t.Fatal("want verify failure after tamper")
	}

	// 未配置 platform_public_key_file 时可以构造（下单签名不依赖公钥），但验签必须失败而不是放行。
	e2, err := NewEpay(config.EpayConfig{
		Gateway: "https://pay.example.com", PID: "1000", SignType: "RSA", KeyFile: keyPath,
		NotifyURL: "https://n.example.com/notify",
	})
	if err != nil {
		t.Fatalf("NewEpay without platform key: %v", err)
	}
	form2 := map[string]string{
		"pid": "1000", "out_trade_no": "GH2", "money": "1.00",
		"trade_status": TradeSuccess, "trade_no": "T2", "type": "alipay", "sign_type": "RSA",
	}
	form2["sign"] = signOf(t, e2, form2)
	if _, err := e2.VerifyNotify(form2); err == nil {
		t.Fatal("缺少平台公钥时必须拒绝回调")
	}
}

// TestNewEpayValidation 校验必填配置。
func TestNewEpayValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.EpayConfig
	}{
		{name: "缺 gateway", cfg: config.EpayConfig{PID: "1000", Key: "k"}},
		{name: "缺 pid", cfg: config.EpayConfig{Gateway: "https://p.example.com", Key: "k"}},
		{name: "MD5 缺 key", cfg: config.EpayConfig{Gateway: "https://p.example.com", PID: "1000"}},
		{name: "非法 sign_type", cfg: config.EpayConfig{Gateway: "https://p.example.com", PID: "1000", Key: "k", SignType: "SM2"}},
		{name: "RSA 缺私钥", cfg: config.EpayConfig{Gateway: "https://p.example.com", PID: "1000", SignType: "RSA"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewEpay(tc.cfg); err == nil {
				t.Fatal("want construction error")
			}
		})
	}

	t.Run("sign_type 小写归一", func(t *testing.T) {
		e, err := NewEpay(config.EpayConfig{Gateway: "https://p.example.com/", PID: "1000", Key: "k", SignType: "md5"})
		if err != nil {
			t.Fatalf("NewEpay: %v", err)
		}
		if e.signType != SignTypeMD5 {
			t.Fatalf("signType = %q", e.signType)
		}
		if e.gateway != "https://p.example.com" {
			t.Fatalf("gateway 未去掉尾部斜杠: %q", e.gateway)
		}
	})
}

// parseQuery 解析 URL 查询串（测试辅助）。
func parseQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	return u.Query()
}

// assertPaymentError 断言错误为 400 payment_verify_failed 且 message 含关键字。
func assertPaymentError(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil {
		t.Fatal("want error, got nil")
	}
	var ge *model.GatewayError
	if !errors.As(err, &ge) {
		t.Fatalf("want *model.GatewayError, got %T: %v", err, err)
	}
	if ge.HTTPStatus != 400 {
		t.Fatalf("HTTPStatus = %d, want 400", ge.HTTPStatus)
	}
	if ge.Code != model.ErrPaymentVerify {
		t.Fatalf("code = %s, want %s", ge.Code, model.ErrPaymentVerify)
	}
	if contains != "" && !strings.Contains(ge.Error(), contains) {
		t.Fatalf("错误信息 %q 不含关键字 %q", ge.Error(), contains)
	}
}
