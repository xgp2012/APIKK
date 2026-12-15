package httpapi

// 本文件是 httpapi 与 internal/payment 的唯一适配点（其余 handler 只调用这里的方法）。
// 目的：把第三方支付 SDK/签名的细节收拢到一处，支付实现变动时不必改 handler。
//
// 契约（docs/CONTRACTS.md 第 2 节）：
//   payment.NewEpay(cfg config.EpayConfig) (*Epay, error)
//   (*Epay).BuildPayURL(orderNo string, amountMicro int64, method, subject string) (string, error)
//   (*Epay).VerifyNotify(form map[string]string) (*NotifyResult, error)
//   (*Epay).QueryOrder(ctx, orderNo) (*NotifyResult, error)

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/payment"
)

var (
	epayMu    sync.Mutex
	epayCache = map[*Server]*payment.Epay{}
	// epayErrCache 缓存构造失败的原因，避免每次请求都重复读文件/解析私钥。
	epayErrCache = map[*Server]error{}
)

// epayEnabled 是否启用易支付通道。
func (s *Server) epayEnabled() bool {
	return s.Cfg != nil && s.Cfg.Payment.Epay.Enabled
}

// epayClient 构造（并缓存）易支付客户端。
// 配置错误（缺 gateway/pid/key、RSA 私钥不可读）一律返回 error，由调用方转成 5xx，
// 绝不在缺配置时静默降级为「跳过验签」，否则回调可被伪造（plan 14.1）。
func (s *Server) epayClient() (*payment.Epay, error) {
	if s.Cfg == nil {
		return nil, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "配置未装配")
	}
	epayMu.Lock()
	defer epayMu.Unlock()
	if c, ok := epayCache[s]; ok {
		return c, nil
	}
	if err, ok := epayErrCache[s]; ok && err != nil {
		return nil, err
	}
	c, err := payment.NewEpay(s.Cfg.Payment.Epay)
	if err != nil {
		epayErrCache[s] = model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable,
			"易支付配置不可用: "+err.Error()).WithCause(err)
		return nil, epayErrCache[s]
	}
	epayCache[s] = c
	return c, nil
}

// buildPayURL 生成收银台跳转地址。
func (s *Server) buildPayURL(orderNo string, amountMicro int64, method, subject string) (string, error) {
	c, err := s.epayClient()
	if err != nil {
		return "", err
	}
	return c.BuildPayURL(orderNo, amountMicro, method, subject)
}

// verifyEpayNotify 校验回调（验签 → pid → trade_status → 金额换算）。
func (s *Server) verifyEpayNotify(form map[string]string) (*payment.NotifyResult, error) {
	c, err := s.epayClient()
	if err != nil {
		return nil, err
	}
	return c.VerifyNotify(form)
}

// queryEpayOrder 主动查单（reconcile 兜底用；控制面 /orders/{no} 也可用于「刷新支付状态」）。
func (s *Server) queryEpayOrder(ctx context.Context, orderNo string) (*payment.NotifyResult, error) {
	c, err := s.epayClient()
	if err != nil {
		return nil, err
	}
	return c.QueryOrder(ctx, orderNo)
}

// collectForm 把 r.PostForm 归一成 map[string]string（取每个键的第一个值）。
// 易支付回调是 application/x-www-form-urlencoded 纯文本协议，不使用 JSON。
func collectForm(r *http.Request) (map[string]string, error) {
	if err := r.ParseForm(); err != nil {
		return nil, model.BadRequest("回调表单解析失败: " + err.Error())
	}
	out := make(map[string]string, len(r.PostForm))
	for k, v := range r.PostForm {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	// 兼容 query 上带参数的回调（部分易支付实现走 GET 通知）。
	for k, v := range r.URL.Query() {
		if _, exists := out[k]; exists || len(v) == 0 {
			continue
		}
		out[k] = v[0]
	}
	return out, nil
}

// formRawText 把回调参数还原成稳定的「k=v&k=v」报文用于留档（orders.raw_notify）。
// 说明：原始字节流在 ParseForm 后已丢失，这里按参数表重建；对账只关心字段值，
// 重建串足以定位金额/订单号/交易号差异。
func formRawText(form map[string]string) string {
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	// 稳定排序，便于 diff 与审计比对。
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	vals := url.Values{}
	for _, k := range keys {
		vals.Set(k, form[k])
	}
	return strings.TrimSpace(vals.Encode())
}
