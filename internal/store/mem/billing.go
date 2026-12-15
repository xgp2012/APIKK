package mem

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// ---------------------------------------------------------------- 卡密

// redemptionRepo 卡密仓储的内存实现。code_hash 唯一（库中不存明文）。
// 批量生成是「整批原子」的：任一 code_hash 重复都不写入任何行（对应 MySQL 单事务）。
// 状态流转的并发控制由调用方负责（与 mysql 实现相同，本层只做持久化）。
type redemptionRepo struct {
	s *Store
}

var _ store.RedemptionRepo = (*redemptionRepo)(nil)

// CreateBatch 批量生成卡密。
func (r *redemptionRepo) CreateBatch(ctx context.Context, items []model.Redemption) error {
	if len(items) == 0 {
		return nil
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	seen := make(map[string]struct{}, len(items))
	for i := range items {
		h := items[i].CodeHash
		if h == "" || items[i].BatchNo == "" {
			return fmt.Errorf("store/mem: 卡密缺少 code_hash/batch_no")
		}
		if _, dup := seen[h]; dup {
			return fmt.Errorf("批内重复卡密哈希: %w", model.ErrDuplicate)
		}
		seen[h] = struct{}{}
		if _, dup := s.redeemByHash[h]; dup {
			return fmt.Errorf("卡密哈希已存在: %w", model.ErrDuplicate)
		}
	}

	for i := range items {
		s.seqRedemption++
		stored := cloneRedemption(&items[i])
		stored.ID = s.seqRedemption
		stored.CreatedAt = s.stamp(stored.CreatedAt)
		stored.UsedAt = s.stampPtr(stored.UsedAt)
		stored.ExpiresAt = s.stampPtr(stored.ExpiresAt)
		if stored.Status == "" {
			stored.Status = model.RedemptionUnused
		}
		s.redemptions[stored.ID] = stored
		s.redeemByHash[stored.CodeHash] = stored.ID
		items[i] = *cloneRedemption(stored)
	}
	return nil
}

// GetByCodeHash 按哈希查卡密。
func (r *redemptionRepo) GetByCodeHash(ctx context.Context, hash string) (*model.Redemption, error) {
	if hash == "" {
		return nil, model.ErrNoRows
	}
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.redeemByHash[hash]
	if !ok {
		return nil, model.ErrNoRows
	}
	item, ok := s.redemptions[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneRedemption(item), nil
}

// Update 更新卡密状态与使用信息（status/used_by/used_at/expires_at）。
// 状态机：unused → used/disabled/expired 单向；used 不可回退（防止已充值卡密被重新使用）。
func (r *redemptionRepo) Update(ctx context.Context, rd *model.Redemption) error {
	if rd == nil || rd.ID == 0 {
		return fmt.Errorf("store/mem: UpdateRedemption 参数不完整")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.redemptions[rd.ID]
	if !ok {
		return model.ErrNoRows
	}
	if rd.Status != "" && rd.Status != cur.Status && cur.Status == model.RedemptionUsed {
		return model.Conflict(fmt.Sprintf("卡密已使用，状态不可从 %s 改为 %s", cur.Status, rd.Status)).WithParam("status")
	}
	stored := cloneRedemption(cur)
	stored.Status = rd.Status
	stored.UsedBy = cloneUint64Ptr(rd.UsedBy)
	stored.UsedAt = s.stampPtr(rd.UsedAt)
	stored.ExpiresAt = s.stampPtr(rd.ExpiresAt)
	s.redemptions[stored.ID] = stored
	return nil
}

// List 分页查询卡密（batch_no / status 为空表示不过滤），排序 id DESC。
func (r *redemptionRepo) List(ctx context.Context, batchNo, status string, limit, offset int) ([]model.Redemption, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Redemption, 0, len(s.redemptions))
	for _, rd := range s.redemptions {
		if batchNo != "" && rd.BatchNo != batchNo {
			continue
		}
		if status != "" && rd.Status != status {
			continue
		}
		matched = append(matched, rd)
	}
	sortByIDDesc(matched, func(rd *model.Redemption) uint64 { return rd.ID })

	total := int64(len(matched))
	limit, offset = page(limit, offset, 50, 500)
	rows := paginate(matched, limit, offset)
	out := make([]model.Redemption, len(rows))
	for i, rd := range rows {
		out[i] = *cloneRedemption(rd)
	}
	return out, total, nil
}

// ListExpired 列出已过期但状态仍为 unused 的卡密（expires_at <= now，升序）。
func (r *redemptionRepo) ListExpired(ctx context.Context, now time.Time, limit int) ([]model.Redemption, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	at := now.UTC()
	matched := make([]*model.Redemption, 0, 8)
	for _, rd := range s.redemptions {
		if rd.Status != model.RedemptionUnused {
			continue
		}
		if rd.ExpiresAt == nil || rd.ExpiresAt.After(at) {
			continue
		}
		matched = append(matched, rd)
	}
	// expires_at 非空（上面已排除 nil），可直接按时间升序。
	slices.SortStableFunc(matched, func(a, b *model.Redemption) int {
		switch {
		case a.ExpiresAt.Before(*b.ExpiresAt):
			return -1
		case a.ExpiresAt.After(*b.ExpiresAt):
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
	out := make([]model.Redemption, len(rows))
	for i, rd := range rows {
		out[i] = *cloneRedemption(rd)
	}
	return out, nil
}

// ---------------------------------------------------------------- 佣金

// commissionRepo 佣金仓储：唯一键 (order_id, user_id, level)，防同一订单重复返佣。
type commissionRepo struct {
	s *Store
}

var _ store.CommissionRepo = (*commissionRepo)(nil)

// Create 写入佣金记录；同一 (订单, 受益人, 层级) 重复返回 model.ErrDuplicate。
func (r *commissionRepo) Create(ctx context.Context, c *model.Commission) error {
	if c == nil || c.OrderID == 0 || c.UserID == 0 || c.Level <= 0 {
		return fmt.Errorf("store/mem: 佣金记录缺少 order_id/user_id/level")
	}
	key := commissionKey(c.OrderID, c.UserID, c.Level)
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.commByKey[key]; ok {
		return fmt.Errorf("佣金 (订单=%d,用户=%d,层级=%d): %w", c.OrderID, c.UserID, c.Level, model.ErrDuplicate)
	}
	s.seqCommission++
	stored := cloneCommission(c)
	stored.ID = s.seqCommission
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	stored.SettledAt = s.stampPtr(stored.SettledAt)
	if stored.State == "" {
		stored.State = model.CommissionPending
	}
	s.commissions[stored.ID] = stored
	s.commByKey[key] = stored.ID
	*c = *cloneCommission(stored)
	return nil
}

// ListByUser 列出某受益人的佣金（id 倒序）。
func (r *commissionRepo) ListByUser(ctx context.Context, userID uint64, limit, offset int) ([]model.Commission, int64, error) {
	return r.list(func(c *model.Commission) bool { return c.UserID == userID }, limit, offset)
}

// ListByState 按状态列出佣金（后台结算任务用）。
func (r *commissionRepo) ListByState(ctx context.Context, state string, limit, offset int) ([]model.Commission, int64, error) {
	return r.list(func(c *model.Commission) bool { return state == "" || c.State == state }, limit, offset)
}

// UpdateState 更新佣金状态。终态（settled/reversed）不可回退到 pending，
// 只有写入 settled 时更新 settled_at。
func (r *commissionRepo) UpdateState(ctx context.Context, id uint64, state string, at time.Time) error {
	if id == 0 || state == "" {
		return fmt.Errorf("store/mem: UpdateCommissionState 参数不完整")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.commissions[id]
	if !ok {
		return model.ErrNoRows
	}
	if c.State != state && c.State != model.CommissionPending {
		return model.Conflict(fmt.Sprintf("佣金状态不可从 %s 改为 %s", c.State, state)).WithParam("state")
	}
	c.State = state
	if state == model.CommissionSettled {
		ts := s.stamp(at)
		c.SettledAt = &ts
	}
	return nil
}

// SumByUser 返回某受益人已结算（settled）与待结算（pending）佣金之和；
// reversed（已冲销）不计入任何一侧。
func (r *commissionRepo) SumByUser(ctx context.Context, userID uint64) (settled int64, pending int64, err error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.commissions {
		if c.UserID != userID {
			continue
		}
		switch c.State {
		case model.CommissionSettled:
			settled += c.AmountMicro
		case model.CommissionPending:
			pending += c.AmountMicro
		}
	}
	return settled, pending, nil
}

// list 统一的佣金过滤 + 分页实现（id 倒序，默认 50 / 上限 500）。
func (r *commissionRepo) list(keep func(*model.Commission) bool, limit, offset int) ([]model.Commission, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Commission, 0, len(s.commissions))
	for _, c := range s.commissions {
		if keep(c) {
			matched = append(matched, c)
		}
	}
	sortByIDDesc(matched, func(c *model.Commission) uint64 { return c.ID })

	total := int64(len(matched))
	limit, offset = page(limit, offset, 50, 500)
	rows := paginate(matched, limit, offset)
	out := make([]model.Commission, len(rows))
	for i, c := range rows {
		out[i] = *cloneCommission(c)
	}
	return out, total, nil
}

// commissionKey 生成 (order_id, user_id, level) 联合键。
func commissionKey(orderID, userID uint64, level int) string {
	return fmt.Sprintf("%d|%d|%d", orderID, userID, level)
}

// ---------------------------------------------------------------- 提现

// withdrawalTransitions 提现状态合法迁移表：必须先审核（approved）才能打款（paid）。
var withdrawalTransitions = map[string]map[string]bool{
	model.WithdrawalApplied: {
		model.WithdrawalApproved: true,
		model.WithdrawalRejected: true,
	},
	model.WithdrawalApproved: {
		model.WithdrawalPaid:     true,
		model.WithdrawalRejected: true,
	},
}

// withdrawalRepo 提现仓储。状态流转由调用方（审核流）用条件更新保证。
type withdrawalRepo struct {
	s *Store
}

var _ store.WithdrawalRepo = (*withdrawalRepo)(nil)

// Create 创建提现申请。
func (r *withdrawalRepo) Create(ctx context.Context, w *model.Withdrawal) error {
	if w == nil || w.UserID == 0 {
		return fmt.Errorf("store/mem: 提现记录缺少 user_id")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seqWithdrawal++
	stored := cloneWithdrawal(w)
	stored.ID = s.seqWithdrawal
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	stored.ReviewedAt = s.stampPtr(stored.ReviewedAt)
	if stored.Status == "" {
		stored.Status = model.WithdrawalApplied
	}
	s.withdrawals[stored.ID] = stored
	*w = *cloneWithdrawal(stored)
	return nil
}

// List 分页查询提现（userID / status 为空表示不过滤），id 倒序。
func (r *withdrawalRepo) List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Withdrawal, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Withdrawal, 0, len(s.withdrawals))
	for _, w := range s.withdrawals {
		if userID != nil && w.UserID != *userID {
			continue
		}
		if status != "" && w.Status != status {
			continue
		}
		matched = append(matched, w)
	}
	sortByIDDesc(matched, func(w *model.Withdrawal) uint64 { return w.ID })

	total := int64(len(matched))
	limit, offset = page(limit, offset, 50, 500)
	rows := paginate(matched, limit, offset)
	out := make([]model.Withdrawal, len(rows))
	for i, w := range rows {
		out[i] = *cloneWithdrawal(w)
	}
	return out, total, nil
}

// Update 更新提现状态与审核信息（status/reviewer_id/reviewed_at/account_info）。
// 状态机：applied → approved|rejected；approved → paid|rejected；终态不可回退。
func (r *withdrawalRepo) Update(ctx context.Context, w *model.Withdrawal) error {
	if w == nil || w.ID == 0 {
		return fmt.Errorf("store/mem: UpdateWithdrawal 参数不完整")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.withdrawals[w.ID]
	if !ok {
		return model.ErrNoRows
	}
	if w.Status != "" && w.Status != cur.Status && !withdrawalTransitions[cur.Status][w.Status] {
		return model.Conflict(fmt.Sprintf("提现状态不能从 %s 变为 %s", cur.Status, w.Status)).WithParam("status")
	}
	stored := cloneWithdrawal(cur)
	stored.Status = w.Status
	stored.Method = w.Method
	stored.AccountInfo = w.AccountInfo
	stored.ReviewerID = cloneUint64Ptr(w.ReviewerID)
	stored.ReviewedAt = s.stampPtr(w.ReviewedAt)
	s.withdrawals[stored.ID] = stored
	return nil
}

// ---------------------------------------------------------------- 发票

// invoiceRepo 发票仓储。状态流转由调用方（开票流程）用条件更新保证。
type invoiceRepo struct {
	s *Store
}

var _ store.InvoiceRepo = (*invoiceRepo)(nil)

// Create 创建发票申请。
func (r *invoiceRepo) Create(ctx context.Context, inv *model.Invoice) error {
	if inv == nil || inv.UserID == 0 {
		return fmt.Errorf("store/mem: 发票记录缺少 user_id")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seqInvoice++
	stored := cloneInvoice(inv)
	stored.ID = s.seqInvoice
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	if stored.Status == "" {
		stored.Status = model.InvoiceApplied
	}
	s.invoices[stored.ID] = stored
	*inv = *cloneInvoice(stored)
	return nil
}

// List 分页查询发票（userID / status 为空表示不过滤），id 倒序。
func (r *invoiceRepo) List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Invoice, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Invoice, 0, len(s.invoices))
	for _, inv := range s.invoices {
		if userID != nil && inv.UserID != *userID {
			continue
		}
		if status != "" && inv.Status != status {
			continue
		}
		matched = append(matched, inv)
	}
	sortByIDDesc(matched, func(inv *model.Invoice) uint64 { return inv.ID })

	total := int64(len(matched))
	limit, offset = page(limit, offset, 50, 500)
	rows := paginate(matched, limit, offset)
	out := make([]model.Invoice, len(rows))
	for i, inv := range rows {
		out[i] = *cloneInvoice(inv)
	}
	return out, total, nil
}

// invoiceTransitions 发票状态合法迁移表：applied → issuing|rejected；issuing → issued|rejected。
var invoiceTransitions = map[string]map[string]bool{
	model.InvoiceApplied: {
		model.InvoiceIssuing:  true,
		model.InvoiceRejected: true,
	},
	model.InvoiceIssuing: {
		model.InvoiceIssued:   true,
		model.InvoiceRejected: true,
	},
}

// Update 更新发票全部可编辑字段，并校验状态机（issued 为终态）。
func (r *invoiceRepo) Update(ctx context.Context, inv *model.Invoice) error {
	if inv == nil || inv.ID == 0 {
		return fmt.Errorf("store/mem: UpdateInvoice 参数不完整")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.invoices[inv.ID]
	if !ok {
		return model.ErrNoRows
	}
	if inv.Status != "" && inv.Status != cur.Status && !invoiceTransitions[cur.Status][inv.Status] {
		return model.Conflict(fmt.Sprintf("发票状态不能从 %s 变为 %s", cur.Status, inv.Status)).WithParam("status")
	}
	stored := cloneInvoice(inv)
	stored.CreatedAt = cur.CreatedAt
	s.invoices[stored.ID] = stored
	return nil
}
