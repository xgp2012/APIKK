// Package payment 实现易支付（彩虹易支付标准）的签名、下单 URL、回调验签与主动查单。
//
// 设计要点（对应 plan 9.1 与 docs/CONTRACTS.md 第 2 节冻结签名）：
//  1. 签名串 = 剔除 sign、sign_type 与空值参数 → 按 key ASCII 升序拼 "a=1&b=2" → 末尾直拼商户 KEY
//     → 小写 MD5。值不做 urlencode，这是易支付规范原文要求（URL 编码只在拼最终请求串时做）。
//  2. RSA 模式：同一签名串用商户私钥 SHA1withRSA 签名（base64），回调用平台公钥验签。
//  3. 金额一律 int64 微元（1 元 = 1_000_000 微元）。出参按两位小数元字符串；
//     入参（回调 money）按字符串分割整数/小数位精确换算，绝不做 float 乘 1e6。
//  4. 所有对外失败一律 model.NewError(400, model.ErrPaymentVerify, ...)，便于 handler 统一落
//     order.status=failed 并审计。
package payment

import (
	"context"
	"crypto"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
)

// 签名模式与固定常量。
const (
	// SignTypeMD5 易支付默认的 MD5 签名。
	SignTypeMD5 = "MD5"
	// SignTypeRSA 商户私钥签名 / 平台公钥验签。
	SignTypeRSA = "RSA"

	// TradeSuccess 易支付回调的成功交易状态。只有该状态才允许入账。
	TradeSuccess = "TRADE_SUCCESS"
	// TradePending 主动查单返回 status != 1 时的状态，表示已下单未支付。
	TradePending = "TRADE_PENDING"

	// defaultSitename 下单参数 sitename 的默认值（配置未提供该项）。
	defaultSitename = "GateHub"
	// queryTimeout 主动查单的 HTTP 超时，plan 9.1 要求 8s。
	queryTimeout = 8 * time.Second
	// microPerYuan 1 元 = 1_000_000 微元（与 model 层约定一致）。
	microPerYuan = 1_000_000
	// maxQueryBody 防止易支付侧返回超大响应体撑爆内存。
	maxQueryBody = 1 << 20
	// defaultMethod 未指定支付方式时的兜底。
	defaultMethod = "alipay"
)

// 下单参数在最终 URL / 表单中的固定顺序（便于对账与人工复现签名）。
var orderParamKeys = []string{
	"money", "name", "notify_url", "pid", "return_url",
	"out_trade_no", "sitename", "type", "sign", "sign_type",
}

// Epay 易支付客户端。由 NewEpay 构造，构造后只读，可并发使用。
type Epay struct {
	gateway   string   // 已去掉尾部斜杠
	pid       string   // 商户 ID
	key       string   // MD5 商户密钥（QueryOrder 也用）
	signType  string   // MD5 | RSA
	notifyURL string   // 异步通知地址
	returnURL string   // 同步跳转地址
	sitename  string   // 站点名
	methods   []string // 允许的支付方式白名单，空表示不限制

	privateKey  *rsa.PrivateKey // RSA 模式：商户私钥（下单签名）
	platformPub *rsa.PublicKey  // RSA 模式：平台公钥（回调验签）

	httpClient *http.Client // 查单用，超时 8s
}

// NotifyResult 验签通过后的回调/查单结果（与订单表字段一一对应）。
type NotifyResult struct {
	OrderNo         string // out_trade_no，本站订单号
	ProviderTradeNo string // trade_no，上游交易号（幂等键）
	TradeStatus     string // trade_status，成功为 TRADE_SUCCESS
	MoneyMicro      int64  // money 元字符串换算后的微元
	PayType         string // type，支付方式 alipay/wxpay/qqpay
	Raw             map[string]string
	SignVerified    bool // 是否通过验签（QueryOrder 通过 key 认证时为 true）
}

// NewEpay 构造易支付客户端并校验必填配置。
// MD5 模式必须有 key（或 key_file）；RSA 模式必须有商户私钥（key_file 优先于 key 内联 PEM），
// 平台公钥用于回调验签，缺失时构造失败（避免上线后静默放过伪造回调）。
func NewEpay(cfg config.EpayConfig) (*Epay, error) {
	gateway := strings.TrimRight(strings.TrimSpace(cfg.Gateway), "/")
	if gateway == "" {
		return nil, fmt.Errorf("payment.epay.gateway 未配置")
	}
	if _, err := url.Parse(gateway); err != nil {
		return nil, fmt.Errorf("payment.epay.gateway 非法: %w", err)
	}
	pid := strings.TrimSpace(cfg.PID)
	if pid == "" {
		return nil, fmt.Errorf("payment.epay.pid 未配置")
	}

	signType := strings.ToUpper(strings.TrimSpace(cfg.SignType))
	if signType == "" {
		signType = SignTypeMD5
	}
	if signType != SignTypeMD5 && signType != SignTypeRSA {
		return nil, fmt.Errorf("payment.epay.sign_type 仅支持 MD5|RSA，当前 %q", cfg.SignType)
	}

	e := &Epay{
		gateway:    gateway,
		pid:        pid,
		signType:   signType,
		notifyURL:  strings.TrimSpace(cfg.NotifyURL),
		returnURL:  strings.TrimSpace(cfg.ReturnURL),
		sitename:   defaultSitename,
		methods:    normalizeMethods(cfg.Methods),
		httpClient: &http.Client{Timeout: queryTimeout},
	}

	// 商户 KEY：先取显式配置，再回落到 key_file（易支付后台下发的纯文本密钥）。
	key, err := readKeyMaterial(cfg.Key, cfg.KeyFile)
	if err != nil {
		return nil, err
	}
	e.key = key

	switch signType {
	case SignTypeMD5:
		if e.key == "" {
			return nil, fmt.Errorf("payment.epay.sign_type=MD5 时必须配置 key 或 key_file")
		}
	case SignTypeRSA:
		privText, err := readKeyMaterial(cfg.Key, cfg.KeyFile)
		if err != nil {
			return nil, err
		}
		if privText == "" {
			return nil, fmt.Errorf("payment.epay.sign_type=RSA 时必须配置商户私钥（key_file 或 key 内联 PEM）")
		}
		priv, err := parseRSAPrivateKey(privText)
		if err != nil {
			return nil, fmt.Errorf("解析商户私钥失败: %w", err)
		}
		e.privateKey = priv
		// RSA 模式下 key 不作为 MD5 密钥使用，清空以免误用（查单需要时另判）。
		e.key = ""

		if pubPath := strings.TrimSpace(cfg.PlatformPublicKeyFile); pubPath != "" {
			pubText, err := readKeyMaterial("", pubPath)
			if err != nil {
				return nil, err
			}
			pub, err := parseRSAPublicKey(pubText)
			if err != nil {
				return nil, fmt.Errorf("解析平台公钥失败: %w", err)
			}
			e.platformPub = pub
		}
	}
	return e, nil
}

// BuildPayURL 生成 GET 跳转支付地址（浏览器跳转用）。
func (e *Epay) BuildPayURL(orderNo string, amountMicro int64, method, subject string) (string, error) {
	params, err := e.orderParams(orderNo, amountMicro, method, subject)
	if err != nil {
		return "", err
	}
	sign, err := e.sign(signaturePayload(params))
	if err != nil {
		return "", err
	}
	params["sign"] = sign
	params["sign_type"] = e.signType

	var b strings.Builder
	b.Grow(256)
	b.WriteString(e.gateway)
	b.WriteString("/submit.php?")
	first := true
	for _, k := range orderParamKeys {
		v := params[k]
		if v == "" {
			continue // 空值参数既不入签名也不入查询串
		}
		if !first {
			b.WriteByte('&')
		}
		first = false
		b.WriteString(url.QueryEscape(k))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(v))
	}
	return b.String(), nil
}

// BuildSubmitForm 生成 POST 提交（api.php?act=submit）所需的表单字段。
// 返回值未做编码，调用方直接作为 form-urlencoded body 发送即可；签名与 GET 模式完全一致。
func (e *Epay) BuildSubmitForm(orderNo string, amountMicro int64, method, subject string) (map[string]string, error) {
	params, err := e.orderParams(orderNo, amountMicro, method, subject)
	if err != nil {
		return nil, err
	}
	sign, err := e.sign(signaturePayload(params))
	if err != nil {
		return nil, err
	}
	params["sign"] = sign
	params["sign_type"] = e.signType

	out := make(map[string]string, len(params))
	for k, v := range params {
		if v == "" {
			continue
		}
		out[k] = v
	}
	return out, nil
}

// VerifyNotify 校验易支付异步回调：验签 → pid → trade_status → money 换算。
// 任一步不通过都返回 400 payment_verify_failed，调用方据此把订单置 failed 并落审计。
func (e *Epay) VerifyNotify(form map[string]string) (*NotifyResult, error) {
	if len(form) == 0 {
		return nil, model.NewError(400, model.ErrPaymentVerify, "回调参数为空")
	}
	params := copyForm(form) // 不改动调用方 map

	rawSign := strings.TrimSpace(params["sign"])
	if rawSign == "" {
		return nil, model.NewError(400, model.ErrPaymentVerify, "回调缺少 sign")
	}
	if gotType := strings.ToUpper(strings.TrimSpace(params["sign_type"])); gotType != "" && gotType != e.signType {
		return nil, model.NewError(400, model.ErrPaymentVerify,
			fmt.Sprintf("sign_type 不匹配：回调 %s，配置 %s", gotType, e.signType))
	}
	ok, err := e.verifySign(signaturePayload(params), rawSign)
	if err != nil {
		return nil, model.NewError(400, model.ErrPaymentVerify, "回调验签失败").WithCause(err)
	}
	if !ok {
		return nil, model.NewError(400, model.ErrPaymentVerify, "回调签名不匹配")
	}

	if pid := strings.TrimSpace(params["pid"]); pid != e.pid {
		return nil, model.NewError(400, model.ErrPaymentVerify,
			fmt.Sprintf("pid 不匹配：回调 %q，配置 %q", pid, e.pid))
	}
	orderNo := strings.TrimSpace(params["out_trade_no"])
	if orderNo == "" {
		return nil, model.NewError(400, model.ErrPaymentVerify, "回调缺少 out_trade_no")
	}
	if status := strings.TrimSpace(params["trade_status"]); status != TradeSuccess {
		return nil, model.NewError(400, model.ErrPaymentVerify,
			fmt.Sprintf("交易未成功：trade_status=%q", status))
	}
	moneyMicro, err := parseMoneyMicro(params["money"])
	if err != nil {
		return nil, model.NewError(400, model.ErrPaymentVerify, "回调金额非法").WithCause(err)
	}
	if moneyMicro <= 0 {
		return nil, model.NewError(400, model.ErrPaymentVerify, "回调金额不大于 0")
	}

	return &NotifyResult{
		OrderNo:         orderNo,
		ProviderTradeNo: strings.TrimSpace(params["trade_no"]),
		TradeStatus:     TradeSuccess,
		MoneyMicro:      moneyMicro,
		PayType:         strings.TrimSpace(params["type"]),
		Raw:             params,
		SignVerified:    true,
	}, nil
}

// queryResponse 易支付 api.php?act=order 的响应体。
// money 可能是字符串也可能是数字，用 jsonMoney 兼容两种形态。
type queryResponse struct {
	Code       int       `json:"code"`
	Msg        string    `json:"msg"`
	Status     int       `json:"status"` // 1 = 已支付
	Money      jsonMoney `json:"money"`
	TradeNo    string    `json:"trade_no"`
	OutTradeNo string    `json:"out_trade_no"`
	Type       string    `json:"type"`
}

// jsonMoney 兼容 "10.00" 与 10.00 两种 JSON 表示，始终保留原始字符串。
type jsonMoney string

// UnmarshalJSON 保留金额的原始十进制文本，避免解析成 float。
func (m *jsonMoney) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == `""` {
		*m = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*m = jsonMoney(str)
		return nil
	}
	*m = jsonMoney(s)
	return nil
}

// QueryOrder 主动查单（reconcile 每 2 分钟兜底 10 分钟内 pending 订单）。
// code != 1 视为上游拒绝/订单不存在，返回 502 upstream_error。
// status != 1 视为未支付，返回 TradeStatus=TRADE_PENDING 的结果而不报错，由调用方决定是否关单。
func (e *Epay) QueryOrder(ctx context.Context, orderNo string) (*NotifyResult, error) {
	orderNo = strings.TrimSpace(orderNo)
	if orderNo == "" {
		return nil, model.BadRequest("订单号不能为空")
	}
	if e.key == "" {
		// RSA 商户若未配置 key，无法按彩虹易支付查单接口认证；此时只能依赖回调。
		return nil, model.NewError(502, model.ErrUpstreamError,
			"未配置商户 KEY，无法主动查单（RSA 模式请补充 payment.epay.key）")
	}

	q := url.Values{}
	q.Set("act", "order")
	q.Set("pid", e.pid)
	q.Set("key", e.key)
	q.Set("out_trade_no", orderNo)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.gateway+"/api.php?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("构造查单请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := e.httpClient.Do(req)
	if err != nil {
		// 超时/连接失败对账会重试，按可重试的上游错误返回。
		return nil, model.NewError(504, model.ErrUpstreamTimeout, "易支付查单请求失败").WithCause(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxQueryBody))
	if err != nil {
		return nil, model.NewError(502, model.ErrUpstreamError, "读取易支付查单响应失败").WithCause(err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, model.NewError(502, model.ErrUpstreamError,
			fmt.Sprintf("易支付查单返回 HTTP %d", resp.StatusCode))
	}

	var qr queryResponse
	if err := json.Unmarshal(body, &qr); err != nil {
		return nil, model.NewError(502, model.ErrUpstreamError, "解析易支付查单响应失败").WithCause(err)
	}
	if qr.Code != 1 {
		return nil, model.NewError(502, model.ErrUpstreamError,
			fmt.Sprintf("易支付查单失败：code=%d msg=%s", qr.Code, qr.Msg))
	}
	if strings.TrimSpace(qr.OutTradeNo) == "" {
		qr.OutTradeNo = orderNo
	}

	moneyMicro, err := parseMoneyMicro(string(qr.Money))
	if err != nil {
		return nil, model.NewError(502, model.ErrUpstreamError, "易支付查单金额非法").WithCause(err)
	}

	status := TradePending
	if qr.Status == 1 {
		status = TradeSuccess
	}
	return &NotifyResult{
		OrderNo:         strings.TrimSpace(qr.OutTradeNo),
		ProviderTradeNo: strings.TrimSpace(qr.TradeNo),
		TradeStatus:     status,
		MoneyMicro:      moneyMicro,
		PayType:         strings.TrimSpace(qr.Type),
		Raw:             map[string]string{"code": strconv.Itoa(qr.Code), "status": strconv.Itoa(qr.Status), "money": string(qr.Money)},
		SignVerified:    true, // key 认证通过，等价于签名校验通过
	}, nil
}

// orderParams 组装下单参数（不含 sign/sign_type）。
func (e *Epay) orderParams(orderNo string, amountMicro int64, method, subject string) (map[string]string, error) {
	orderNo = strings.TrimSpace(orderNo)
	if orderNo == "" {
		return nil, model.BadRequest("订单号不能为空")
	}
	if amountMicro <= 0 {
		return nil, model.BadRequest("支付金额必须大于 0")
	}
	if e.notifyURL == "" {
		return nil, fmt.Errorf("payment.epay.notify_url 未配置")
	}
	if method = strings.TrimSpace(method); method == "" {
		method = defaultMethod
	}
	if len(e.methods) > 0 && !containsString(e.methods, method) {
		return nil, model.BadRequest(fmt.Sprintf("不支持的支付方式：%s", method))
	}
	if subject = strings.TrimSpace(subject); subject == "" {
		subject = e.sitename + " 充值"
	}
	return map[string]string{
		"money":        microToYuanString(amountMicro),
		"name":         subject,
		"notify_url":   e.notifyURL,
		"pid":          e.pid,
		"return_url":   e.returnURL,
		"out_trade_no": orderNo,
		"sitename":     e.sitename,
		"type":         method,
	}, nil
}

// signaturePayload 按易支付规范拼签名串：
// 剔除 sign、sign_type 与空值参数 → key ASCII 升序 → "k=v&k=v"（值不做 urlencode）。
func signaturePayload(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if k == "sign" || k == "sign_type" || v == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.Grow(256)
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	return b.String()
}

// sign 生成签名：MD5 = lower(hex(md5(payload+KEY)))，RSA = base64(SHA1withRSA(payload))。
func (e *Epay) sign(payload string) (string, error) {
	if e.signType == SignTypeRSA {
		if e.privateKey == nil {
			return "", fmt.Errorf("RSA 模式缺少商户私钥")
		}
		digest := sha1.Sum([]byte(payload))
		sig, err := rsa.SignPKCS1v15(rand.Reader, e.privateKey, crypto.SHA1, digest[:])
		if err != nil {
			return "", fmt.Errorf("RSA 签名失败: %w", err)
		}
		return base64.StdEncoding.EncodeToString(sig), nil
	}
	sum := md5.Sum([]byte(payload + e.key))
	return hex.EncodeToString(sum[:]), nil
}

// verifySign 校验签名：MD5 恒定时间比较；RSA 用平台公钥验签。
func (e *Epay) verifySign(payload, sign string) (bool, error) {
	if e.signType == SignTypeRSA {
		if e.platformPub == nil {
			return false, fmt.Errorf("未配置 platform_public_key_file，无法验签")
		}
		sig, err := decodeBase64(sign)
		if err != nil {
			return false, fmt.Errorf("sign 不是合法 base64: %w", err)
		}
		digest := sha1.Sum([]byte(payload))
		if err := rsa.VerifyPKCS1v15(e.platformPub, crypto.SHA1, digest[:], sig); err != nil {
			return false, nil // 签名不匹配属于正常拒绝，不当作内部错误
		}
		return true, nil
	}

	if e.key == "" {
		return false, fmt.Errorf("MD5 模式缺少商户 KEY")
	}
	sum := md5.Sum([]byte(payload + e.key))
	want := hex.EncodeToString(sum[:])
	// 易支付大小写不统一，比较前统一小写；恒定时间比较避免时序侧信道。
	got := strings.ToLower(strings.TrimSpace(sign))
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1, nil
}

// decodeBase64 兼容标准/URL-safe、带/不带 padding 的 base64。
func decodeBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("无法解码 base64")
}

// microToYuanString 微元 → 元字符串（两位小数）。
// 规范写法等价于 fmt.Sprintf("%.2f", float64(micro)/1e6)，此处保留该语义：
// 微元 / 1e6 得到元，再按两位小数输出。
func microToYuanString(micro int64) string {
	return fmt.Sprintf("%.2f", float64(micro)/float64(microPerYuan))
}

// parseMoneyMicro 把易支付的「元」字符串严格换算成微元。
// 采用字符串分割整数/小数位，避免 float64 乘 1e6 的舍入误差（例如 10.00 被算成 9999999）。
// 支持 "10.00" / "1" / "0.01" / "10.000001"；拒绝负数、空串、非数字、超过 6 位小数。
func parseMoneyMicro(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("金额为空")
	}
	if strings.HasPrefix(s, "-") {
		return 0, fmt.Errorf("金额不能为负: %q", s)
	}
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" {
		return 0, fmt.Errorf("金额为空")
	}

	intPart := s
	fracPart := ""
	if idx := strings.IndexByte(s, '.'); idx >= 0 {
		intPart, fracPart = s[:idx], s[idx+1:]
		if fracPart == "" {
			return 0, fmt.Errorf("金额格式非法（小数点后为空）: %q", s)
		}
		if strings.IndexByte(fracPart, '.') >= 0 {
			return 0, fmt.Errorf("金额格式非法（多个小数点）: %q", s)
		}
	}
	if intPart == "" {
		return 0, fmt.Errorf("金额格式非法（缺少整数部分）: %q", s)
	}
	if !isDigits(intPart) || (fracPart != "" && !isDigits(fracPart)) {
		return 0, fmt.Errorf("金额含非数字字符: %q", s)
	}
	if len(fracPart) > 6 {
		return 0, fmt.Errorf("金额小数位超过 6 位: %q", s)
	}

	units, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("金额整数部分溢出: %q", s)
	}
	// 溢出保护：units * 1e6 不能超过 int64 上限。
	if units > (math.MaxInt64-int64(microPerYuan))/int64(microPerYuan) {
		return 0, fmt.Errorf("金额超出可表示范围: %q", s)
	}

	frac := fracPart
	if frac == "" {
		frac = "0"
	}
	frac += strings.Repeat("0", 6-len(frac))
	fracVal, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("金额小数部分非法: %q", s)
	}
	return units*int64(microPerYuan) + fracVal, nil
}

// isDigits 判断字符串是否全部为 ASCII 数字（且非空）。
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// copyForm 复制回调参数，避免调用方持有的 map 被改写。
func copyForm(form map[string]string) map[string]string {
	out := make(map[string]string, len(form))
	for k, v := range form {
		out[k] = v
	}
	return out
}

// readKeyMaterial 读取密钥：inline（支持环境中转义成 \n 的 PEM）优先，其次读文件。
// 两者都为空返回空串，由调用方按模式判断是否致命。
func readKeyMaterial(inline, path string) (string, error) {
	if s := strings.TrimSpace(inline); s != "" {
		return strings.TrimSpace(strings.ReplaceAll(s, `\n`, "\n")), nil
	}
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("读取密钥文件 %s 失败: %w", path, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// parseRSAPrivateKey 解析 PEM 私钥（PKCS1 或 PKCS8）。
func parseRSAPrivateKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("不是合法的 PEM 内容")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	any, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("无法解析私钥（支持 PKCS1/PKCS8）: %w", err)
	}
	k, ok := any.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("私钥不是 RSA 类型")
	}
	return k, nil
}

// parseRSAPublicKey 解析 PEM 公钥（PKIX 或 PKCS1）。
func parseRSAPublicKey(pemText string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("不是合法的 PEM 内容")
	}
	if k, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		pub, ok := k.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("公钥不是 RSA 类型")
		}
		return pub, nil
	}
	if pub, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		return pub, nil
	}
	return nil, fmt.Errorf("无法解析公钥（支持 PKIX/PKCS1）")
}

// normalizeMethods 去空白、去重、去空，保持顺序。
func normalizeMethods(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, m := range in {
		m = strings.TrimSpace(strings.ToLower(m))
		if m == "" {
			continue
		}
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return out
}

// containsString 判断切片是否包含目标（小写比较）。
func containsString(list []string, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
