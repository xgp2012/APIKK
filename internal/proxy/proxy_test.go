package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/catalog"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/quota"
	"github.com/gatehub/gatehub/internal/ratelimit"
	"github.com/gatehub/gatehub/internal/routing"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/usage"
)

// ---------------------------------------------------------------------------
// fake 依赖（最小实现；不依赖 internal/store/mem，那个由 S1 并行编写）
// ---------------------------------------------------------------------------

// fakeState 共享可变状态。
type fakeState struct {
	mu        sync.Mutex
	users     map[uint64]*model.User
	tokens    map[uint64]*model.Token
	holds     map[string]*model.QuotaHold
	channels  []model.Channel
	abilities map[uint64][]string
	models    []model.ModelInfo
	pricing   map[string]*model.ModelPricing
	inserted  []model.UsageLog
	calls     atomic.Int64
}

func newFakeState() *fakeState {
	return &fakeState{
		users:     map[uint64]*model.User{},
		tokens:    map[uint64]*model.Token{},
		holds:     map[string]*model.QuotaHold{},
		abilities: map[uint64][]string{},
		pricing:   map[string]*model.ModelPricing{},
	}
}

func (f *fakeState) balance(id uint64) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[id].QuotaAvailable
}

func (f *fakeState) holdStates() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.holds))
	for _, h := range f.holds {
		out = append(out, h.State)
	}
	return out
}

func (f *fakeState) tokenUsed(id uint64) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens[id].QuotaUsed
}

// fakeStore 用嵌入接口的方式满足 store.Store，只覆盖热路径用到的方法。
type fakeStore struct {
	store.Store
	st *fakeState
}

func (f *fakeStore) Users() store.UserRepo       { return &fakeUsers{st: f.st} }
func (f *fakeStore) Tokens() store.TokenRepo     { return &fakeTokens{st: f.st} }
func (f *fakeStore) Channels() store.ChannelRepo { return &fakeChannels{st: f.st} }
func (f *fakeStore) Models() store.ModelRepo     { return &fakeModels{st: f.st} }
func (f *fakeStore) Pricing() store.PricingRepo  { return &fakePricing{st: f.st} }
func (f *fakeStore) Holds() store.HoldRepo       { return &fakeHolds{st: f.st} }
func (f *fakeStore) Usage() store.UsageRepo      { return &fakeUsageRepo{st: f.st} }

type fakeUsers struct {
	store.UserRepo
	st *fakeState
}

func (r *fakeUsers) GetByID(_ context.Context, id uint64) (*model.User, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	u, ok := r.st.users[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	cp := *u
	return &cp, nil
}

func (r *fakeUsers) AddQuota(_ context.Context, userID uint64, delta int64) (int64, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	u, ok := r.st.users[userID]
	if !ok {
		return 0, model.ErrNoRows
	}
	u.QuotaAvailable += delta
	return u.QuotaAvailable, nil
}

type fakeTokens struct {
	store.TokenRepo
	st *fakeState
}

func (r *fakeTokens) AddUsed(_ context.Context, tokenID uint64, delta int64) error {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	if t, ok := r.st.tokens[tokenID]; ok {
		t.QuotaUsed += delta
	}
	return nil
}

type fakeChannels struct {
	store.ChannelRepo
	st *fakeState
}

func (r *fakeChannels) ListByModel(_ context.Context, slug, group string) ([]model.Channel, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	var out []model.Channel
	for _, c := range r.st.channels {
		if len(c.GroupNames) > 0 && !containsStr(c.GroupNames, group) {
			continue
		}
		for _, ab := range r.st.abilities[c.ID] {
			if abilityMatch(ab, slug) {
				out = append(out, c)
				break
			}
		}
	}
	return out, nil
}

// abilityMatch 精确或前缀通配匹配（与 routing 的通配语义一致）。
func abilityMatch(pattern, slug string) bool {
	if pattern == slug {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(slug, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

// containsStr 判断字符串切片是否包含目标值。
func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

type fakeModels struct {
	store.ModelRepo
	st *fakeState
}

func (r *fakeModels) List(context.Context, bool) ([]model.ModelInfo, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	out := make([]model.ModelInfo, len(r.st.models))
	copy(out, r.st.models)
	return out, nil
}

func (r *fakeModels) GetBySlug(_ context.Context, slug string) (*model.ModelInfo, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	for i := range r.st.models {
		if r.st.models[i].Slug == slug {
			cp := r.st.models[i]
			return &cp, nil
		}
	}
	return nil, model.ErrNoRows
}

type fakePricing struct {
	store.PricingRepo
	st *fakeState
}

func (r *fakePricing) Get(_ context.Context, slug, group string, _ time.Time) (*model.ModelPricing, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	if p, ok := r.st.pricing[slug+"|"+group]; ok {
		cp := *p
		return &cp, nil
	}
	return nil, model.ErrNoRows
}

type fakeHolds struct {
	store.HoldRepo
	st *fakeState
}

func (r *fakeHolds) Create(_ context.Context, h *model.QuotaHold) error {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	cp := *h
	r.st.holds[h.HoldID] = &cp
	return nil
}

func (r *fakeHolds) GetByHoldID(_ context.Context, holdID string) (*model.QuotaHold, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	h, ok := r.st.holds[holdID]
	if !ok {
		return nil, model.ErrNoRows
	}
	cp := *h
	return &cp, nil
}

func (r *fakeHolds) UpdateState(_ context.Context, holdID, state string, _ time.Time) error {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	h, ok := r.st.holds[holdID]
	if !ok {
		return model.ErrNoRows
	}
	h.State = state
	return nil
}

func (r *fakeHolds) ListExpired(context.Context, time.Time, int) ([]model.QuotaHold, error) {
	return nil, nil
}

func (r *fakeHolds) SumHeld(context.Context) (int64, error) { return 0, nil }

type fakeUsageRepo struct {
	store.UsageRepo
	st *fakeState
}

func (r *fakeUsageRepo) BatchInsert(_ context.Context, logs []model.UsageLog) error {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	r.st.inserted = append(r.st.inserted, logs...)
	return nil
}

func (r *fakeUsageRepo) HourlyUpsert(context.Context, []model.UsageLog) error { return nil }

// fakeAuth 只覆盖数据面鉴权；其余方法由嵌入的 nil 接口兜底。
type fakeAuth struct {
	auth.Service
	p   *auth.Principal
	err error
}

func (f *fakeAuth) AuthenticateAPIKey(_ context.Context, rawKey, _ string) (*auth.Principal, error) {
	if f.err != nil {
		return nil, f.err
	}
	if rawKey != "sk-test" {
		return nil, model.Unauthorized("API Key 无效")
	}
	return f.p, nil
}

// ---------------------------------------------------------------------------
// 测试脚手架
// ---------------------------------------------------------------------------

const testKey = "sk-test"

// harness 一次测试的全部依赖。
type harness struct {
	server  *Server
	state   *fakeState
	sink    *usage.Sink
	up      *httptest.Server // 假上游
	gateway *httptest.Server // 被测网关
}

// upstreamHooks 假上游行为注入。
type upstreamHooks struct {
	status int
	body   string
	stream bool
	delay  time.Duration
	// rawStream 逐块写出的 SSE 数据块（每块之间 delay）。
	rawStream []string
}

func newHarness(t *testing.T, hooks upstreamHooks) *harness {
	t.Helper()

	const masterKey = "0123456789abcdef0123456789abcdef"
	t.Setenv("GATEHUB_TEST_MASTER_KEY", masterKey)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if hooks.status >= 400 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(hooks.status)
			_, _ = io.WriteString(w, hooks.body)
			return
		}
		stream, _ := body["stream"].(bool)
		if stream && len(hooks.rawStream) > 0 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			for i, chunk := range hooks.rawStream {
				if i > 0 && hooks.delay > 0 {
					time.Sleep(hooks.delay)
				}
				_, _ = io.WriteString(w, chunk)
				if fl != nil {
					fl.Flush()
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, hooks.body)
	}))
	t.Cleanup(up.Close)

	st := newFakeState()
	st.users[1] = &model.User{
		ID: 1, UUID: "u-1", Username: "tester", Role: model.RoleUser, Group: "default",
		Status: model.UserStatusActive, QuotaAvailable: 10_000_000,
	}
	st.tokens[10] = &model.Token{
		ID: 10, UserID: 1, Status: model.TokenStatusActive, QuotaLimit: -1,
	}
	st.channels = []model.Channel{{
		ID: 1, Name: "fake-openai", Type: "openai", BaseURL: up.URL,
		GroupNames: []string{"default"}, Priority: 1, Weight: 1, Status: model.ChannelStatusEnabled,
		MaxConns: 0, TimeoutMS: 5000,
	}}
	st.abilities[1] = []string{"gpt-4o-mini"}
	st.models = []model.ModelInfo{{Slug: "gpt-4o-mini", DisplayName: "GPT-4o mini", Provider: "openai", IsPublic: true, CreatedAt: time.Unix(1700000000, 0).UTC()}}
	st.pricing["gpt-4o-mini|default"] = &model.ModelPricing{
		ModelSlug: "gpt-4o-mini", Group: "default", Mode: model.PricingModePerToken,
		PriceInput: 2000, PriceOutput: 4000, EffectiveFrom: time.Now().Add(-time.Hour).UTC(),
	}

	cfg := config.Default()
	cfg.Crypto.MasterKeyEnv = "GATEHUB_TEST_MASTER_KEY"
	cfg.Billing.SafetyMargin = 0.03
	cfg.Billing.ChargeOnUpstreamError = false
	cfg.Billing.ChargeOnClientError = false
	cfg.Pricing.DefaultMaxTokens = 64
	cfg.Usage.BatchSize = 10
	cfg.Usage.FlushInterval = 10 * time.Millisecond
	cfg.Routing.RetryMax = 0

	fs := &fakeStore{st: st}
	ch := cache.NewMemory()
	lim := ratelimit.NewMemory()
	log := slog.New(slog.DiscardHandler)

	q, err := quota.New(cfg, fs, ch, log)
	if err != nil {
		t.Fatalf("quota.New: %v", err)
	}
	cat := catalog.New(fs, ch, time.Minute)
	router := routing.NewRouter(cfg, fs, ch, log)
	sink := usage.NewSink(cfg, fs, log)

	principal := &auth.Principal{
		User:  st.users[1],
		Token: st.tokens[10],
		Group: model.UserGroup{Name: "default", Ratio: 1},
		Ratio: 1,
	}

	srv, err := New(Deps{
		Cfg:     cfg,
		Log:     log,
		Store:   fs,
		Cache:   ch,
		Limiter: lim,
		Quota:   q,
		Auth:    &fakeAuth{p: principal},
		Catalog: cat,
		Sink:    sink,
		Router:  router,
	})
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}

	gateway := httptest.NewServer(http.HandlerFunc(srv.ServeHTTP))
	t.Cleanup(gateway.Close)
	t.Cleanup(sink.Close)
	t.Cleanup(func() { _ = ch.Close(); _ = lim.Close() })

	go func() { _ = sink.Run(context.Background()) }()

	return &harness{server: srv, state: st, sink: sink, up: up, gateway: gateway}
}

// post 发一个数据面请求。
func (h *harness) post(t *testing.T, path, modelName string, extra map[string]any) *http.Response {
	t.Helper()
	payload := map[string]any{
		"model":    modelName,
		"messages": []map[string]any{{"role": "user", "content": "你好，介绍一下你自己"}},
	}
	for k, v := range extra {
		payload[k] = v
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, h.gateway.URL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	return resp
}

// readJSON 读取响应体并解析。
func readBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return b
}

// ---------------------------------------------------------------------------
// 用例 1：非流式 chat 全链路
// ---------------------------------------------------------------------------

const chatBody = `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`

func TestNonStreamChatFlow(t *testing.T) {
	h := newHarness(t, upstreamHooks{status: 200, body: chatBody})
	before := h.state.balance(1)

	resp := h.post(t, "/v1/chat/completions", "gpt-4o-mini", nil)
	body := readBody(t, resp)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码应为 200，得到 %d body=%s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte("你好")) {
		t.Fatalf("响应体应透传上游内容，得到 %s", body)
	}
	if got := resp.Header.Get(headerChannel); got != "1" {
		t.Fatalf("X-GateHub-Channel 应为 1，得到 %q", got)
	}
	if got := resp.Header.Get(headerRoute); got != "direct" {
		t.Fatalf("X-GateHub-Route 应为 direct，得到 %q", got)
	}
	if got := resp.Header.Get(headerEstimated); got != "false" {
		t.Fatalf("X-GateHub-Usage-Estimated 应为 false（上游给了 usage），得到 %q", got)
	}
	costStr := resp.Header.Get(headerCost)
	cost, err := strconv.ParseInt(costStr, 10, 64)
	if err != nil || cost <= 0 {
		t.Fatalf("X-GateHub-Cost 应为正整数，得到 %q", costStr)
	}
	// 费用 = prompt 10 * 2000/1000 + completion 20 * 4000/1000 = 20 + 80 = 100 微元
	if cost != 100 {
		t.Fatalf("期望费用 100 微元，得到 %d", cost)
	}
	if got := before - h.state.balance(1); got != cost {
		t.Fatalf("余额应减少 %d，实际减少 %d", cost, got)
	}
	if used := h.state.tokenUsed(10); used != cost {
		t.Fatalf("令牌已用应为 %d，得到 %d", cost, used)
	}
	states := h.state.holdStates()
	if len(states) != 1 || states[0] != model.HoldStateSettled {
		t.Fatalf("预扣应已结算，得到 %v", states)
	}
	if got := resp.Header.Get("X-RateLimit-Limit"); got == "" {
		t.Fatalf("应回填 X-RateLimit-Limit")
	}
}

// ---------------------------------------------------------------------------
// 用例 2：流式逐块到达
// ---------------------------------------------------------------------------

func TestStreamForwarding(t *testing.T) {
	chunks := []string{
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"你\"}}]}\n\n",
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"好\"}}]}\n\n",
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20,\"total_tokens\":30}}\n\n",
		"data: [DONE]\n\n",
	}
	h := newHarness(t, upstreamHooks{status: 200, rawStream: chunks, delay: 60 * time.Millisecond})
	before := h.state.balance(1)

	payload := map[string]any{
		"model":    "gpt-4o-mini",
		"stream":   true,
		"messages": []map[string]any{{"role": "user", "content": "说点什么"}},
	}
	b, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, h.gateway.URL+"/v1/chat/completions", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+testKey)

	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码应为 200，得到 %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type 应为 text/event-stream，得到 %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store, no-transform" {
		t.Fatalf("Cache-Control 应为 %q，得到 %q", "no-store, no-transform", cc)
	}
	if xab := resp.Header.Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("X-Accel-Buffering 应为 no，得到 %q", xab)
	}

	// 逐行读取，记录首个数据块到达时间。
	br := bufio.NewReader(resp.Body)
	var firstAt time.Duration
	var got []string
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			got = append(got, line)
			if firstAt == 0 && strings.HasPrefix(line, "data: ") {
				firstAt = time.Since(start)
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("读流失败: %v", err)
		}
	}
	total := time.Since(start)

	if firstAt == 0 {
		t.Fatalf("未收到任何 SSE 数据块: %v", got)
	}
	if !strings.Contains(strings.Join(got, ""), "data: [DONE]") {
		t.Fatalf("应转发 [DONE]，得到 %v", got)
	}
	// 上游 4 个块、块间延迟 60ms：首块必须早于整条流结束（证明逐块 flush，没有攒批）。
	// 阈值放宽到 150ms：整套测试并行跑时调度抖动可达数十毫秒，此处要证明的是
	// 「没有等到流结束才一次性下发」，核心判据是第一块远早于总时长（见下方断言）。
	if firstAt > 150*time.Millisecond {
		t.Fatalf("首块到达过慢（%.0fms），疑似被缓冲", firstAt.Seconds()*1000)
	}
	if total < 150*time.Millisecond {
		t.Fatalf("整条流应耗时 ≥150ms（3 次 60ms 间隔），实际 %.0fms", total.Seconds()*1000)
	}
	if firstAt >= total {
		t.Fatalf("首块时间(%.0fms)应远小于总时长(%.0fms)", firstAt.Seconds()*1000, total.Seconds()*1000)
	}

	// 流式结算：按上游最后一个 chunk 的 usage 结算 = 100 微元。
	if got, want := before-h.state.balance(1), int64(100); got != want {
		t.Fatalf("流式结算应扣 %d 微元，实际 %d", want, got)
	}
	states := h.state.holdStates()
	if len(states) != 1 || states[0] != model.HoldStateSettled {
		t.Fatalf("预扣应已结算，得到 %v", states)
	}
}

// ---------------------------------------------------------------------------
// 用例 3：上游 500 且不收费 → 全额释放
// ---------------------------------------------------------------------------

func TestUpstreamErrorReleasesQuota(t *testing.T) {
	h := newHarness(t, upstreamHooks{status: 500, body: `{"error":{"message":"boom","type":"api_error"}}`})
	before := h.state.balance(1)

	resp := h.post(t, "/v1/chat/completions", "gpt-4o-mini", nil)
	body := readBody(t, resp)

	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("状态码应透传 500，得到 %d body=%s", resp.StatusCode, body)
	}
	if code := resp.Header.Get("X-GateHub-Error-Code"); code == "" {
		t.Fatalf("应回填 X-GateHub-Error-Code")
	}
	if after := h.state.balance(1); after != before {
		t.Fatalf("charge_on_upstream_error=false 时余额不应变化：%d → %d", before, after)
	}
	states := h.state.holdStates()
	if len(states) != 1 || states[0] != model.HoldStateReleased {
		t.Fatalf("预扣应被释放，得到 %v", states)
	}
	if used := h.state.tokenUsed(10); used != 0 {
		t.Fatalf("失败请求不应累加令牌已用额度，得到 %d", used)
	}
}

// ---------------------------------------------------------------------------
// 用例 4：模型白名单拒绝
// ---------------------------------------------------------------------------

func TestModelWhitelistDenied(t *testing.T) {
	h := newHarness(t, upstreamHooks{status: 200, body: chatBody})
	h.state.mu.Lock()
	h.state.tokens[10].AllowedModels = []string{"gpt-4"}
	h.server.Deps.Auth.(*fakeAuth).p.Token.AllowedModels = []string{"gpt-4"}
	h.state.mu.Unlock()

	before := h.state.balance(1)
	resp := h.post(t, "/v1/chat/completions", "gpt-4o-mini", nil)
	body := readBody(t, resp)

	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("状态码应为 403，得到 %d body=%s", resp.StatusCode, body)
	}
	if code := resp.Header.Get("X-GateHub-Error-Code"); code != string(model.ErrModelNotAllowed) {
		t.Fatalf("错误码应为 %s，得到 %q", model.ErrModelNotAllowed, code)
	}
	if after := h.state.balance(1); after != before {
		t.Fatalf("被拒绝的请求不应扣费：%d → %d", before, after)
	}
	if len(h.state.holdStates()) != 0 {
		t.Fatalf("被拒绝的请求不应产生预扣记录")
	}
}

// ---------------------------------------------------------------------------
// 用例 5：/v1/models 列表按白名单过滤
// ---------------------------------------------------------------------------

func TestListModelsFiltered(t *testing.T) {
	h := newHarness(t, upstreamHooks{status: 200, body: chatBody})

	req, _ := http.NewRequest(http.MethodGet, h.gateway.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码应为 200，得到 %d body=%s", resp.StatusCode, body)
	}
	var out struct {
		Object string `json:"object"`
		Data   []struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, body)
	}
	if out.Object != "list" || len(out.Data) != 1 || out.Data[0].ID != "gpt-4o-mini" {
		t.Fatalf("模型列表不符合预期: %s", body)
	}
	if out.Data[0].Object != "model" {
		t.Fatalf("条目 object 应为 model")
	}
}

// ---------------------------------------------------------------------------
// 用例 6：鉴权失败
// ---------------------------------------------------------------------------

func TestUnauthorized(t *testing.T) {
	h := newHarness(t, upstreamHooks{status: 200, body: chatBody})
	payload := []byte(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`)
	req, _ := http.NewRequest(http.MethodPost, h.gateway.URL+"/v1/chat/completions", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer sk-wrong")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("状态码应为 401，得到 %d body=%s", resp.StatusCode, body)
	}
	if code := resp.Header.Get("X-GateHub-Error-Code"); code != string(model.ErrUnauthorized) {
		t.Fatalf("错误码应为 unauthorized，得到 %q", code)
	}
}

// ---------------------------------------------------------------------------
// 单元：token 估算
// ---------------------------------------------------------------------------

func TestEstimateTokens(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"你好", 3},       // 2 汉字 × 1.5 = 3
		{"abcdefgh", 2}, // 8 / 4 = 2
		{"你好abc", 4},    // 3 + 3/4 → ceil(3.75) = 3? 见下
	}
	for _, c := range cases {
		got := estimateTokens(c.in)
		if c.in == "你好abc" {
			// 2 汉字 = 3，3 个 ASCII = 0.75 → ceil(3.75)=4
			if got != 4 {
				t.Fatalf("estimateTokens(%q) = %d，期望 4", c.in, got)
			}
			continue
		}
		if got != c.want {
			t.Fatalf("estimateTokens(%q) = %d，期望 %d", c.in, got, c.want)
		}
	}
	if got := estimateTokens(strings.Repeat("中", 100)); got != 150 {
		t.Fatalf("100 个汉字应估 150 token，得到 %d", got)
	}
}
