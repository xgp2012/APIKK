// Package proxy 实现数据面（httpapi.DataPlane）：兼容层入口 → 鉴权 → 白名单 → 限流 →
// 定价 → 预扣 → 路由 → 转发 → 结算/释放 → 计量。
//
// 热路径不碰 MySQL 的原则（plan 7.1 / 12 / 16.6）：
//   - 令牌与分组：auth.Service.AuthenticateAPIKey 内部走本地 LRU(30s) → Redis → MySQL 回填，
//     网关这一层不再直接查 tokens/users 表；
//   - 定价：catalog.Service.Pricing 带进程内缓存 + 版本号失效，命中时零 DB 往返；
//   - 渠道候选：routing.Router 用 store 层的渠道缓存，熔断/并发计数走 Redis；
//   - 额度：quota.Reserve 的余额读是唯一的权威 DB 读（资金正确性优先，plan 5 不变量 2），
//     热点余额可后续加 Redis 影子额度（M1）；本层不做任何余额缓存判定；
//   - 计量：usage.Sink.Enqueue 非阻塞入缓冲，落库由独立协程批量完成。
//
// 因此单次请求的附加延迟 ≈ 1 次余额读（可缓存化）+ 1 次 Redis 限流 + 1 次缓存定价查询，
// 目标为 P99 ≤ 15ms（plan 2 节 SLO）。
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/billing"
	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/catalog"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/httpapi"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/quota"
	"github.com/gatehub/gatehub/internal/ratelimit"
	"github.com/gatehub/gatehub/internal/routing"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/sse"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/upstream"
	"github.com/gatehub/gatehub/internal/usage"
)

const (
	// maxChatBody chat 类请求体上限（plan 12：chat 8MB）。
	maxChatBody = 8 << 20
	// maxMediaBody 图片/音频请求体上限（plan 12：64MB）。
	maxMediaBody = 64 << 20
	// maxErrorBody 上游错误体读取上限，只用于拼错误消息。
	maxErrorBody = 256 << 10

	// defaultChannelTimeout 渠道未配置 timeout_ms 时的兜底超时。
	defaultChannelTimeout = 120 * time.Second
	// nonStreamTotalTimeout 非流式请求的总超时（含上游生成时间）。
	nonStreamTotalTimeout = 300 * time.Second
	// settleTimeout 结算/释放的独立超时（客户端断开后仍必须完成记账）。
	settleTimeout = 3 * time.Second

	// headerChannel / headerCost / headerEstimated / headerRoute 响应头（CONTRACTS 3.6）。
	headerChannel   = "X-GateHub-Channel"
	headerCost      = "X-GateHub-Cost"
	headerEstimated = "X-GateHub-Usage-Estimated"
	headerRoute     = "X-GateHub-Route"
	headerDegraded  = "X-GateHub-Degraded"
	// headerPriceSource 本次计费用的定价来源：channel（渠道显式价，无倍率）| global（全局价 × 倍率）。
	headerPriceSource = "X-GateHub-Price-Source"
	// trailerCostFinal 流式响应结算后的实际费用（流式开始时无法预知，用 trailer 回填）。
	trailerCostFinal = "X-GateHub-Cost-Final"

	// routeName 直连形态（经 CDN 时由边缘改写，见 plan 16.7）。
	routeName = "direct"

	// defaultGroup 分组缺失时的兜底。
	defaultGroup = "default"
)

// Deps 数据面依赖（字段名与 docs/CONTRACTS.md 第 2 节逐字一致）。
type Deps struct {
	Cfg     *config.Config
	Log     *slog.Logger
	Store   store.Store
	Cache   cache.Cache
	Limiter ratelimit.Limiter
	Quota   quota.Service
	Auth    auth.Service
	Catalog *catalog.Service
	Sink    *usage.Sink
	Router  *routing.Router
	// ChannelPrices 渠道模型显式价（可选能力）。
	// 命中 (channel, model, group) 时改用该单价，且**不乘任何倍率**；
	// 未装配或未命中时回落到 Catalog 全局价 × 倍率，行为不变。
	ChannelPrices cpricing.Repo
}

// Server 数据面服务器，实现 httpapi.DataPlane。
type Server struct {
	Deps
	log    *slog.Logger
	cipher *security.Cipher
	// clients 每渠道独立 *http.Client（独立连接池，plan 12）。
	clients sync.Map
	now     func() time.Time
}

// 编译期确认实现 httpapi.DataPlane。
var _ httpapi.DataPlane = (*Server)(nil)

// New 构造数据面服务器。
func New(d Deps) (*Server, error) {
	if d.Cfg == nil {
		return nil, errors.New("proxy: 缺少配置")
	}
	if d.Auth == nil {
		return nil, errors.New("proxy: 缺少 auth.Service")
	}
	if d.Quota == nil {
		return nil, errors.New("proxy: 缺少 quota.Service")
	}
	if d.Catalog == nil {
		return nil, errors.New("proxy: 缺少 catalog.Service")
	}
	if d.Router == nil {
		return nil, errors.New("proxy: 缺少 routing.Router")
	}
	log := d.Log
	if log == nil {
		log = slog.Default()
	}

	// 主密钥加载一次（plan 14.3：文件优先，env 次之，都缺失则临时密钥并告警）。
	envVal := ""
	if d.Cfg.Crypto.MasterKeyEnv != "" {
		envVal = os.Getenv(d.Cfg.Crypto.MasterKeyEnv)
	}
	key, ephemeral, err := security.LoadKeyOrEnv(d.Cfg.Crypto.MasterKeyFile, envVal)
	if err != nil {
		return nil, fmt.Errorf("proxy: 加载主密钥: %w", err)
	}
	cipher, err := security.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("proxy: 初始化密钥器: %w", err)
	}
	if ephemeral {
		log.Warn("未找到 crypto.master_key_file/env，使用进程内临时主密钥：重启后历史渠道密文将无法解密",
			"file", d.Cfg.Crypto.MasterKeyFile, "env", d.Cfg.Crypto.MasterKeyEnv)
	}

	return &Server{Deps: d, log: log, cipher: cipher, now: time.Now}, nil
}

// ---------------------------------------------------------------------------
// 入口
// ---------------------------------------------------------------------------

// ServeHTTP 处理 /v1/* 与 /v1beta/* 请求。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := s.now()
	reqID := httpapi.RequestIDFrom(r.Context())
	clientIP := httpapi.ClientIP(r)

	// 统一回填：路由形态 + 请求 ID（httpapi 中间件已设时这里是幂等覆盖）。
	w.Header().Set(headerRoute, routeName)
	if reqID != "" {
		w.Header().Set("X-Request-Id", reqID)
	}

	ep, err := parseEndpoint(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if ep.kind == kindModelsList || ep.kind == kindModelGet {
		s.serveModels(w, r, ep, reqID, clientIP, start)
		return
	}

	body, err := readRequestBody(r, ep.maxBody)
	if err != nil {
		writeError(w, err)
		return
	}

	canon, slug, promptText, err := decodeRequest(ep, body)
	if err != nil {
		writeError(w, err)
		return
	}

	// [3] 鉴权（<1ms，热路径无 MySQL；详见包注释）。
	principal, err := s.Auth.AuthenticateAPIKey(r.Context(), bearerToken(r), clientIP)
	if err != nil {
		writeError(w, err)
		return
	}
	if principal == nil || principal.Token == nil || principal.User == nil {
		writeError(w, model.Unauthorized("鉴权结果不完整"))
		return
	}
	token := principal.Token
	user := principal.User

	// 模型白名单。
	if !token.ModelAllowed(slug) {
		writeError(w, model.NewError(http.StatusForbidden, model.ErrModelNotAllowed,
			"当前令牌无权访问模型 "+slug))
		return
	}

	group := principal.Group.Name
	if strings.TrimSpace(group) == "" {
		group = defaultGroup
	}
	ratio := principal.Ratio
	if ratio <= 0 {
		ratio = 1
	}
	modelRatio := 1.0

	// [4] 限流：令牌 QPS（令牌覆盖优先）+ 用户 QPS（分组 RPM 覆盖优先）。
	rl, err := s.checkRateLimits(r.Context(), principal, group)
	if err != nil {
		applyRateHeaders(w, rl)
		s.enqueueRejected(r, ep, reqID, clientIP, user.ID, token.ID, slug, group, start, err)
		writeError(w, err)
		return
	}
	applyRateHeaders(w, rl)

	// [5a] 定价：无定价即不可用（403，避免「免费无限调用」）。
	pricing, err := s.Catalog.Pricing(r.Context(), slug, group)
	if err != nil || pricing == nil {
		e := model.NewError(http.StatusForbidden, model.ErrModelNotAllowed,
			fmt.Sprintf("模型 %s 在分组 %s 未定价或未开放", slug, group))
		s.enqueueRejected(r, ep, reqID, clientIP, user.ID, token.ID, slug, group, start, e)
		writeError(w, e)
		return
	}

	// [5b] 预扣：输入 token 用本地估算，输出按 max_tokens 上限，再乘安全边际。
	promptTokens := estimateTokens(promptText)
	maxOut := canon.MaxTokens
	if maxOut <= 0 {
		maxOut = s.Cfg.Pricing.DefaultMaxTokens
	}
	if maxOut <= 0 {
		maxOut = 4096
	}
	estimate := billing.EstimateMaxCost(pricing, promptTokens, maxOut, ratio, modelRatio)
	// 渠道显式价可能高于全局价：预扣按「本模型本分组所有渠道价里的最高价」再算一次，
	// 取两者的大值，避免结算时才发现预扣不足（结算差额由 quota.Settle 补扣）。
	if s.ChannelPrices != nil {
		if maxP, cpErr := s.ChannelPrices.MaxForGroupModel(r.Context(), slug, group, s.now()); cpErr == nil && maxP != nil {
			if alt := billing.EstimateMaxCost(maxP.ToModelPricing(), promptTokens, maxOut, 1, 1); alt > estimate {
				estimate = alt
			}
		}
	}
	estimate = billing.ApplySafetyMargin(estimate, s.Cfg.Billing.SafetyMargin)
	if estimate < 1 {
		estimate = 1 // 保证始终有一条 hold 记录可结算，避免零金额请求走异常分支
	}
	reservation, err := s.Quota.Reserve(r.Context(), quota.ReserveInput{
		UserID:      user.ID,
		TokenID:     token.ID,
		AmountMicro: estimate,
		TTL:         s.Cfg.Usage.HoldTTL,
	})
	if err != nil {
		s.enqueueRejected(r, ep, reqID, clientIP, user.ID, token.ID, slug, group, start, err)
		writeError(w, err)
		return
	}

	// [6]-[9] 路由 → 转发 → 结算。
	c := &call{
		server:       s,
		w:            w,
		r:            r,
		ep:           ep,
		canon:        canon,
		slug:         slug,
		group:        group,
		ratio:        ratio,
		modelRatio:   modelRatio,
		pricing:      pricing,
		reservation:  reservation,
		promptTokens: promptTokens,
		reqID:        reqID,
		clientIP:     clientIP,
		start:        start,
		rl:           rl,
		userID:       user.ID,
		tokenID:      token.ID,
		stream:       canon.Stream,
	}
	c.run()
}

// serveModels 处理 GET /v1/models 与 GET /v1/models/{model}。
func (s *Server) serveModels(w http.ResponseWriter, r *http.Request, ep *endpoint, reqID, clientIP string, start time.Time) {
	if r.Method != http.MethodGet {
		writeError(w, model.NewError(http.StatusMethodNotAllowed, model.ErrInvalidRequest, "该接口仅支持 GET"))
		return
	}
	principal, err := s.Auth.AuthenticateAPIKey(r.Context(), bearerToken(r), clientIP)
	if err != nil {
		writeError(w, err)
		return
	}
	if principal == nil || principal.Token == nil {
		writeError(w, model.Unauthorized("鉴权结果不完整"))
		return
	}
	token := principal.Token

	if ep.kind == kindModelGet {
		info, err := s.Catalog.GetModel(r.Context(), ep.model)
		if err != nil || info == nil || !info.IsPublic || !token.ModelAllowed(info.Slug) {
			writeError(w, model.NotFound("模型不存在或未对当前令牌开放"))
			return
		}
		writeJSON(w, http.StatusOK, modelItem(info))
		return
	}

	models, err := s.Catalog.ListModels(r.Context(), true)
	if err != nil {
		writeError(w, model.Internal(fmt.Errorf("proxy: 列出模型: %w", err)))
		return
	}
	data := make([]map[string]any, 0, len(models))
	for i := range models {
		if !token.ModelAllowed(models[i].Slug) {
			continue
		}
		data = append(data, modelItem(&models[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
	_ = reqID
	_ = start
}

// modelItem 组装 OpenAI 格式模型条目。
func modelItem(m *model.ModelInfo) map[string]any {
	created := m.CreatedAt.Unix()
	if m.CreatedAt.IsZero() {
		created = 0
	}
	owner := m.Provider
	if owner == "" {
		owner = "gatehub"
	}
	return map[string]any{
		"id":       m.Slug,
		"object":   "model",
		"created":  created,
		"owned_by": owner,
	}
}

// ---------------------------------------------------------------------------
// 限流
// ---------------------------------------------------------------------------

// rateInfo 限流结果，用于回填 X-RateLimit-*。
type rateInfo struct {
	Limit     int
	Remaining int
	ResetAt   time.Time
	Degraded  bool
}

// checkRateLimits 令牌 QPS + 用户 QPS 双层限流（plan 7.1 第 4 步）。
func (s *Server) checkRateLimits(ctx context.Context, p *auth.Principal, group string) (rateInfo, error) {
	out := rateInfo{}
	if s.Limiter == nil {
		return out, nil
	}
	tokenQPS := 0
	if p.Token != nil {
		tokenQPS = p.Token.RateLimitQPS
	}
	if tokenQPS <= 0 {
		tokenQPS = s.Cfg.RateLimit.DefaultTokenQPS
	}
	userQPS := s.Cfg.RateLimit.DefaultUserQPS
	// 分组覆盖：分组只配了 RPM 时按 RPM/60 折算，至少 1 QPS。
	if p.Group.RPMLimit > 0 {
		if q := p.Group.RPMLimit / 60; q >= 1 {
			userQPS = q
		} else {
			userQPS = 1
		}
	}

	var strict rateInfo
	decided := false
	decide := func(d ratelimit.Decision) {
		if d.Degraded {
			out.Degraded = true
		}
		if !decided {
			strict = rateInfo{Limit: d.Limit, Remaining: d.Remaining, ResetAt: d.ResetAt}
			decided = true
			return
		}
		if d.Remaining < strict.Remaining {
			strict.Remaining = d.Remaining
		}
		if d.ResetAt.After(strict.ResetAt) {
			strict.ResetAt = d.ResetAt
		}
	}

	if tokenQPS > 0 && p.Token != nil {
		d, err := s.Limiter.Allow(ctx, "rl:tok:"+strconv.FormatUint(p.Token.ID, 10), tokenQPS, time.Second)
		if err != nil {
			s.log.Debug("令牌限流查询失败，放行", "err", err.Error())
		} else {
			decide(d)
			if !d.Allowed {
				observability.RateLimited.WithLabelValues("token").Inc()
				return withRate(out, strict), model.TooManyRequests(model.ErrRateLimited,
					fmt.Sprintf("令牌 QPS 超限（%d/s），请重试", tokenQPS))
			}
		}
	}
	if userQPS > 0 && p.User != nil {
		d, err := s.Limiter.Allow(ctx, "rl:usr:"+strconv.FormatUint(p.User.ID, 10), userQPS, time.Second)
		if err != nil {
			s.log.Debug("用户限流查询失败，放行", "err", err.Error())
		} else {
			decide(d)
			if !d.Allowed {
				observability.RateLimited.WithLabelValues("user").Inc()
				return withRate(out, strict), model.TooManyRequests(model.ErrRateLimited,
					fmt.Sprintf("账号 QPS 超限（%d/s），请重试", userQPS))
			}
		}
	}
	_ = group
	return withRate(out, strict), nil
}

// withRate 合并降级标记与严格的那一份窗口信息。
func withRate(out, strict rateInfo) rateInfo {
	out.Limit = strict.Limit
	out.Remaining = strict.Remaining
	out.ResetAt = strict.ResetAt
	return out
}

// applyRateHeaders 回填限流响应头。
func applyRateHeaders(w http.ResponseWriter, rl rateInfo) {
	if rl.Limit > 0 {
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(rl.Limit))
	}
	if rl.Remaining >= 0 && rl.Limit > 0 {
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(rl.Remaining))
	}
	if !rl.ResetAt.IsZero() {
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rl.ResetAt.Unix(), 10))
	}
	if rl.Degraded {
		w.Header().Set(headerDegraded, "ratelimit")
	}
}

// ---------------------------------------------------------------------------
// 单次请求的状态机
// ---------------------------------------------------------------------------

// call 一次数据面请求的全部状态（便于把转发逻辑拆成小方法）。
type call struct {
	server *Server
	w      http.ResponseWriter
	r      *http.Request
	ep     *endpoint

	canon      *upstream.CanonicalRequest
	slug       string
	group      string
	ratio      float64
	modelRatio float64
	pricing    *model.ModelPricing

	reservation  *quota.Reservation
	promptTokens int

	reqID, clientIP string
	start           time.Time
	rl              rateInfo
	userID, tokenID uint64
	stream          bool
}

// outcome 单次转发尝试的结果。
type outcome struct {
	committed bool // 已向客户端写出响应（成功或最终错误）
	retry     bool // 未写出任何字节，可换渠道重试
	status    int
	usage     upstream.Usage
	estimated bool
	cost      int64
	ttft      time.Duration
	upstream  time.Duration
	channelID uint64
	code      model.ErrorCode
	err       *model.GatewayError
}

// run 执行「路由 → 转发 → 结算」的整体流程，含渠道重试。
func (c *call) run() {
	s := c.server
	retryMax := s.Cfg.Routing.RetryMax
	if retryMax < 0 {
		retryMax = 0
	}
	exclude := make([]uint64, 0, retryMax+1)
	var last outcome

	for attempt := 0; attempt <= retryMax; attempt++ {
		ch, err := s.Router.Pick(c.r.Context(), c.slug, c.group, exclude)
		if err != nil {
			last.err = model.AsError(err)
			last.code = last.err.Code
			break
		}
		out := c.attempt(ch)
		// 无论成败都要归还渠道并发计数（与 Pick 成对）。
		s.Router.Release(ch.ID)

		if out.retry && attempt < retryMax {
			exclude = append(exclude, ch.ID)
			last = out
			continue
		}
		last = out
		break
	}

	if last.committed {
		return
	}
	c.fail(last)
}

// attempt 一次上游转发：组装请求 → 发送 → 成功则转发并结算，失败返回可重试标记。
func (c *call) attempt(ch *model.Channel) outcome {
	s := c.server
	out := outcome{channelID: ch.ID}

	adapter, ok := upstream.Get(ch.Type)
	if !ok {
		out.err = model.NewError(http.StatusServiceUnavailable, model.ErrNoAvailableChannel,
			"渠道类型未注册适配器: "+ch.Type)
		out.code = out.err.Code
		s.Router.ReportFailure(ch.ID, out.code)
		return out
	}

	apiKey, err := s.decryptKey(ch)
	if err != nil {
		out.err = model.Internal(fmt.Errorf("proxy: 解密渠道 %d 密钥: %w", ch.ID, err))
		out.code = out.err.Code
		s.Router.ReportFailure(ch.ID, out.code)
		return out
	}

	// 上游模型名：渠道配置了模型映射时由适配器/渠道侧改写，这里先用请求中的 slug。
	req := *c.canon
	req.Model = c.slug

	upCtx := c.r.Context()
	cancel := func() {}
	if !c.stream {
		upCtx, cancel = context.WithTimeout(upCtx, s.channelTimeout(ch)+nonStreamTotalTimeout)
	}
	// 流式：用可取消的子 context，客户端断开时主动中断上游（plan 7.1 关键设计点）。
	upCtx, cancelStream := context.WithCancel(upCtx)
	defer cancelStream()
	defer cancel()
	reqCtx := upCtx

	hreq, err := adapter.BuildRequest(reqCtx, ch.BaseURL, apiKey, &req)
	if err != nil {
		out.err = model.BadRequest("组装上游请求失败").WithCause(err)
		out.code = model.ErrInvalidRequest
		s.Router.ReportFailure(ch.ID, out.code)
		return out
	}
	// 透传客户端的关键头（网关不注入自己的身份）。
	for _, k := range []string{"X-Session-Id", "User-Agent", "Accept-Encoding"} {
		if v := c.r.Header.Get(k); v != "" && hreq.Header.Get(k) == "" {
			hreq.Header.Set(k, v)
		}
	}

	upStart := s.now()
	resp, err := s.clientFor(ch).Do(hreq)
	if err != nil {
		out.upstream = s.now().Sub(upStart)
		out.err = upstreamErrorFromDo(c.r.Context(), err)
		out.code = out.err.Code
		s.Router.ReportFailure(ch.ID, out.code)
		// 连接错误/超时且尚未写出任何字节 → 换渠道重试；客户端主动断开则不重试。
		out.retry = !errors.Is(c.r.Context().Err(), context.Canceled)
		return out
	}
	defer func() {
		// 非流式由解析器读完；流式读完后关闭。
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		ge := adapter.MapError(resp.StatusCode, body)
		if ge == nil {
			ge = model.Upstream(resp.StatusCode, model.ErrUpstreamError, "上游返回错误")
		}
		out.upstream = s.now().Sub(upStart)
		out.err = ge
		out.code = ge.Code
		out.status = resp.StatusCode
		s.Router.ReportFailure(ch.ID, out.code)
		observability.UpstreamErrors.WithLabelValues(strconv.FormatUint(ch.ID, 10), string(ge.Code)).Inc()
		// 429/5xx 可重试（此时一个字节都没写给客户端）。
		out.retry = ge.Retryable
		return out
	}

	// 判断是否流式：客户端要求，或上游直接给了 event-stream。
	if c.stream || strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return c.streamOutcome(ch, resp, adapter, upStart, out)
	}
	return c.jsonOutcome(ch, resp, adapter, upStart, out)
}

// priceFor 取本次请求真正用于计费的定价与倍率。
//
// 规则（product 决策：渠道价完全替代倍率）：
//   - 命中 (channel, model, group) 的渠道显式价 → 用该单价，倍率恒为 1；
//   - 未命中（或未装配渠道价仓储）→ 全局定价 × 分组倍率，行为与之前完全一致。
func (c *call) priceFor(ch *model.Channel) (*model.ModelPricing, float64, float64, cpricing.Source) {
	if ch != nil && c.server.ChannelPrices != nil {
		if cp, err := c.server.ChannelPrices.Get(c.r.Context(), ch.ID, c.slug, c.group, c.server.now()); err == nil && cp != nil {
			return cpricing.Resolve(c.pricing, cp, c.ratio, c.modelRatio)
		}
	}
	return cpricing.Resolve(c.pricing, nil, c.ratio, c.modelRatio)
}

// jsonOutcome 非流式：解析 → 结算 → 回写。
func (c *call) jsonOutcome(ch *model.Channel, resp *http.Response, adapter upstream.Adapter, upStart time.Time, out outcome) outcome {
	s := c.server
	canonical, err := adapter.ParseResponse(c.r.Context(), resp)
	if err != nil {
		out.upstream = s.now().Sub(upStart)
		out.err = model.AsError(err)
		out.code = out.err.Code
		s.Router.ReportFailure(ch.ID, out.code)
		out.retry = true
		return out
	}
	out.upstream = s.now().Sub(upStart)

	usage := canonical.Usage
	out.estimated = false
	if usage.TotalTokens == 0 && usage.PromptTokens == 0 && usage.CompletionTokens == 0 {
		// 上游没给 usage（部分兼容渠道）→ 本地估算并打标（plan 2 计量准确率）。
		text := responseText(canonical)
		usage = upstream.Usage{
			PromptTokens:     c.promptTokens,
			CompletionTokens: estimateTokens(text),
		}
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		usage.Estimated = true
		out.estimated = true
	}

	chargePricing, chargeRatio, chargeModelRatio, priceSource := c.priceFor(ch)
	cost := billing.Calc(chargePricing, usage, chargeRatio, chargeModelRatio)
	actual, err := c.settle(cost)
	if err != nil {
		s.log.Warn("结算失败，按已预扣金额记账", "hold", c.reservation.HoldID, "err", err.Error())
	} else {
		cost = actual
	}

	out.usage = usage
	out.cost = cost
	out.status = http.StatusOK
	out.ttft = out.upstream
	out.committed = true

	// 回填响应头。
	h := c.w.Header()
	h.Set(headerChannel, strconv.FormatUint(ch.ID, 10))
	h.Set(headerCost, strconv.FormatInt(cost, 10))
	h.Set(headerEstimated, strconv.FormatBool(out.estimated))
	h.Set(headerRoute, routeName)
	h.Set(headerPriceSource, string(priceSource))

	ct := canonical.ContentType
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", "no-store")

	body := canonical.RawBody
	if len(body) == 0 {
		b, mErr := json.Marshal(canonical)
		if mErr != nil {
			body = []byte(`{"object":"chat.completion"}`)
		} else {
			body = b
		}
	}
	c.w.WriteHeader(http.StatusOK)
	if _, err := c.w.Write(body); err != nil {
		// 客户端断开：钱已经按 usage 结算，不退款（CONTRACTS 3.5）。
		s.log.Debug("回写响应失败（客户端可能已断开）", "request_id", c.reqID, "err", err.Error())
	}

	s.Router.ReportSuccess(ch.ID)
	observability.TokensTotal.WithLabelValues(c.slug, "prompt").Add(float64(usage.PromptTokens))
	observability.TokensTotal.WithLabelValues(c.slug, "completion").Add(float64(usage.CompletionTokens))
	observability.CostMicro.WithLabelValues(c.slug, c.group).Add(float64(cost))
	observability.UpstreamDuration.WithLabelValues(strconv.FormatUint(ch.ID, 10), ch.Type, c.slug).
		Observe(out.upstream.Seconds())
	c.enqueue(out)
	return out
}

// streamOutcome 流式：逐事件转发并 Flush，结束后按解析到的 usage 结算。
func (c *call) streamOutcome(ch *model.Channel, resp *http.Response, adapter upstream.Adapter, upStart time.Time, out outcome) outcome {
	s := c.server
	out.status = http.StatusOK
	out.committed = true

	h := c.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	h.Set(headerChannel, strconv.FormatUint(ch.ID, 10))
	h.Set(headerEstimated, "false")
	h.Set(headerRoute, routeName)
	// 流式开始时无法预知实际费用：先回填预扣上限，结算后的真实值放 trailer。
	h.Set(headerCost, strconv.FormatInt(c.reservation.AmountMicro, 10))
	h.Add("Trailer", trailerCostFinal)

	c.w.WriteHeader(http.StatusOK)
	flusher, _ := c.w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	parser := sse.NewParser(resp.Body)
	sp := adapter.NewStreamParser()
	clientGone := false
	sawEvent := false

	for {
		ev, err := parser.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// 事件超限/读错误：放弃后续解析，用已有 usage 或估算兜底结算。
			s.log.Debug("SSE 解析中断", "request_id", c.reqID, "err", err.Error())
			break
		}
		if sp != nil {
			_ = sp.OnEvent(ev.Name, ev.Data)
		}
		if !sawEvent {
			sawEvent = true
			out.ttft = s.now().Sub(c.start)
			observability.TTFT.WithLabelValues(strconv.FormatUint(ch.ID, 10), c.slug).
				Observe(out.ttft.Seconds())
		}
		// 原文转发（保持上游事件顺序与字段，不改写 JSON，避免破坏客户端流解析）。
		if err := sse.WriteEvent(c.w, ev); err != nil {
			clientGone = true
			break
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
	out.upstream = s.now().Sub(upStart)

	if sp != nil {
		out.usage = sp.Usage()
	}
	if out.usage.TotalTokens == 0 && out.usage.PromptTokens == 0 && out.usage.CompletionTokens == 0 {
		text := ""
		if sp != nil {
			text = sp.Text()
		}
		out.usage = upstream.Usage{
			PromptTokens:     c.promptTokens,
			CompletionTokens: estimateTokens(text),
		}
		out.usage.TotalTokens = out.usage.PromptTokens + out.usage.CompletionTokens
		out.usage.Estimated = true
		out.estimated = true
	}

	chargePricing, chargeRatio, chargeModelRatio, priceSource := c.priceFor(ch)
	cost := billing.Calc(chargePricing, out.usage, chargeRatio, chargeModelRatio)
	actual, err := c.settle(cost)
	if err != nil {
		s.log.Warn("流式结算失败，按预扣金额记账", "hold", c.reservation.HoldID, "err", err.Error())
	} else {
		cost = actual
	}
	out.cost = cost

	// trailer 回填实际费用（流式头已发出，只能用 trailer）。
	c.w.Header().Set(trailerCostFinal, strconv.FormatInt(cost, 10))
	c.w.Header().Set(headerPriceSource, string(priceSource))
	c.w.Header().Set(headerEstimated, strconv.FormatBool(out.estimated))
	if flusher != nil {
		flusher.Flush()
	}

	if clientGone {
		// 客户端断开：上游已被 defer cancelStream 中断，钱按已解析 usage 结算（不退款）。
		s.log.Info("客户端中断流式请求，已按已用量结算",
			"request_id", c.reqID, "channel", ch.ID, "tokens", out.usage.TotalTokens)
		out.code = ""
	} else {
		s.Router.ReportSuccess(ch.ID)
	}
	observability.TokensTotal.WithLabelValues(c.slug, "prompt").Add(float64(out.usage.PromptTokens))
	observability.TokensTotal.WithLabelValues(c.slug, "completion").Add(float64(out.usage.CompletionTokens))
	observability.CostMicro.WithLabelValues(c.slug, c.group).Add(float64(cost))
	observability.UpstreamDuration.WithLabelValues(strconv.FormatUint(ch.ID, 10), ch.Type, c.slug).
		Observe(out.upstream.Seconds())
	c.enqueue(out)
	return out
}

// fail 最终失败路径：按失败计费规则决定结算还是释放，然后写错误响应并计量。
func (c *call) fail(last outcome) {
	s := c.server

	status := http.StatusServiceUnavailable
	ge := last.err
	if ge == nil {
		ge = model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "无可用上游渠道")
	}
	status = ge.HTTPStatus
	if status == 0 {
		status = http.StatusServiceUnavailable
	}

	// 失败计费（CONTRACTS 3.7）：
	//   5xx / 连接错误 → 仅当 billing.charge_on_upstream_error 为真才收费；
	//   4xx → 仅当 billing.charge_on_client_error 为真才收费。
	charge := false
	switch {
	case status >= 500:
		charge = s.Cfg.Billing.ChargeOnUpstreamError
	case status >= 400:
		charge = s.Cfg.Billing.ChargeOnClientError
	}
	if charge {
		// 按预扣金额全额记账（不退款）：Settle 传实际=预扣，差额为 0。
		if _, err := c.settle(c.reservation.AmountMicro); err != nil {
			s.log.Warn("失败计费结算异常", "hold", c.reservation.HoldID, "err", err.Error())
		}
	} else if err := c.release(); err != nil {
		s.log.Warn("释放预扣失败（将由过期回收兜底）", "hold", c.reservation.HoldID, "err", err.Error())
	}

	last.status = status
	last.code = ge.Code
	last.cost = 0
	c.enqueue(last)
	writeError(c.w, ge)
}

// settle 结算（用独立 context，客户端断开也能记账）。
func (c *call) settle(actual int64) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	return c.server.Quota.Settle(ctx, c.reservation, actual)
}

// release 释放预扣。
func (c *call) release() error {
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	return c.server.Quota.Release(ctx, c.reservation)
}

// enqueue 计量事件（无论成败都记一条，plan 7.3）。
func (c *call) enqueue(out outcome) {
	s := c.server
	if s.Sink == nil {
		return
	}
	latency := s.now().Sub(c.start)
	ev := model.UsageEvent{
		RequestID:        c.reqID,
		UserID:           c.userID,
		TokenID:          c.tokenID,
		ChannelID:        out.channelID,
		ModelSlug:        c.slug,
		Group:            c.group,
		IsStream:         c.stream,
		PromptTokens:     out.usage.PromptTokens,
		CompletionTokens: out.usage.CompletionTokens,
		CacheReadTokens:  out.usage.CacheReadTokens,
		TotalTokens:      out.usage.TotalTokens,
		CostMicro:        out.cost,
		RatioApplied:     c.ratio,
		UsageEstimated:   out.estimated,
		StatusCode:       out.status,
		ErrorCode:        string(out.code),
		LatencyMS:        int(latency.Milliseconds()),
		TTFTMS:           int(out.ttft.Milliseconds()),
		UpstreamMS:       int(out.upstream.Milliseconds()),
		ClientIP:         c.clientIP,
		CreatedAt:        s.now().UTC(),
	}
	s.Sink.Enqueue(ev)
}

// enqueueRejected 在鉴权/限流/定价/预扣阶段失败时也记一条（无渠道、无费用）。
func (s *Server) enqueueRejected(r *http.Request, ep *endpoint, reqID, clientIP string, userID, tokenID uint64,
	slug, group string, start time.Time, err error) {
	if s.Sink == nil {
		return
	}
	ge := model.AsError(err)
	status := ge.HTTPStatus
	if status == 0 {
		status = http.StatusInternalServerError
	}
	s.Sink.Enqueue(model.UsageEvent{
		RequestID:  reqID,
		UserID:     userID,
		TokenID:    tokenID,
		ModelSlug:  slug,
		Group:      group,
		IsStream:   ep.stream,
		StatusCode: status,
		ErrorCode:  string(ge.Code),
		LatencyMS:  int(s.now().Sub(start).Milliseconds()),
		ClientIP:   clientIP,
		CreatedAt:  s.now().UTC(),
	})
}

// ---------------------------------------------------------------------------
// 上游客户端
// ---------------------------------------------------------------------------

// clientFor 返回渠道专属 *http.Client（每渠道独立连接池，plan 12）。
// 说明：渠道改了 timeout_ms 需要重启或清空连接池才生效（M0 接受），
// 因为热路径不应每次请求重建 Transport。
func (s *Server) clientFor(ch *model.Channel) *http.Client {
	if v, ok := s.clients.Load(ch.ID); ok {
		return v.(*http.Client)
	}
	tr := &http.Transport{
		MaxIdleConns:          0, // 0 = 不限制总空闲连接
		MaxIdleConnsPerHost:   256,
		MaxConnsPerHost:       0,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
		ResponseHeaderTimeout: s.channelTimeout(ch),
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}
	if ch.ProxyURL != nil && strings.TrimSpace(*ch.ProxyURL) != "" {
		if u, err := url.Parse(strings.TrimSpace(*ch.ProxyURL)); err == nil {
			tr.Proxy = http.ProxyURL(u)
		} else {
			s.log.Warn("渠道代理地址非法，忽略", "channel", ch.ID, "proxy_url", *ch.ProxyURL, "err", err.Error())
		}
	}
	client := &http.Client{Transport: tr}
	actual, _ := s.clients.LoadOrStore(ch.ID, client)
	return actual.(*http.Client)
}

// channelTimeout 渠道超时（timeout_ms，缺省 120s）。
func (s *Server) channelTimeout(ch *model.Channel) time.Duration {
	if ch.TimeoutMS > 0 {
		return time.Duration(ch.TimeoutMS) * time.Millisecond
	}
	return defaultChannelTimeout
}

// decryptKey 解密渠道密钥；密文为空时返回空串（自建/无鉴权渠道）。
func (s *Server) decryptKey(ch *model.Channel) (string, error) {
	if len(ch.APIKeyEnc) == 0 {
		return "", nil
	}
	plain, err := s.cipher.Decrypt(ch.APIKeyEnc)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// upstreamErrorFromDo 把传输层错误归一为网关错误。
func upstreamErrorFromDo(parent context.Context, err error) *model.GatewayError {
	if errors.Is(parent.Err(), context.Canceled) {
		// 客户端主动断开：不属于渠道故障。
		return model.NewError(499, model.ErrUpstreamTimeout, "客户端已断开").WithCause(err)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return model.NewError(http.StatusGatewayTimeout, model.ErrUpstreamTimeout,
			"上游超时").WithCause(err)
	}
	return model.NewError(http.StatusBadGateway, model.ErrUpstreamError,
		"上游连接失败").WithCause(err)
}

// ---------------------------------------------------------------------------
// 入口解析
// ---------------------------------------------------------------------------

// 协议族。
const (
	familyOpenAI    = "openai"
	familyAnthropic = "anthropic"
	familyGemini    = "gemini"
)

// endpoint 请求类型。
const (
	kindChat        = "chat"
	kindCompletions = "completions"
	kindResponses   = "responses"
	kindEmbeddings  = "embeddings"
	kindImages      = "images"
	kindAudio       = "audio"
	kindMessages    = "messages"
	kindGenerate    = "generate"
	kindModelsList  = "models_list"
	kindModelGet    = "model_get"
)

// endpoint 解析结果。
type endpoint struct {
	family  string
	kind    string
	target  string // 传给适配器的 Endpoint（chat/embeddings/images/audio/...）
	model   string // 路径中的模型名（gemini / models/{model}）
	stream  bool   // 路径自带流式（gemini :streamGenerateContent 或 ?alt=sse）
	maxBody int64
}

// parseEndpoint 路径 → 协议族与端点（plan 7.1 第 2 步）。
func parseEndpoint(r *http.Request) (*endpoint, error) {
	p := strings.TrimSuffix(r.URL.Path, "/")
	ep := &endpoint{family: familyOpenAI, maxBody: maxChatBody}

	switch {
	case p == "/v1/models":
		ep.kind, ep.target = kindModelsList, kindModelsList
		return ep, nil
	case strings.HasPrefix(p, "/v1/models/"):
		ep.kind, ep.model = kindModelGet, strings.TrimPrefix(p, "/v1/models/")
		return ep, nil
	case p == "/v1/chat/completions":
		ep.kind, ep.target = kindChat, "chat"
	case p == "/v1/completions":
		ep.kind, ep.target = kindCompletions, "chat"
	case p == "/v1/responses":
		ep.kind, ep.target = kindResponses, "chat" // TODO(M1): 适配器补 responses 协议
	case p == "/v1/embeddings":
		ep.kind, ep.target = kindEmbeddings, "embeddings"
	case strings.HasPrefix(p, "/v1/images/"):
		ep.kind, ep.target = kindImages, "images"
		ep.maxBody = maxMediaBody
	case strings.HasPrefix(p, "/v1/audio/"):
		ep.kind = kindAudio
		ep.target = audioTarget(p)
		ep.maxBody = maxMediaBody
	case p == "/v1/messages":
		ep.family, ep.kind, ep.target = familyAnthropic, kindMessages, "chat"
	case strings.HasPrefix(p, "/v1beta/models/"):
		ep.family, ep.kind, ep.target = familyGemini, kindGenerate, "chat"
		rest := strings.TrimPrefix(p, "/v1beta/models/")
		name, action, found := strings.Cut(rest, ":")
		ep.model = name
		if found {
			switch action {
			case "streamGenerateContent":
				ep.stream = true
			case "generateContent":
			default:
				return nil, model.NotFound("不支持的方法: " + action)
			}
		}
		if strings.EqualFold(r.URL.Query().Get("alt"), "sse") {
			ep.stream = true
		}
	default:
		return nil, model.NotFound("未知的接口路径: " + r.URL.Path)
	}
	if r.Method != http.MethodPost && ep.kind != kindModelsList && ep.kind != kindModelGet {
		return nil, model.NewError(http.StatusMethodNotAllowed, model.ErrInvalidRequest,
			"该接口仅支持 POST")
	}
	return ep, nil
}

// audioTarget 音频端点映射到适配器 endpoint。
func audioTarget(p string) string {
	switch {
	case strings.HasSuffix(p, "/transcriptions"):
		return "audio/transcriptions"
	case strings.HasSuffix(p, "/translations"):
		return "audio/translations"
	case strings.HasSuffix(p, "/speech"):
		return "audio/speech"
	default:
		return "audio/transcriptions"
	}
}

// readRequestBody 读取请求体并做上限保护。
func readRequestBody(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer func() { _ = r.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, model.BadRequest("读取请求体失败")
	}
	if int64(len(body)) > limit {
		return nil, model.NewError(http.StatusRequestEntityTooLarge, model.ErrInvalidRequest,
			fmt.Sprintf("请求体超过 %d 字节上限", limit))
	}
	return body, nil
}

// ---------------------------------------------------------------------------
// 请求体解析
// ---------------------------------------------------------------------------

// decodeRequest 把外部请求体解析为内部统一请求（Canonical），并估算输入文本。
func decodeRequest(ep *endpoint, body []byte) (*upstream.CanonicalRequest, string, string, error) {
	raw := map[string]any{}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&raw); err != nil {
			return nil, "", "", model.BadRequest("请求体不是合法 JSON: " + err.Error())
		}
	}

	slug := stringField(raw, "model")
	if slug == "" {
		slug = ep.model
	}
	if slug == "" {
		return nil, "", "", model.BadRequest("请求缺少 model 字段")
	}

	canon := &upstream.CanonicalRequest{
		Model:     slug,
		Stream:    boolField(raw, "stream") || ep.stream,
		MaxTokens: intField(raw, "max_tokens", "max_completion_tokens", "max_output_tokens"),
		Endpoint:  ep.target,
		Raw:       raw,
	}
	if v := floatPtr(raw, "temperature"); v != nil {
		canon.Temperature = v
	}
	if v := floatPtr(raw, "top_p"); v != nil {
		canon.TopP = v
	}
	if v := intPtr(raw, "seed"); v != nil {
		canon.Seed = v
	}
	canon.User = stringField(raw, "user")
	canon.Stop = stringSlice(raw["stop"])
	if tools, ok := raw["tools"]; ok {
		canon.Tools = decodeTools(tools)
	}
	canon.ToolChoice = raw["tool_choice"]
	if rf, ok := raw["response_format"]; ok {
		canon.ResponseFormat = decodeResponseFormat(rf)
	}
	if canon.Stream {
		canon.StreamOptions = &upstream.StreamOptions{IncludeUsage: true}
	}

	switch ep.family {
	case familyAnthropic:
		if sys := stringField(raw, "system"); sys != "" {
			canon.Messages = append(canon.Messages, upstream.Message{Role: "system", Content: sys})
		}
		msgs, err := decodeMessages(raw["messages"])
		if err != nil {
			return nil, "", "", err
		}
		canon.Messages = append(canon.Messages, msgs...)
	case familyGemini:
		msgs, err := decodeGeminiContents(raw["contents"])
		if err != nil {
			return nil, "", "", err
		}
		if sys := geminiSystemText(raw); sys != "" {
			canon.Messages = append(canon.Messages, upstream.Message{Role: "system", Content: sys})
		}
		canon.Messages = append(canon.Messages, msgs...)
	default:
		msgs, err := decodeMessages(raw["messages"])
		if err != nil {
			return nil, "", "", err
		}
		canon.Messages = msgs
	}

	// 旧版 /v1/completions：prompt 转成单条 user 消息，统一走 chat 语义。
	if ep.kind == kindCompletions && len(canon.Messages) == 0 {
		if p := promptTextOf(raw); p != "" {
			canon.Messages = []upstream.Message{{Role: "user", Content: p}}
		}
	}

	return canon, slug, collectPromptText(canon.Messages, raw, ep), nil
}

// decodeMessages 把 JSON 消息数组解析为内部消息（content 保持原形态）。
func decodeMessages(v any) ([]upstream.Message, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, model.BadRequest("messages 格式非法")
	}
	var msgs []upstream.Message
	if err := json.Unmarshal(b, &msgs); err != nil {
		return nil, model.BadRequest("messages 格式非法: " + err.Error())
	}
	return msgs, nil
}

// decodeGeminiContents 把 Gemini contents 转为内部消息（仅文本，多模态直通由适配器处理）。
func decodeGeminiContents(v any) ([]upstream.Message, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, nil
	}
	out := make([]upstream.Message, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role := stringField(m, "role")
		if role == "model" {
			role = "assistant"
		}
		if role == "" {
			role = "user"
		}
		var sb strings.Builder
		if parts, ok := m["parts"].([]any); ok {
			for _, p := range parts {
				pm, ok := p.(map[string]any)
				if !ok {
					continue
				}
				if t := stringField(pm, "text"); t != "" {
					sb.WriteString(t)
				}
			}
		}
		out = append(out, upstream.Message{Role: role, Content: sb.String()})
	}
	return out, nil
}

// decodeTools 解析工具定义。
func decodeTools(v any) []upstream.Tool {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var tools []upstream.Tool
	if err := json.Unmarshal(b, &tools); err != nil {
		return nil
	}
	return tools
}

// decodeResponseFormat 解析输出格式。
func decodeResponseFormat(v any) *upstream.ResponseFormat {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	rf := &upstream.ResponseFormat{Type: stringField(m, "type")}
	if js, ok := m["json_schema"]; ok {
		if b, err := json.Marshal(js); err == nil {
			rf.JSONSchema = b
		}
	}
	if rf.Type == "" {
		return nil
	}
	return rf
}

// geminiSystemText 取 Gemini 的 systemInstruction（文本部分）。
func geminiSystemText(raw map[string]any) string {
	si, ok := raw["systemInstruction"].(map[string]any)
	if !ok {
		si, ok = raw["system_instruction"].(map[string]any)
		if !ok {
			return ""
		}
	}
	var sb strings.Builder
	if parts, ok := si["parts"].([]any); ok {
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok {
				sb.WriteString(stringField(pm, "text"))
			}
		}
	}
	return sb.String()
}

// promptTextOf 取 prompt 字段（string 或 []string）。
func promptTextOf(raw map[string]any) string {
	switch v := raw["prompt"].(type) {
	case string:
		return v
	case []any:
		var sb strings.Builder
		for _, item := range v {
			if s, ok := item.(string); ok {
				sb.WriteString(s)
			}
		}
		return sb.String()
	}
	return ""
}

// collectPromptText 汇总用于估算输入 token 的文本。
func collectPromptText(msgs []upstream.Message, raw map[string]any, ep *endpoint) string {
	var sb strings.Builder
	for i := range msgs {
		sb.WriteString(partText(msgs[i].Content))
		sb.WriteByte('\n')
		for _, tc := range msgs[i].ToolCalls {
			sb.WriteString(tc.Function.Name)
			sb.WriteString(tc.Function.Arguments)
		}
	}
	// 非 chat 端点的输入字段。
	for _, k := range []string{"prompt", "input", "text"} {
		if v, ok := raw[k]; ok {
			sb.WriteString(anyText(v))
			sb.WriteByte('\n')
		}
	}
	if ep.family == familyGemini {
		sb.WriteString(geminiSystemText(raw))
	}
	return sb.String()
}

// partText 把 message.content 归一为文本。
func partText(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any: // 从 JSON 解出来的多模态片段
		var sb strings.Builder
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if t := stringField(m, "text"); t != "" {
				sb.WriteString(t)
			}
		}
		return sb.String()
	case []upstream.ContentPart:
		var sb strings.Builder
		for _, p := range v {
			if p.Type == "text" {
				sb.WriteString(p.Text)
			}
		}
		return sb.String()
	}
	return anyText(content)
}

// anyText 把任意 JSON 值粗略转成文本（估算用，不追求语义）。
func anyText(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case json.Number:
		return val.String()
	case []any:
		var sb strings.Builder
		for _, item := range val {
			sb.WriteString(anyText(item))
			sb.WriteByte(' ')
		}
		return sb.String()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// responseText 非流式响应文本（估算 completion token 用）。
func responseText(r *upstream.CanonicalResponse) string {
	if r == nil {
		return ""
	}
	var sb strings.Builder
	for i := range r.Choices {
		sb.WriteString(partText(r.Choices[i].Message.Content))
	}
	if sb.Len() == 0 && len(r.RawBody) > 0 {
		sb.WriteString(anyText(json.RawMessage(r.RawBody)))
	}
	return sb.String()
}

// estimateTokens 本地 token 估算（plan 7.1：无 usage 时的兜底，打 usage_estimated 标记）。
// 规则：中文/日文/韩文按 1.5 token/字；其余字符按 4 字符/token（向上取整，至少 1）。
func estimateTokens(text string) int {
	if text == "" {
		return 0
	}
	cjk, other := 0, 0
	for _, r := range text {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF, // CJK 统一表意
			r >= 0x3400 && r <= 0x4DBF, // 扩展 A
			r >= 0x3040 && r <= 0x30FF, // 日文假名
			r >= 0xAC00 && r <= 0xD7AF, // 韩文
			r >= 0xF900 && r <= 0xFAFF: // 兼容表意
			cjk++
		default:
			other++
		}
	}
	n := int(math.Ceil(float64(cjk)*1.5 + float64(other)/4.0))
	if n < 1 {
		n = 1
	}
	return n
}

// ---------------------------------------------------------------------------
// JSON 字段小工具
// ---------------------------------------------------------------------------

func stringField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func boolField(m map[string]any, key string) bool {
	if v, ok := m[key].(bool); ok {
		return v
	}
	return false
}

func intField(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case json.Number:
				if i, err := n.Int64(); err == nil {
					return int(i)
				}
			case float64:
				return int(n)
			}
		}
	}
	return 0
}

func intPtr(m map[string]any, key string) *int {
	v, ok := m[key]
	if !ok {
		return nil
	}
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			out := int(i)
			return &out
		}
	case float64:
		out := int(n)
		return &out
	}
	return nil
}

func floatPtr(m map[string]any, key string) *float64 {
	v, ok := m[key]
	if !ok {
		return nil
	}
	switch n := v.(type) {
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return &f
		}
	case float64:
		return &n
	}
	return nil
}

func stringSlice(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ---------------------------------------------------------------------------
// HTTP 工具（与 httpapi 包内私有实现保持一致的对外行为）
// ---------------------------------------------------------------------------

// ErrorBody / ErrorDetail 与 httpapi 的 OpenAI 风格错误体逐字段一致。
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail 错误详情。
type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
	Param   string `json:"param,omitempty"`
}

// writeError 统一错误输出（等价 httpapi.writeError：含 X-GateHub-Error-Code 与 Retry-After）。
func writeError(w http.ResponseWriter, err error) {
	ge := model.AsError(err)
	if ge == nil {
		ge = model.NewError(http.StatusInternalServerError, model.ErrInternal, "internal error")
	}
	if ge.HTTPStatus == 0 {
		ge.HTTPStatus = http.StatusInternalServerError
	}
	w.Header().Set("X-GateHub-Error-Code", string(ge.Code))
	if ge.Retryable {
		w.Header().Set("Retry-After", "1")
	}
	if w.Header().Get(headerRoute) == "" {
		w.Header().Set(headerRoute, routeName)
	}
	writeJSON(w, ge.HTTPStatus, ErrorBody{Error: ErrorDetail{
		Message: ge.Message,
		Type:    ge.Type,
		Code:    string(ge.Code),
		Param:   ge.Param,
	}})
}

// writeJSON 写出 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("写响应失败", "err", err.Error())
	}
}

// bearerToken 提取 API Key（与 httpapi.bearerToken 等价：Authorization → x-api-key → ?key=）。
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") || strings.HasPrefix(h, "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := r.Header.Get("x-api-key"); v != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(r.URL.Query().Get("key"))
}
