package routing

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// 最小 fake：用嵌入接口满足 store.Store / 各仓储接口，只覆盖路由关心的方法。

type fakeStore struct {
	store.Store
	channels  []model.Channel
	abilities map[uint64][]string
	models    []model.ModelInfo
}

func (f *fakeStore) Channels() store.ChannelRepo { return &fakeChannels{f: f} }
func (f *fakeStore) Models() store.ModelRepo     { return &fakeModels{f: f} }

type fakeChannels struct {
	store.ChannelRepo
	f *fakeStore
}

func (r *fakeChannels) ListByModel(_ context.Context, slug, group string) ([]model.Channel, error) {
	var out []model.Channel
	for _, c := range r.f.channels {
		if len(c.GroupNames) > 0 && !contains(c.GroupNames, group) {
			continue
		}
		for _, ab := range r.f.abilities[c.ID] {
			if abilityMatch(ab, slug) {
				out = append(out, c)
				break
			}
		}
	}
	return out, nil
}

func abilityMatch(pattern, slug string) bool {
	if pattern == slug {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(slug, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

type fakeModels struct {
	store.ModelRepo
	f *fakeStore
}

func (r *fakeModels) List(context.Context, bool) ([]model.ModelInfo, error) {
	out := make([]model.ModelInfo, len(r.f.models))
	copy(out, r.f.models)
	return out, nil
}

func (r *fakeModels) GetBySlug(_ context.Context, slug string) (*model.ModelInfo, error) {
	for i := range r.f.models {
		if r.f.models[i].Slug == slug {
			cp := r.f.models[i]
			return &cp, nil
		}
	}
	return nil, model.ErrNoRows
}

func newTestRouter(channels []model.Channel, abilities map[uint64][]string) (*Router, *fakeStore) {
	cfg := config.Default()
	cfg.Routing.CircuitErrorRate = 0.5
	cfg.Routing.CircuitMinSamples = 5
	cfg.Routing.CircuitOpenSec = 60 * time.Second
	cfg.Routing.CircuitMaxOpen = 600 * time.Second
	fs := &fakeStore{channels: channels, abilities: abilities, models: []model.ModelInfo{{Slug: "gpt-4o-mini"}}}
	return NewRouter(cfg, fs, cache.NewMemory(), slog.New(slog.DiscardHandler)), fs
}

func chan_(id uint64, priority, weight int) model.Channel {
	return model.Channel{
		ID: id, Name: "c", Type: "openai", BaseURL: "http://127.0.0.1:1",
		GroupNames: []string{"default"}, Priority: priority, Weight: weight,
		Status: model.ChannelStatusEnabled, TimeoutMS: 1000,
	}
}

// TestPickPriority 验证 priority DESC：低优先级只在高优先级全部不可用时才被选中。
func TestPickPriority(t *testing.T) {
	r, _ := newTestRouter(
		[]model.Channel{chan_(1, 1, 1), chan_(2, 5, 1)},
		map[uint64][]string{1: {"m"}, 2: {"m"}},
	)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		ch, err := r.Pick(ctx, "m", "default", nil)
		if err != nil {
			t.Fatalf("Pick: %v", err)
		}
		if ch.ID != 2 {
			t.Fatalf("应始终选高优先级渠道 2，得到 %d", ch.ID)
		}
		r.Release(ch.ID)
	}
	// 排除高优先级后回落。
	ch, err := r.Pick(ctx, "m", "default", []uint64{2})
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if ch.ID != 1 {
		t.Fatalf("排除渠道 2 后应选渠道 1，得到 %d", ch.ID)
	}
	r.Release(ch.ID)
}

// TestPickWeightedRoundRobin 验证同级按权重平滑轮询（1:3）。
func TestPickWeightedRoundRobin(t *testing.T) {
	r, _ := newTestRouter(
		[]model.Channel{chan_(1, 1, 1), chan_(2, 1, 3)},
		map[uint64][]string{1: {"m"}, 2: {"m"}},
	)
	counts := map[uint64]int{}
	ctx := context.Background()
	for i := 0; i < 400; i++ {
		ch, err := r.Pick(ctx, "m", "default", nil)
		if err != nil {
			t.Fatalf("Pick: %v", err)
		}
		counts[ch.ID]++
		r.Release(ch.ID)
	}
	// 精确 SWRR：权重 1:3 → 100 : 300
	if counts[1] != 100 || counts[2] != 300 {
		t.Fatalf("加权轮询比例不符，得到 %v", counts)
	}
}

// TestPickNoChannel 验证无可选渠道返回 503 no_available_channel。
func TestPickNoChannel(t *testing.T) {
	r, _ := newTestRouter([]model.Channel{chan_(1, 1, 1)}, map[uint64][]string{1: {"m"}})
	_, err := r.Pick(context.Background(), "unknown-model", "default", nil)
	if err == nil {
		t.Fatalf("应返回错误")
	}
	ge := model.AsError(err)
	if ge.HTTPStatus != 503 || ge.Code != model.ErrNoAvailableChannel {
		t.Fatalf("期望 503 no_available_channel，得到 %d %s", ge.HTTPStatus, ge.Code)
	}
}

// TestPickDisabledChannelFiltered 验证 status != 1 的渠道被过滤。
func TestPickDisabledChannelFiltered(t *testing.T) {
	c := chan_(1, 1, 1)
	c.Status = model.ChannelStatusDisabled
	r, _ := newTestRouter([]model.Channel{c}, map[uint64][]string{1: {"m"}})
	if _, err := r.Pick(context.Background(), "m", "default", nil); err == nil {
		t.Fatalf("禁用渠道不应被选中")
	}
}

// TestConcurrencyLimit 验证 max_conns 满后换渠道（或返回 503）。
func TestConcurrencyLimit(t *testing.T) {
	c := chan_(1, 1, 1)
	c.MaxConns = 1
	r, _ := newTestRouter([]model.Channel{c}, map[uint64][]string{1: {"m"}})
	ctx := context.Background()

	first, err := r.Pick(ctx, "m", "default", nil)
	if err != nil {
		t.Fatalf("首次 Pick 应成功: %v", err)
	}
	// 未 Release 前再取：并发已满。
	if _, err := r.Pick(ctx, "m", "default", nil); err == nil {
		t.Fatalf("并发已满时应拒绝")
	}
	r.Release(first.ID)
	if _, err := r.Pick(ctx, "m", "default", nil); err != nil {
		t.Fatalf("Release 后应可再次选中: %v", err)
	}
}

// TestCircuitBreakerOpens 验证连续失败触发熔断，退避到期后半开恢复。
func TestCircuitBreakerOpens(t *testing.T) {
	r, _ := newTestRouter([]model.Channel{chan_(1, 1, 1)}, map[uint64][]string{1: {"m"}})
	now := time.Now()
	r.now = func() time.Time { return now }
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		r.ReportFailure(1, model.ErrUpstreamError)
	}
	if _, err := r.Pick(ctx, "m", "default", nil); err == nil {
		t.Fatalf("熔断打开后不应再命中该渠道")
	}

	// 60s 内仍然不可用。
	now = now.Add(30 * time.Second)
	if _, err := r.Pick(ctx, "m", "default", nil); err == nil {
		t.Fatalf("熔断未到期仍不应命中")
	}

	// 退避到期 → 半开（放行探测）。
	now = now.Add(31 * time.Second)
	ch, err := r.Pick(ctx, "m", "default", nil)
	if err != nil {
		t.Fatalf("熔断到期后应放行探测: %v", err)
	}
	r.ReportSuccess(ch.ID)
	r.Release(ch.ID)

	// 恢复后连续可用。
	if _, err := r.Pick(ctx, "m", "default", nil); err != nil {
		t.Fatalf("成功后应恢复可用: %v", err)
	}
}

// TestCircuitBackoffGrows 验证指数退避：再次熔断时长翻倍。
func TestCircuitBackoffGrows(t *testing.T) {
	r, _ := newTestRouter([]model.Channel{chan_(1, 1, 1)}, map[uint64][]string{1: {"m"}})
	if d := r.backoff(0); d != 60*time.Second {
		t.Fatalf("首次熔断应为 60s，得到 %v", d)
	}
	if d := r.backoff(1); d != 120*time.Second {
		t.Fatalf("第二次熔断应为 120s，得到 %v", d)
	}
	if d := r.backoff(10); d != 600*time.Second {
		t.Fatalf("退避上限应为 600s，得到 %v", d)
	}
}

// TestWildcardAndAliasFallback 验证通配与别名兜底。
func TestWildcardAndAliasFallback(t *testing.T) {
	// 能力写成前缀通配，请求具体模型名。
	r, _ := newTestRouter([]model.Channel{chan_(1, 1, 1)}, map[uint64][]string{1: {"gpt-4o-*"}})
	ch, err := r.Pick(context.Background(), "gpt-4o-mini-2024-07-18", "default", nil)
	if err != nil {
		t.Fatalf("通配应命中: %v", err)
	}
	if ch.ID != 1 {
		t.Fatalf("应命中渠道 1，得到 %d", ch.ID)
	}
	r.Release(ch.ID)

	// 别名：请求用下划线写法，目录里是连字符写法。
	r2, _ := newTestRouter([]model.Channel{chan_(1, 1, 1)}, map[uint64][]string{1: {"gpt-4o-mini"}})
	ch2, err := r2.Pick(context.Background(), "GPT-4o_Mini", "default", nil)
	if err != nil {
		t.Fatalf("别名归一应命中: %v", err)
	}
	if ch2.ID != 1 {
		t.Fatalf("应命中渠道 1，得到 %d", ch2.ID)
	}
}

// TestFailureDoesNotCountClientErrors 验证客户端错误不熔断渠道。
func TestFailureDoesNotCountClientErrors(t *testing.T) {
	r, _ := newTestRouter([]model.Channel{chan_(1, 1, 1)}, map[uint64][]string{1: {"m"}})
	for i := 0; i < 10; i++ {
		r.ReportFailure(1, model.ErrInvalidRequest)
	}
	if _, err := r.Pick(context.Background(), "m", "default", nil); err != nil {
		t.Fatalf("400 类错误不应熔断渠道: %v", err)
	}
}
