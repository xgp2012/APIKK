package proxy

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/model"
)

// fixedChannelPrices 只命中 (channel=1, gpt-4o-mini, default) 的仓储。
type fixedChannelPrices struct {
	price *cpricing.Price
	gets  int
}

var _ cpricing.Repo = (*fixedChannelPrices)(nil)

func (f *fixedChannelPrices) Upsert(context.Context, *cpricing.Price) error { return nil }
func (f *fixedChannelPrices) Get(_ context.Context, channelID uint64, slug, group string, _ time.Time) (*cpricing.Price, error) {
	f.gets++
	if f.price == nil || channelID != f.price.ChannelID || slug != f.price.ModelSlug || group != f.price.Group {
		return nil, model.ErrNoRows
	}
	cp := *f.price
	return &cp, nil
}
func (f *fixedChannelPrices) ListByChannel(context.Context, uint64) ([]cpricing.Price, error) {
	return nil, nil
}
func (f *fixedChannelPrices) ListAll(context.Context) ([]cpricing.Price, error) { return nil, nil }
func (f *fixedChannelPrices) MaxForGroupModel(_ context.Context, slug, group string, _ time.Time) (*cpricing.Price, error) {
	if f.price == nil || slug != f.price.ModelSlug || group != f.price.Group {
		return nil, model.ErrNoRows
	}
	cp := *f.price
	return &cp, nil
}
func (f *fixedChannelPrices) Delete(context.Context, uint64) error { return nil }

// TestChannelPriceReplacesRatiosEndToEnd 数据面端到端验证「渠道价完全替代倍率」：
//   - 全局价 2000/4000、分组倍率 1（来自 harness），渠道价 3000/5000；
//   - 命中渠道价后费用必须是 10*3 + 20*5 = 130 微元，而不是 100（全局价）；
//   - 响应头 X-GateHub-Price-Source 必须为 channel；
//   - 余额扣减、令牌已用、预扣结算都必须按 130 落账。
func TestChannelPriceReplacesRatiosEndToEnd(t *testing.T) {
	h := newHarness(t, upstreamHooks{status: 200, body: chatBody})
	repo := &fixedChannelPrices{price: &cpricing.Price{
		ChannelID:   1,
		ModelSlug:   "gpt-4o-mini",
		Group:       "default",
		Mode:        model.PricingModePerToken,
		PriceInput:  3000,
		PriceOutput: 5000,
	}}
	h.server.ChannelPrices = repo
	before := h.state.balance(1)

	resp := h.post(t, "/v1/chat/completions", "gpt-4o-mini", nil)
	body := readBody(t, resp)
	if resp.StatusCode != 200 {
		t.Fatalf("状态码应为 200，得到 %d body=%s", resp.StatusCode, body)
	}

	cost, err := strconv.ParseInt(resp.Header.Get(headerCost), 10, 64)
	if err != nil {
		t.Fatalf("X-GateHub-Cost 非法: %v", err)
	}
	if cost != 130 {
		t.Fatalf("费用 = %d；want 130（渠道价 3000/5000，且不乘分组倍率）", cost)
	}
	if got := resp.Header.Get(headerPriceSource); got != string(cpricing.SourceChannel) {
		t.Fatalf("X-GateHub-Price-Source = %q；want %q", got, cpricing.SourceChannel)
	}
	if got := before - h.state.balance(1); got != 130 {
		t.Fatalf("余额应减少 130，实际减少 %d", got)
	}
	if used := h.state.tokenUsed(10); used != 130 {
		t.Fatalf("令牌已用应为 130，得到 %d", used)
	}
	if states := h.state.holdStates(); len(states) != 1 || states[0] != model.HoldStateSettled {
		t.Fatalf("预扣应已结算，得到 %v", states)
	}
}

// TestChannelPriceMissFallsBackToGlobalPrice 没有渠道价时必须回到全局价 × 倍率，
// 且响应头标记为 global —— 这条保证新能力是「附加」而不是「替换」原有计价。
func TestChannelPriceMissFallsBackToGlobalPrice(t *testing.T) {
	h := newHarness(t, upstreamHooks{status: 200, body: chatBody})
	repo := &fixedChannelPrices{price: &cpricing.Price{
		ChannelID:   999, // 与真实渠道 ID 不同 → 必然不命中
		ModelSlug:   "gpt-4o-mini",
		Group:       "default",
		PriceInput:  9000,
		PriceOutput: 9000,
	}}
	h.server.ChannelPrices = repo

	resp := h.post(t, "/v1/chat/completions", "gpt-4o-mini", nil)
	body := readBody(t, resp)
	if resp.StatusCode != 200 {
		t.Fatalf("状态码应为 200，得到 %d body=%s", resp.StatusCode, body)
	}
	cost, err := strconv.ParseInt(resp.Header.Get(headerCost), 10, 64)
	if err != nil {
		t.Fatalf("X-GateHub-Cost 非法: %v", err)
	}
	if cost != 100 {
		t.Fatalf("费用 = %d；want 100（未命中渠道价 → 全局价 2000/4000 × 倍率 1）", cost)
	}
	if got := resp.Header.Get(headerPriceSource); got != string(cpricing.SourceGlobal) {
		t.Fatalf("X-GateHub-Price-Source = %q；want %q", got, cpricing.SourceGlobal)
	}
	if repo.gets == 0 {
		t.Fatalf("应查询过渠道价（未命中也要查一次）")
	}
}
