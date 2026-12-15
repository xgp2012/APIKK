package mem

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// holdRepo 预扣仓储的内存实现。
//
// 生命周期：held → settled（结算完成）或 held → released（失败退款 / 超时回收）。
// 状态推进的并发条件由 MySQL 层的 `WHERE state = 'held'` 提供，这里在同一把锁内
// 复刻：只有 held 才能流转；重复置同一终态视为幂等成功（worker 重投安全）。
type holdRepo struct {
	s *Store
}

var _ store.HoldRepo = (*holdRepo)(nil)

// Create 创建预扣记录；hold_id 冲突返回 model.ErrDuplicate。
func (r *holdRepo) Create(ctx context.Context, h *model.QuotaHold) error {
	if h == nil || h.HoldID == "" || h.UserID == 0 || h.TokenID == 0 {
		return fmt.Errorf("store/mem: CreateHold 参数不完整")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.holds[h.HoldID]; ok {
		return fmt.Errorf("预扣 %q: %w", h.HoldID, model.ErrDuplicate)
	}
	stored := cloneHold(h)
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	stored.ExpiresAt = s.stamp(stored.ExpiresAt)
	if stored.State == "" {
		stored.State = model.HoldStateHeld
	}
	s.holds[stored.HoldID] = stored
	*h = *cloneHold(stored)
	return nil
}

// GetByHoldID 按 hold_id 读取。
func (r *holdRepo) GetByHoldID(ctx context.Context, holdID string) (*model.QuotaHold, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.holds[holdID]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneHold(h), nil
}

// UpdateState 推进预扣状态并同步写入 expires_at=at（与 MySQL 实现相同）。
// 已终结的记录再次置同一状态视为幂等成功；试图把终态改成另一终态返回错误。
// 记录不存在返回 model.ErrNoRows。
func (r *holdRepo) UpdateState(ctx context.Context, holdID, state string, at time.Time) error {
	if holdID == "" || state == "" {
		return fmt.Errorf("store/mem: UpdateHoldState 参数不完整")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	h, ok := s.holds[holdID]
	if !ok {
		return model.ErrNoRows
	}
	if h.State == state {
		return nil // 幂等
	}
	if h.State != model.HoldStateHeld {
		return model.Conflict(fmt.Sprintf("预扣状态不可回退（%s → %s）", h.State, state))
	}
	h.State = state
	h.ExpiresAt = s.stamp(at)
	return nil
}

// ListExpired 列出已超时未结算的预扣：state=held 且 expires_at <= now，按 expires_at 升序。
// 上限 1000 条、默认 200 条（与 mysql 实现的 page(limit, 0, 200, 1000) 一致）。
func (r *holdRepo) ListExpired(ctx context.Context, now time.Time, limit int) ([]model.QuotaHold, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	at := now.UTC()
	matched := make([]*model.QuotaHold, 0, 8)
	for _, h := range s.holds {
		if h.State == model.HoldStateHeld && !h.ExpiresAt.After(at) {
			matched = append(matched, h)
		}
	}
	slices.SortStableFunc(matched, func(a, b *model.QuotaHold) int {
		switch {
		case a.ExpiresAt.Before(b.ExpiresAt):
			return -1
		case a.ExpiresAt.After(b.ExpiresAt):
			return 1
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})

	limit, _ = page(limit, 0, 200, 1000)
	rows := paginate(matched, limit, 0)
	out := make([]model.QuotaHold, len(rows))
	for i, h := range rows {
		out[i] = *cloneHold(h)
	}
	return out, nil
}

// SumHeld 汇总所有在持（state=held）的预扣金额，用于对账。
func (r *holdRepo) SumHeld(ctx context.Context) (int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	var sum int64
	for _, h := range s.holds {
		if h.State == model.HoldStateHeld {
			sum += h.AmountMicro
		}
	}
	return sum, nil
}
