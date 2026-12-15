package mem

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// orderRepo 订单仓储的内存实现，含订单状态机校验。
//
// 合法流转（plan 9.1）：
//
//	created → pending | paid | closed | failed
//	pending → paid | closed | failed
//	closed  → paid            （已关单后收到成功回调：允许补入账，由调用方写审计告警）
//	paid    → refunded
//	refunded / failed         终态
//
// 与 MySQL 实现的差异（有意为之）：mysql 层只做持久化，状态机由 payment 层推进；
// 内存实现额外校验状态机，让本地开发与单测能立即发现非法流转（见 store_test.go）。
// 该校验只在「本次调用确实改变状态」时触发，读写同状态（幂等重放）不被拒绝。
type orderRepo struct {
	s *Store
}

var _ store.OrderRepo = (*orderRepo)(nil)

// orderTransitions 状态机邻接表。
var orderTransitions = map[string]map[string]bool{
	model.OrderStatusCreated: {
		model.OrderStatusPending: true,
		model.OrderStatusPaid:    true,
		model.OrderStatusClosed:  true,
		model.OrderStatusFailed:  true,
	},
	model.OrderStatusPending: {
		model.OrderStatusPaid:   true,
		model.OrderStatusClosed: true,
		model.OrderStatusFailed: true,
	},
	model.OrderStatusClosed: {
		// 补入账路径：漏单比重复入账危害小，但必须由回调验签 + 审计兜底。
		model.OrderStatusPaid: true,
	},
	model.OrderStatusPaid: {
		model.OrderStatusRefunded: true,
	},
	model.OrderStatusRefunded: {},
	model.OrderStatusFailed:   {},
}

// Create 创建订单：order_no 唯一；(provider, provider_trade_no) 唯一（trade_no 为空不参与）。
func (r *orderRepo) Create(ctx context.Context, o *model.Order) error {
	if o == nil {
		return fmt.Errorf("store/mem: CreateOrder 参数为空")
	}
	if strings.TrimSpace(o.OrderNo) == "" || o.UserID == 0 {
		return fmt.Errorf("store/mem: 订单缺少 order_no/user_id")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.orders[o.OrderNo]; ok {
		return fmt.Errorf("订单号 %q: %w", o.OrderNo, model.ErrDuplicate)
	}
	tradeKey, hasTrade := orderTradeKey(o.Provider, o.ProviderTradeNo)
	if hasTrade {
		if _, ok := s.orderByTrade[tradeKey]; ok {
			return fmt.Errorf("渠道流水号 %q: %w", tradeKey, model.ErrDuplicate)
		}
	}

	stored := cloneOrder(o)
	if stored.Kind == "" {
		stored.Kind = model.OrderKindRecharge
	}
	if stored.Status == "" {
		stored.Status = model.OrderStatusCreated
	}
	if !isOrderStatus(stored.Status) {
		return fmt.Errorf("store/mem: 订单状态非法: %q", stored.Status)
	}
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	if stored.UpdatedAt.IsZero() {
		stored.UpdatedAt = stored.CreatedAt
	} else {
		stored.UpdatedAt = stored.UpdatedAt.UTC()
	}
	stored.PaidAt = s.stampPtr(stored.PaidAt)
	stored.ClosedAt = s.stampPtr(stored.ClosedAt)
	s.orders[stored.OrderNo] = stored
	if hasTrade {
		s.orderByTrade[tradeKey] = stored.OrderNo
	}
	*o = *cloneOrder(stored)
	return nil
}

// GetByOrderNo 按订单号读取。
func (r *orderRepo) GetByOrderNo(ctx context.Context, orderNo string) (*model.Order, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	o, ok := s.orders[orderNo]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneOrder(o), nil
}

// GetByProviderTradeNo 按渠道流水号读取（回调幂等的第二道防线）。
func (r *orderRepo) GetByProviderTradeNo(ctx context.Context, provider, tradeNo string) (*model.Order, error) {
	key, ok := orderTradeKey(provider, &tradeNo)
	if !ok {
		return nil, model.ErrNoRows
	}
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	orderNo, ok := s.orderByTrade[key]
	if !ok {
		return nil, model.ErrNoRows
	}
	o, ok := s.orders[orderNo]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneOrder(o), nil
}

// Update 更新订单并校验状态机（见文件头说明）。
// 定位顺序与 MySQL 实现一致：ID 非 0 用主键，否则用 order_no。
// paid_at / closed_at / kind / created_at 均由调用方或首次写入决定，本方法不改写。
func (r *orderRepo) Update(ctx context.Context, o *model.Order) error {
	if o == nil || (o.ID == 0 && strings.TrimSpace(o.OrderNo) == "") {
		return fmt.Errorf("store/mem: UpdateOrder 参数不完整")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, orderNo := s.lookupOrderLocked(o)
	if cur == nil {
		return model.ErrNoRows
	}
	if o.Status != "" && !isOrderStatus(o.Status) {
		return fmt.Errorf("store/mem: 订单状态非法: %q", o.Status)
	}
	if o.Status != "" && o.Status != cur.Status && !orderTransitions[cur.Status][o.Status] {
		return model.Conflict(fmt.Sprintf("订单状态不能从 %s 变为 %s", cur.Status, o.Status)).WithParam("status")
	}

	// 渠道流水号的唯一键变更校验。
	newTradeKey, hasTrade := orderTradeKey(o.Provider, o.ProviderTradeNo)
	if hasTrade {
		if existing, ok := s.orderByTrade[newTradeKey]; ok && existing != cur.OrderNo {
			return fmt.Errorf("渠道流水号 %q: %w", newTradeKey, model.ErrDuplicate)
		}
	}

	stored := cloneOrder(o)
	stored.ID = cur.ID
	stored.OrderNo = orderNo
	stored.CreatedAt = cur.CreatedAt // 创建时间与业务类型不可改
	stored.Kind = cur.Kind
	if cur.Kind != "" && o.Kind != "" && o.Kind != cur.Kind {
		return fmt.Errorf("store/mem: 订单类型不可变更（%s → %s）", cur.Kind, o.Kind)
	}
	stored.UpdatedAt = s.clock()
	stored.PaidAt = s.stampPtr(o.PaidAt)
	stored.ClosedAt = s.stampPtr(o.ClosedAt)
	// 状态机兜底：进入 paid 但调用方未给 paid_at 时补当前时间（对账与报表依赖该列）。
	if stored.Status == model.OrderStatusPaid && stored.PaidAt == nil {
		now := s.clock()
		stored.PaidAt = &now
	}

	// 维护 (provider, trade_no) 索引。
	oldKey, hadOld := orderTradeKey(cur.Provider, cur.ProviderTradeNo)
	if hadOld {
		if val, ok := s.orderByTrade[oldKey]; ok && val == cur.OrderNo {
			delete(s.orderByTrade, oldKey)
		}
	}
	s.orders[stored.OrderNo] = stored
	if hasTrade {
		s.orderByTrade[newTradeKey] = stored.OrderNo
	}
	return nil
}

// lookupOrderLocked 按 ID 优先、order_no 兜底定位订单。必须在持有写锁时调用。
func (s *Store) lookupOrderLocked(o *model.Order) (*model.Order, string) {
	if o.ID != 0 {
		for _, cur := range s.orders {
			if cur.ID == o.ID {
				return cur, cur.OrderNo
			}
		}
		return nil, ""
	}
	cur, ok := s.orders[o.OrderNo]
	if !ok {
		return nil, ""
	}
	return cur, cur.OrderNo
}

// List 分页查询订单：userID 为空表示全部；status 为空表示全部状态；排序 id DESC。
func (r *orderRepo) List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Order, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Order, 0, len(s.orders))
	for _, o := range s.orders {
		if userID != nil && o.UserID != *userID {
			continue
		}
		if status != "" && o.Status != status {
			continue
		}
		matched = append(matched, o)
	}
	sortByIDDesc(matched, func(o *model.Order) uint64 { return o.ID })

	total := int64(len(matched))
	limit, offset = normPage(limit, offset)
	rows := paginate(matched, limit, offset)
	out := make([]model.Order, len(rows))
	for i, o := range rows {
		out[i] = *cloneOrder(o)
	}
	return out, total, nil
}

// ListPendingBefore 列出创建时间不晚于 before 的未支付订单（主动查单/关单任务）。
// 条件与排序与 MySQL 一致：status IN (created,pending) AND created_at <= before，
// created_at ASC（先处理最老的）；默认 100 条、上限 500 条。
func (r *orderRepo) ListPendingBefore(ctx context.Context, before time.Time, limit int) ([]model.Order, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	cut := before.UTC()
	matched := make([]*model.Order, 0, 8)
	for _, o := range s.orders {
		if o.Status != model.OrderStatusCreated && o.Status != model.OrderStatusPending {
			continue
		}
		if o.CreatedAt.After(cut) {
			continue
		}
		matched = append(matched, o)
	}
	slices.SortStableFunc(matched, func(a, b *model.Order) int {
		switch {
		case a.CreatedAt.Before(b.CreatedAt):
			return -1
		case a.CreatedAt.After(b.CreatedAt):
			return 1
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})

	limit, _ = page(limit, 0, 100, 500)
	rows := paginate(matched, limit, 0)
	out := make([]model.Order, len(rows))
	for i, o := range rows {
		out[i] = *cloneOrder(o)
	}
	return out, nil
}

// orderTradeKey 生成 (provider, trade_no) 联合索引键；trade_no 为空表示不参与唯一约束。
func orderTradeKey(provider string, tradeNo *string) (string, bool) {
	if tradeNo == nil || *tradeNo == "" {
		return "", false
	}
	return provider + "\x00" + *tradeNo, true
}

// isOrderStatus 判断状态字符串是否在枚举内。
func isOrderStatus(status string) bool {
	_, ok := orderTransitions[status]
	return ok
}
