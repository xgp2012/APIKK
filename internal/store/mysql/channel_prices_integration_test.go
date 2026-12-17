//go:build integration

package mysql

// 渠道模型显式价（channel_prices）的集成测试：需要真实 MySQL。
//
//	GATEHUB_TEST_DSN='gatehub:pass@tcp(127.0.0.1:3306)/gatehub_test?multiStatements=true' \
//	  go test -tags=integration ./internal/store/mysql -run TestIntegrationChannelPrice

import (
	"context"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/model"
)

func channelPriceTestChannelID() uint64 { return 900_000 + uint64(time.Now().UnixNano()%1_000) }

// cleanupChannelPrices 删除本用例写入的渠道价行。
func cleanupChannelPrices(t *testing.T, st *Store, channelIDs ...uint64) {
	t.Helper()
	for _, id := range channelIDs {
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM channel_prices WHERE channel_id = ?", id)
	}
}

// TestIntegrationChannelPricesCRUD 覆盖「写入 → 取最新生效价 → 覆盖同键 → 未来价不生效 → 删除」。
func TestIntegrationChannelPricesCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	repo := st.ChannelPrices()
	chID := channelPriceTestChannelID()
	cleanupChannelPrices(t, st, chID)
	t.Cleanup(func() { cleanupChannelPrices(t, st, chID) })

	now := time.Now().UTC().Truncate(time.Millisecond)
	old := now.Add(-2 * time.Hour)

	base := &cpricing.Price{
		ChannelID: chID, ModelSlug: "gpt-4o-mini", Group: "vip",
		Mode:          model.PricingModePerToken,
		PriceInput:    900,
		PriceOutput:   3600,
		PricePerCall:  5,
		EffectiveFrom: old,
	}
	if err := repo.Upsert(ctx, base); err != nil {
		t.Fatalf("写入渠道价失败: %v", err)
	}
	if base.ID == 0 {
		t.Fatalf("写入后应回填自增 ID")
	}

	got, err := repo.Get(ctx, chID, "gpt-4o-mini", "vip", now)
	if err != nil {
		t.Fatalf("读取渠道价失败: %v", err)
	}
	if got.PriceInput != 900 || got.PriceOutput != 3600 || got.PricePerCall != 5 {
		t.Fatalf("价格字段不一致: %+v", got)
	}
	if got.Group != "vip" || got.ChannelID != chID {
		t.Fatalf("键字段不一致: %+v", got)
	}
	if !got.EffectiveFrom.Equal(old) {
		t.Fatalf("effective_from = %v；want %v", got.EffectiveFrom, old)
	}

	// 同一 (channel, model, group, effective_from) 再写一次：覆盖而不是新增。
	base.PriceInput = 950
	base.PriceOutput = 3700
	if err := repo.Upsert(ctx, base); err != nil {
		t.Fatalf("覆盖渠道价失败: %v", err)
	}
	list, err := repo.ListByChannel(ctx, chID)
	if err != nil {
		t.Fatalf("按渠道列价格失败: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("同一唯一键应只有 1 行，实际 %d 行: %+v", len(list), list)
	}
	if list[0].PriceInput != 950 {
		t.Fatalf("覆盖后价格 = %d；want 950", list[0].PriceInput)
	}

	// 追加一条「未来生效」的价：当前时刻不应取到它。
	future := &cpricing.Price{
		ChannelID: chID, ModelSlug: "gpt-4o-mini", Group: "vip",
		Mode: model.PricingModePerToken, PriceInput: 1, PriceOutput: 1,
		EffectiveFrom: now.Add(2 * time.Hour),
	}
	if err := repo.Upsert(ctx, future); err != nil {
		t.Fatalf("写入未来价失败: %v", err)
	}
	got, err = repo.Get(ctx, chID, "gpt-4o-mini", "vip", now)
	if err != nil {
		t.Fatalf("读取当前生效价失败: %v", err)
	}
	if got.PriceInput != 950 {
		t.Fatalf("当前生效价 = %d；want 950（未来价不应生效）", got.PriceInput)
	}
	// 时间往前拨到未来之后，则应取到未来价。
	got, err = repo.Get(ctx, chID, "gpt-4o-mini", "vip", now.Add(3*time.Hour))
	if err != nil {
		t.Fatalf("读取未来生效价失败: %v", err)
	}
	if got.PriceInput != 1 {
		t.Fatalf("未来时刻生效价 = %d；want 1", got.PriceInput)
	}

	// 不同分组互不影响。
	if _, err := repo.Get(ctx, chID, "gpt-4o-mini", "default", now); err != model.ErrNoRows {
		t.Fatalf("另一个分组应查不到，实际 err=%v", err)
	}

	list, err = repo.ListByChannel(ctx, chID)
	if err != nil {
		t.Fatalf("按渠道列价格失败: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("历史价应保留 2 行（含未来价），实际 %d", len(list))
	}
	if !list[0].EffectiveFrom.After(list[1].EffectiveFrom) {
		t.Fatalf("列表应按 effective_from 倒序，实际 %v / %v", list[0].EffectiveFrom, list[1].EffectiveFrom)
	}

	if err := repo.Delete(ctx, list[0].ID); err != nil {
		t.Fatalf("删除渠道价失败: %v", err)
	}
	if err := repo.Delete(ctx, list[0].ID); err != model.ErrNoRows {
		t.Fatalf("重复删除应返回 ErrNoRows，实际 %v", err)
	}
}

// TestIntegrationChannelPriceMax 预扣用的「同模型同分组最高价」必须是各渠道价的逐字段最大值。
func TestIntegrationChannelPriceMax(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	repo := st.ChannelPrices()
	chA := channelPriceTestChannelID()
	chB := chA + 1000
	cleanupChannelPrices(t, st, chA, chB)
	t.Cleanup(func() { cleanupChannelPrices(t, st, chA, chB) })

	now := time.Now().UTC().Truncate(time.Millisecond)
	past := now.Add(-time.Hour)
	for _, p := range []*cpricing.Price{
		{ChannelID: chA, ModelSlug: "deepseek-chat", Group: "svip", Mode: model.PricingModePerToken,
			PriceInput: 1400, PriceOutput: 5600, PriceCacheRead: 700, PricePerCall: 0, EffectiveFrom: past},
		{ChannelID: chB, ModelSlug: "deepseek-chat", Group: "svip", Mode: model.PricingModePerToken,
			PriceInput: 1200, PriceOutput: 6000, PriceCacheRead: 900, PricePerCall: 3, EffectiveFrom: past},
	} {
		if err := repo.Upsert(ctx, p); err != nil {
			t.Fatalf("写入渠道价失败: %v", err)
		}
	}

	maxPrice, err := repo.MaxForGroupModel(ctx, "deepseek-chat", "svip", now)
	if err != nil {
		t.Fatalf("读取最高价失败: %v", err)
	}
	if maxPrice.PriceInput != 1400 || maxPrice.PriceOutput != 6000 || maxPrice.PriceCacheRead != 900 || maxPrice.PricePerCall != 3 {
		t.Fatalf("最高价 = %+v；want input=1400 output=6000 cache_read=900 per_call=3", maxPrice)
	}

	// 没有配置时返回 ErrNoRows（调用方据此回落到全局价）。
	if _, err := repo.MaxForGroupModel(ctx, "deepseek-chat", "default", now); err != model.ErrNoRows {
		t.Fatalf("未配置的分组应返回 ErrNoRows，实际 %v", err)
	}

	all, err := repo.ListAll(ctx)
	if err != nil {
		t.Fatalf("列全部渠道价失败: %v", err)
	}
	if len(all) < 2 {
		t.Fatalf("ListAll 应至少包含刚写入的 2 行，实际 %d", len(all))
	}
}
