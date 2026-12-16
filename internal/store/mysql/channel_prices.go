package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/model"
)

// channelPriceRepo 渠道模型显式价（表 channel_prices，见 migrations/0003）。
//
// 语义与定价表一致：改价只追加新的 effective_from，历史价位保留；
// 取当前价时按 effective_from <= now 取最新一条。
type channelPriceRepo struct{ db *sql.DB }

var _ cpricing.Repo = (*channelPriceRepo)(nil)

// ChannelPrices 暴露渠道定价仓储（按需能力：调用方通过类型断言获取）。
func (s *Store) ChannelPrices() cpricing.Repo { return &channelPriceRepo{db: s.db} }

const channelPriceColumns = `id, channel_id, model_slug, group_name, mode, price_input, price_output,
	price_cache_read, price_cache_write, price_reasoning, price_per_call, tier_json, effective_from`

func scanChannelPrice(sc rowScanner) (*cpricing.Price, error) {
	var (
		p        cpricing.Price
		mode     string
		tiersRaw sql.NullString
	)
	err := sc.Scan(&p.ID, &p.ChannelID, &p.ModelSlug, &p.Group, &mode, &p.PriceInput, &p.PriceOutput,
		&p.PriceCacheRead, &p.PriceCacheWrite, &p.PriceReasoning, &p.PricePerCall, &tiersRaw,
		&p.EffectiveFrom)
	if err != nil {
		return nil, translateError(err)
	}
	p.Mode = mode
	if tiersRaw.Valid && tiersRaw.String != "" {
		var tiers []model.Tier
		if jsonErr := json.Unmarshal([]byte(tiersRaw.String), &tiers); jsonErr == nil {
			p.Tiers = tiers
		}
	}
	p.EffectiveFrom = p.EffectiveFrom.UTC()
	return &p, nil
}

// Upsert 写入价位：同一 (channel, model, group, effective_from) 覆盖价格字段。
func (r *channelPriceRepo) Upsert(ctx context.Context, p *cpricing.Price) error {
	if p == nil || p.ModelSlug == "" || p.ChannelID == 0 {
		return fmt.Errorf("store/mysql: 渠道定价缺少 channel_id/model_slug")
	}
	group := p.Group
	if group == "" {
		group = "default"
	}
	mode := p.Mode
	if mode == "" {
		mode = model.PricingModePerToken
	}
	effectiveFrom := p.EffectiveFrom
	if effectiveFrom.IsZero() {
		effectiveFrom = time.Now().UTC()
	}
	var tiers any
	if len(p.Tiers) > 0 {
		raw, err := json.Marshal(p.Tiers)
		if err != nil {
			return fmt.Errorf("store/mysql: 序列化渠道阶梯价失败: %w", err)
		}
		tiers = string(raw)
	}
	res, err := r.db.ExecContext(ctx, `INSERT INTO channel_prices
		(channel_id, model_slug, group_name, mode, price_input, price_output, price_cache_read,
		 price_cache_write, price_reasoning, price_per_call, tier_json, effective_from)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		ON DUPLICATE KEY UPDATE
			mode = ?, price_input = ?, price_output = ?, price_cache_read = ?,
			price_cache_write = ?, price_reasoning = ?, price_per_call = ?, tier_json = ?`,
		p.ChannelID, p.ModelSlug, group, mode, p.PriceInput, p.PriceOutput, p.PriceCacheRead,
		p.PriceCacheWrite, p.PriceReasoning, p.PricePerCall, tiers, timeIn(effectiveFrom),
		mode, p.PriceInput, p.PriceOutput, p.PriceCacheRead,
		p.PriceCacheWrite, p.PriceReasoning, p.PricePerCall, tiers,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 写入渠道定价失败: %w", translateError(err))
	}
	if id, idErr := res.LastInsertId(); idErr == nil && id > 0 {
		p.ID = uint64(id)
	}
	return nil
}

// Get 取当前生效的渠道价（effective_from <= now，最新一条）。
func (r *channelPriceRepo) Get(ctx context.Context, channelID uint64, modelSlug, group string, now time.Time) (*cpricing.Price, error) {
	p, err := scanChannelPrice(r.db.QueryRowContext(ctx,
		"SELECT "+channelPriceColumns+` FROM channel_prices
		 WHERE channel_id = ? AND model_slug = ? AND group_name = ? AND effective_from <= ?
		 ORDER BY effective_from DESC LIMIT 1`,
		channelID, modelSlug, group, timeIn(now)))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询渠道定价失败: %w", err)
	}
	return p, nil
}

// ListByChannel 列出渠道全部价位（含历史）。
func (r *channelPriceRepo) ListByChannel(ctx context.Context, channelID uint64) ([]cpricing.Price, error) {
	return r.list(ctx, "SELECT "+channelPriceColumns+
		" FROM channel_prices WHERE channel_id = ? ORDER BY model_slug ASC, group_name ASC, effective_from DESC", channelID)
}

// ListAll 列出全部价位。
func (r *channelPriceRepo) ListAll(ctx context.Context) ([]cpricing.Price, error) {
	return r.list(ctx, "SELECT "+channelPriceColumns+
		" FROM channel_prices ORDER BY model_slug ASC, group_name ASC, channel_id ASC, effective_from DESC")
}

// MaxForGroupModel 取该 (模型, 分组) 下各渠道当前生效价的最高输入/输出价（预扣用）。
func (r *channelPriceRepo) MaxForGroupModel(ctx context.Context, modelSlug, group string, now time.Time) (*cpricing.Price, error) {
	var (
		out                                                cpricing.Price
		maxIn, maxOut, maxCacheRead, maxReasoning, maxCall sql.NullInt64
	)
	err := r.db.QueryRowContext(ctx, `SELECT
			MAX(price_input), MAX(price_output), MAX(price_cache_read),
			MAX(price_reasoning), MAX(price_per_call)
		FROM channel_prices
		WHERE model_slug = ? AND group_name = ? AND effective_from <= ?`,
		modelSlug, group, timeIn(now)).Scan(&maxIn, &maxOut, &maxCacheRead, &maxReasoning, &maxCall)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询渠道价上限失败: %w", translateError(err))
	}
	if !maxIn.Valid && !maxOut.Valid {
		return nil, model.ErrNoRows
	}
	out.ModelSlug = modelSlug
	out.Group = group
	out.Mode = model.PricingModePerToken
	out.PriceInput = maxIn.Int64
	out.PriceOutput = maxOut.Int64
	out.PriceCacheRead = maxCacheRead.Int64
	out.PriceReasoning = maxReasoning.Int64
	out.PricePerCall = maxCall.Int64
	return &out, nil
}

// Delete 按 ID 删除一条价位。
func (r *channelPriceRepo) Delete(ctx context.Context, id uint64) error {
	res, err := r.db.ExecContext(ctx, "DELETE FROM channel_prices WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("store/mysql: 删除渠道定价失败: %w", translateError(err))
	}
	if n, nErr := res.RowsAffected(); nErr == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

func (r *channelPriceRepo) list(ctx context.Context, query string, args ...any) ([]cpricing.Price, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询渠道定价列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]cpricing.Price, 0, 8)
	for rows.Next() {
		p, scanErr := scanChannelPrice(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("store/mysql: 解析渠道定价行失败: %w", scanErr)
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历渠道定价失败: %w", translateError(err))
	}
	return out, nil
}
