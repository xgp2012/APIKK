package mem

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// tokenRepo 令牌仓储的内存实现。
//
// 与 MySQL 实现对齐的要点：
//   - Create 校验 user_id/key_hash/name，quota_used 恒从 0 起算，uuid 为空自动生成；
//   - GetByUUID / GetByKeyHash 过滤已软删令牌，GetByID 不过滤（审计需要）；
//   - Update 只写可配置项（name/group/status/quota_limit/rate_limit_qps/expires_at/
//     allowed_*），quota_used 只能由 AddUsed 原子累加；
//   - AddUsed 不接受负值；超限/已软删返回 Code=conflict 的 *model.GatewayError。
type tokenRepo struct {
	s *Store
}

var _ store.TokenRepo = (*tokenRepo)(nil)

// Create 插入令牌；key_hash 冲突返回 model.ErrDuplicate。
func (r *tokenRepo) Create(ctx context.Context, t *model.Token) error {
	if t == nil {
		return fmt.Errorf("store/mem: 令牌不能为空")
	}
	if t.UserID == 0 || t.KeyHash == "" || t.Name == "" {
		return fmt.Errorf("store/mem: 令牌缺少 user_id/key_hash/name")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tokenByHash[t.KeyHash]; ok {
		return fmt.Errorf("令牌哈希: %w", model.ErrDuplicate)
	}

	stored := cloneToken(t)
	if stored.UUID == "" {
		stored.UUID = uuid.NewString()
	} else if _, ok := s.tokenByUUID[stored.UUID]; ok {
		// MySQL 的 tokens 表未对 uuid 建唯一索引，但内存实现用 uuid 建索引，
		// 重复会覆盖索引导致 GetByUUID 结果不确定，故视为唯一冲突（生成端保证唯一）。
		return fmt.Errorf("令牌 UUID %q: %w", stored.UUID, model.ErrDuplicate)
	}

	s.seqToken++
	stored.ID = s.seqToken
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	stored.QuotaUsed = 0 // 统计口径：新建令牌从 0 起算
	if stored.Status == 0 {
		stored.Status = model.TokenStatusActive
	}
	stored.ExpiresAt = s.stampPtr(stored.ExpiresAt)
	s.tokens[stored.ID] = stored
	s.tokenByHash[stored.KeyHash] = stored.ID
	s.tokenByUUID[stored.UUID] = stored.ID
	*t = *cloneToken(stored)
	return nil
}

// GetByID 按主键读取（含已软删：鉴权路径据此区分「无效」与「已吊销」）。
func (r *tokenRepo) GetByID(ctx context.Context, id uint64) (*model.Token, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tokens[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneToken(t), nil
}

// GetByUUID 按对外 UUID 读取（不含已软删）。
func (r *tokenRepo) GetByUUID(ctx context.Context, uuid string) (*model.Token, error) {
	return r.getActive(func(s *Store) (map[string]uint64, string) { return s.tokenByUUID, uuid })
}

// GetByKeyHash 按 sha256(pepper‖key) 读取（不含已软删，与 MySQL 的 WHERE 条件一致）。
func (r *tokenRepo) GetByKeyHash(ctx context.Context, hash string) (*model.Token, error) {
	if hash == "" {
		return nil, model.ErrNoRows
	}
	return r.getActive(func(s *Store) (map[string]uint64, string) { return s.tokenByHash, hash })
}

// getActive 按唯一索引查找未软删的令牌。
func (r *tokenRepo) getActive(pick func(*Store) (map[string]uint64, string)) (*model.Token, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	idx, key := pick(s)
	id, ok := idx[key]
	if !ok {
		return nil, model.ErrNoRows
	}
	t, ok := s.tokens[id]
	if !ok || t.DeletedAt != nil {
		return nil, model.ErrNoRows
	}
	return cloneToken(t), nil
}

// ListByUser 列出某用户未删除的令牌（id 倒序，新建在前）。
func (r *tokenRepo) ListByUser(ctx context.Context, userID uint64) ([]model.Token, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Token, 0, 8)
	for _, t := range s.tokens {
		if t.UserID == userID && t.DeletedAt == nil {
			matched = append(matched, t)
		}
	}
	sortByIDDesc(matched, func(t *model.Token) uint64 { return t.ID })

	out := make([]model.Token, len(matched))
	for i, t := range matched {
		out[i] = *cloneToken(t)
	}
	return out, nil
}

// ListAll 全局令牌列表（管理端），按 id 倒序分页（默认 50 / 上限 500）。
func (r *tokenRepo) ListAll(ctx context.Context, limit, offset int) ([]model.Token, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Token, 0, len(s.tokens))
	for _, t := range s.tokens {
		if t.DeletedAt == nil {
			matched = append(matched, t)
		}
	}
	sortByIDDesc(matched, func(t *model.Token) uint64 { return t.ID })

	limit, offset = page(limit, offset, 50, 500)
	page := paginate(matched, limit, offset)
	out := make([]model.Token, len(page))
	for i, t := range page {
		out[i] = *cloneToken(t)
	}
	return out, nil
}

// Update 更新令牌可配置项（轮换 key_hash 由调用方先软删再新建，本方法不写哈希）。
// 已软删令牌返回 model.ErrNoRows。
func (r *tokenRepo) Update(ctx context.Context, t *model.Token) error {
	if t == nil || t.ID == 0 {
		return fmt.Errorf("store/mem: 更新令牌需要 ID")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.tokens[t.ID]
	if !ok || cur.DeletedAt != nil {
		return model.ErrNoRows
	}
	stored := cloneToken(cur) // 保留 key_hash/uuid/quota_used/accessed_at/created_at
	stored.Name = t.Name
	stored.Group = cloneStringPtr(t.Group)
	stored.Status = t.Status
	stored.QuotaLimit = t.QuotaLimit
	stored.RateLimitQPS = t.RateLimitQPS
	stored.ExpiresAt = s.stampPtr(t.ExpiresAt)
	stored.AllowedModels = cloneStrings(t.AllowedModels)
	stored.AllowedIPs = cloneStrings(t.AllowedIPs)
	s.tokens[stored.ID] = stored
	return nil
}

// AddUsed 原子累加令牌已用额度（deltaMicro 可为负，用于结算差额退回）。
//
// 判定顺序：0 为无操作；累加后低于 0 则夹到 0（退不回负额度）；
// 已软删或累加后超过 quota_limit（且非无限额度）返回 Code=conflict 的网关错误且不写入。
func (r *tokenRepo) AddUsed(ctx context.Context, tokenID uint64, deltaMicro int64) error {
	if deltaMicro == 0 {
		return nil
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	t, ok := s.tokens[tokenID]
	if !ok {
		return model.ErrNoRows
	}
	if t.DeletedAt != nil {
		return model.Conflict("令牌已删除")
	}
	if deltaMicro > 0 && !t.Unlimited() && t.QuotaUsed+deltaMicro > t.QuotaLimit {
		return model.Conflict("令牌额度已耗尽").WithParam("quota_limit")
	}
	t.QuotaUsed += deltaMicro
	if t.QuotaUsed < 0 {
		t.QuotaUsed = 0 // 退款不产生负已用额度
	}
	return nil
}

// TouchAccessed 记录最近访问时间（热路径失败不影响主流程）。
func (r *tokenRepo) TouchAccessed(ctx context.Context, tokenID uint64, at time.Time) error {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tokens[tokenID]
	if !ok {
		return model.ErrNoRows
	}
	ts := s.stamp(at)
	t.AccessedAt = &ts
	return nil
}

// SoftDelete 软删令牌并同时置为禁用（保证缓存未失效期间也不会被继续使用）。
// 已软删令牌再次调用返回 model.ErrNoRows（与 MySQL 的 `AND deleted_at IS NULL` 一致）。
func (r *tokenRepo) SoftDelete(ctx context.Context, tokenID uint64, at time.Time) error {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tokens[tokenID]
	if !ok || t.DeletedAt != nil {
		return model.ErrNoRows
	}
	ts := s.stamp(at)
	t.DeletedAt = &ts
	t.Status = model.TokenStatusDisabled
	return nil
}
