package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// modelRepo 模型目录（SEO 定价页数据源）。
type modelRepo struct{ db *sql.DB }

const modelColumns = `id, slug, display_name, provider, modality, context_len, max_output,
	description, features, is_public, seo_title, seo_desc, sort_order, created_at`

// scanModelInfo 把一行结果映射为 model.ModelInfo。
func scanModelInfo(sc rowScanner) (*model.ModelInfo, error) {
	var (
		m           model.ModelInfo
		modality    string
		contextLen  sql.NullInt64
		maxOutput   sql.NullInt64
		description sql.NullString
		features    sql.NullString
		isPublic    bool
		seoTitle    sql.NullString
		seoDesc     sql.NullString
		createdAt   time.Time
	)
	err := sc.Scan(&m.ID, &m.Slug, &m.DisplayName, &m.Provider, &modality, &contextLen, &maxOutput,
		&description, &features, &isPublic, &seoTitle, &seoDesc, &m.SortOrder, &createdAt)
	if err != nil {
		return nil, translateError(err)
	}
	m.Modality = modality
	if contextLen.Valid {
		v := int(contextLen.Int64)
		m.ContextLen = &v
	}
	if maxOutput.Valid {
		v := int(maxOutput.Int64)
		m.MaxOutput = &v
	}
	if description.Valid {
		v := description.String
		m.Description = &v
	}
	if features.Valid {
		m.Features = jsonArrayOut([]byte(features.String))
	}
	m.IsPublic = isPublic
	if seoTitle.Valid {
		v := seoTitle.String
		m.SEOTitle = &v
	}
	if seoDesc.Valid {
		v := seoDesc.String
		m.SEODesc = &v
	}
	m.CreatedAt = createdAt.UTC()
	return &m, nil
}

// Upsert 按 slug 插入或更新模型目录。
func (r *modelRepo) Upsert(ctx context.Context, m *model.ModelInfo) error {
	if m == nil || strings.TrimSpace(m.Slug) == "" {
		return fmt.Errorf("store/mysql: UpsertModel 缺少 slug")
	}
	modality := m.Modality
	if modality == "" {
		modality = "text"
	}
	provider := m.Provider
	if provider == "" {
		provider = "custom"
	}
	displayName := m.DisplayName
	if displayName == "" {
		displayName = m.Slug
	}
	var seoTitle, seoDesc any
	if m.SEOTitle != nil {
		seoTitle = emptyAsNull(*m.SEOTitle)
	}
	if m.SEODesc != nil {
		seoDesc = emptyAsNull(*m.SEODesc)
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO models
		(slug, display_name, provider, modality, context_len, max_output, description, features,
		 is_public, seo_title, seo_desc, sort_order, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON DUPLICATE KEY UPDATE
			display_name = ?, provider = ?, modality = ?, context_len = ?, max_output = ?,
			description = ?, features = ?, is_public = ?, seo_title = ?, seo_desc = ?, sort_order = ?`,
		m.Slug, displayName, provider, modality, nullableIntPtr(m.ContextLen), nullableIntPtr(m.MaxOutput),
		nullString(m.Description), jsonArrayIn(m.Features), m.IsPublic, seoTitle, seoDesc,
		m.SortOrder, timeIn(m.CreatedAt),
		displayName, provider, modality, nullableIntPtr(m.ContextLen), nullableIntPtr(m.MaxOutput),
		nullString(m.Description), jsonArrayIn(m.Features), m.IsPublic, seoTitle, seoDesc, m.SortOrder,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 写入模型失败: %w", translateError(err))
	}
	return nil
}

// GetBySlug 按 slug 取模型。
func (r *modelRepo) GetBySlug(ctx context.Context, slug string) (*model.ModelInfo, error) {
	m, err := scanModelInfo(r.db.QueryRowContext(ctx,
		"SELECT "+modelColumns+" FROM models WHERE slug = ?", slug))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询模型失败: %w", err)
	}
	return m, nil
}

// List 列出模型目录；publicOnly=true 只返回进 SEO 目录的模型。
func (r *modelRepo) List(ctx context.Context, publicOnly bool) ([]model.ModelInfo, error) {
	query := "SELECT " + modelColumns + " FROM models"
	if publicOnly {
		query += " WHERE is_public = 1"
	}
	query += " ORDER BY sort_order DESC, slug ASC"
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询模型列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.ModelInfo, 0, 16)
	for rows.Next() {
		m, scanErr := scanModelInfo(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("store/mysql: 解析模型行失败: %w", scanErr)
		}
		out = append(out, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历模型列表失败: %w", translateError(err))
	}
	return out, nil
}

// Delete 删除模型目录条目（定价历史保留，便于审计改价轨迹）。
func (r *modelRepo) Delete(ctx context.Context, slug string) error {
	res, err := r.db.ExecContext(ctx, "DELETE FROM models WHERE slug = ?", slug)
	if err != nil {
		return fmt.Errorf("store/mysql: 删除模型失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

// ---------------------------------------------------------------------------
// 定价
// ---------------------------------------------------------------------------

// pricingRepo 定价仓储。改价只追加新 effective_from 行，历史价位保留。
type pricingRepo struct{ db *sql.DB }

const pricingColumns = `id, model_slug, group_name, mode, price_input, price_output,
	price_cache_read, price_cache_write, price_reasoning, price_per_call, tier_json, effective_from`

// scanPricing 把一行结果映射为 model.ModelPricing。
func scanPricing(sc rowScanner) (*model.ModelPricing, error) {
	var (
		p        model.ModelPricing
		mode     string
		tiersRaw sql.NullString
	)
	err := sc.Scan(&p.ID, &p.ModelSlug, &p.Group, &mode, &p.PriceInput, &p.PriceOutput,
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

// Upsert 写入定价行；同一 (model_slug, group_name, effective_from) 视为同一价位，覆盖价格字段。
func (r *pricingRepo) Upsert(ctx context.Context, p *model.ModelPricing) error {
	if p == nil || p.ModelSlug == "" {
		return fmt.Errorf("store/mysql: UpsertPricing 缺少 model_slug")
	}
	group := p.Group
	if group == "" {
		group = "default"
	}
	mode := p.Mode
	if mode == "" {
		mode = model.PricingModePerToken
	}
	effectiveFrom := timeIn(p.EffectiveFrom)
	var tiers any
	if len(p.Tiers) > 0 {
		raw, err := json.Marshal(p.Tiers)
		if err != nil {
			return fmt.Errorf("store/mysql: 序列化阶梯价失败: %w", err)
		}
		tiers = string(raw)
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO model_pricing
		(model_slug, group_name, mode, price_input, price_output, price_cache_read,
		 price_cache_write, price_reasoning, price_per_call, tier_json, effective_from)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON DUPLICATE KEY UPDATE
			mode = ?, price_input = ?, price_output = ?, price_cache_read = ?,
			price_cache_write = ?, price_reasoning = ?, price_per_call = ?, tier_json = ?`,
		p.ModelSlug, group, mode, p.PriceInput, p.PriceOutput, p.PriceCacheRead,
		p.PriceCacheWrite, p.PriceReasoning, p.PricePerCall, tiers, effectiveFrom,
		mode, p.PriceInput, p.PriceOutput, p.PriceCacheRead,
		p.PriceCacheWrite, p.PriceReasoning, p.PricePerCall, tiers,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 写入定价失败: %w", translateError(err))
	}
	return nil
}

// Get 取当前生效的最新一条（effective_from <= now）。
func (r *pricingRepo) Get(ctx context.Context, modelSlug, group string, now time.Time) (*model.ModelPricing, error) {
	p, err := scanPricing(r.db.QueryRowContext(ctx,
		"SELECT "+pricingColumns+` FROM model_pricing
		 WHERE model_slug = ? AND group_name = ? AND effective_from <= ?
		 ORDER BY effective_from DESC LIMIT 1`,
		modelSlug, group, timeIn(now)))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询定价失败: %w", err)
	}
	return p, nil
}

// ListByModel 列出某模型全部价位（含历史，按生效时间倒序）。
func (r *pricingRepo) ListByModel(ctx context.Context, modelSlug string) ([]model.ModelPricing, error) {
	return r.list(ctx, "SELECT "+pricingColumns+
		" FROM model_pricing WHERE model_slug = ? ORDER BY effective_from DESC", modelSlug)
}

// ListAll 列出全部定价（后台定价页与缓存预热用）。
func (r *pricingRepo) ListAll(ctx context.Context) ([]model.ModelPricing, error) {
	return r.list(ctx, "SELECT "+pricingColumns+
		" FROM model_pricing ORDER BY model_slug ASC, group_name ASC, effective_from DESC")
}

func (r *pricingRepo) list(ctx context.Context, query string, args ...any) ([]model.ModelPricing, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询定价列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.ModelPricing, 0, 32)
	for rows.Next() {
		p, scanErr := scanPricing(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("store/mysql: 解析定价行失败: %w", scanErr)
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历定价列表失败: %w", translateError(err))
	}
	return out, nil
}

// Delete 删除单条定价（用于纠正录错的历史价位）。
func (r *pricingRepo) Delete(ctx context.Context, id uint64) error {
	res, err := r.db.ExecContext(ctx, "DELETE FROM model_pricing WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("store/mysql: 删除定价失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}
