// Package affiliate 实现两级分销佣金（plan 9.3 / 决策 D-06）。
//
// 规则：
//  1. 订单进入 paid 后，为直接上级生成 level=1 佣金（默认 8%），为间接上级生成 level=2 佣金（默认 2%）；
//     比例来自 config.Affiliate.*RatioBps（基点，10000 = 100%），基数取订单实付 amount_micro。
//  2. 佣金一律 int64 微元、向下取整，进入 pending；冷却期（默认 7 天）后由 SettleDue 转 settled。
//  3. 反作弊：自返佣（inviter 指向自己）与同 IP 上下级（users.last_login_ip 相同）整单跳过并告警。
//  4. 幂等：依赖 commissions 的唯一键 (order_id, user_id, level)，Create 返回 model.ErrDuplicate 时静默跳过。
//
// 多实例：SettleDue 只做「读 pending → 逐条 UpdateState」，不承担选主；
// 单实例执行必须由调用方用 Redis 租约（如 SET NX PX + 续期）保证，避免多副本重复推进状态机。
package affiliate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

const (
	// bpsBase 基点基数：800 bps = 8%。
	bpsBase = 10000
	// defaultSettleLimit limit 未指定时的默认批量。
	defaultSettleLimit = 200
	// maxScanPages 单次 SettleDue 最多翻页数，防止 pending 堆积时无限扫描。
	maxScanPages = 10
)

// Service 分销佣金服务。构造后无内部可变状态，可并发调用。
type Service struct {
	cfg *config.Config
	st  store.Store
	log *slog.Logger
	// now 注入时钟，便于单测固定冷却期边界；生产为 time.Now().UTC。
	now func() time.Time
}

// New 构造分销服务。cfg 为 nil 时使用内置默认配置（8%/2%/7 天），log 为 nil 时用 slog.Default()。
func New(cfg *config.Config, st store.Store, log *slog.Logger) *Service {
	if cfg == nil {
		cfg = config.Default()
	}
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		cfg: cfg,
		st:  st,
		log: log,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// OnOrderPaid 在订单支付成功后生成两级佣金。
// 返回 error 只用于「读用户/写佣金」的基础设施失败；业务性跳过（无上级、自返佣、同 IP、重复回调）返回 nil。
func (s *Service) OnOrderPaid(ctx context.Context, order *model.Order) error {
	if order == nil {
		return fmt.Errorf("affiliate: 订单为空")
	}
	if order.Status != model.OrderStatusPaid {
		return nil // 只有已支付订单产生佣金
	}
	if order.UserID == 0 || order.ID == 0 {
		return fmt.Errorf("affiliate: 订单缺少内部 ID 或用户 ID（order_no=%q）", order.OrderNo)
	}
	if order.AmountMicro <= 0 {
		return nil // 实付为 0（全额优惠/赠送）不返佣
	}

	buyer, err := s.st.Users().GetByID(ctx, order.UserID)
	if err != nil {
		return fmt.Errorf("读取下单用户 %d 失败: %w", order.UserID, err)
	}
	if buyer.InviterID == nil || *buyer.InviterID == 0 {
		return nil // 无上级，正常结束
	}
	inviterID := *buyer.InviterID
	if inviterID == order.UserID || inviterID == buyer.ID {
		s.log.Warn("自返佣拦截：上级即下单人，跳过佣金生成",
			"order_no", order.OrderNo, "user_id", order.UserID)
		return nil
	}

	l1, err := s.st.Users().GetByID(ctx, inviterID)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			s.log.Warn("直接上级不存在，跳过佣金生成",
				"order_no", order.OrderNo, "inviter_id", inviterID)
			return nil
		}
		return fmt.Errorf("读取直接上级 %d 失败: %w", inviterID, err)
	}

	// 同 IP 上下级：下单人与直接上级最近登录 IP 相同，视为团伙刷返佣，整单跳过。
	if sameIP(buyer, l1) {
		s.log.Warn("同 IP 上下级拦截，跳过佣金生成",
			"order_no", order.OrderNo, "user_id", order.UserID,
			"inviter_id", l1.ID, "ip", buyer.LastLoginIP)
		return nil
	}

	if err := s.grant(ctx, order, l1.ID, 1, order.AmountMicro); err != nil {
		return err
	}

	// 二级：上级的上级。
	if l1.InviterID == nil || *l1.InviterID == 0 {
		return nil
	}
	l2ID := *l1.InviterID
	if l2ID == l1.ID || l2ID == buyer.ID || l2ID == order.UserID {
		return nil // 环路/自返佣，直接忽略二级
	}
	l2, err := s.st.Users().GetByID(ctx, l2ID)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			s.log.Warn("二级上级不存在，跳过二级佣金",
				"order_no", order.OrderNo, "level2_id", l2ID)
			return nil
		}
		return fmt.Errorf("读取二级上级 %d 失败: %w", l2ID, err)
	}
	if sameIP(buyer, l2) {
		s.log.Warn("同 IP 二级上下级拦截，跳过二级佣金",
			"order_no", order.OrderNo, "user_id", order.UserID,
			"level2_id", l2.ID, "ip", buyer.LastLoginIP)
		return nil
	}
	return s.grant(ctx, order, l2.ID, 2, order.AmountMicro)
}

// grant 按层级计算金额并写入 pending 佣金。
// 幂等由 commissions 表唯一键 (order_id, user_id, level) 兜底：重复回调时 Create 返回 ErrDuplicate。
func (s *Service) grant(ctx context.Context, order *model.Order, beneficiary uint64, level int, amountMicro int64) error {
	ratio := s.ratioBps(level)
	if ratio <= 0 {
		return nil
	}
	// 向下取整：佣金不得多于应给比例，避免向上取整造成超发。
	micro := amountMicro * int64(ratio) / bpsBase
	if micro <= 0 {
		s.log.Debug("佣金向下取整为 0，跳过",
			"order_no", order.OrderNo, "level", level, "amount_micro", amountMicro)
		return nil
	}

	c := &model.Commission{
		UserID:      beneficiary,
		FromUserID:  order.UserID,
		OrderID:     order.ID,
		Level:       level,
		AmountMicro: micro,
		State:       model.CommissionPending,
		CreatedAt:   s.now(),
	}
	if err := s.st.Commissions().Create(ctx, c); err != nil {
		if errors.Is(err, model.ErrDuplicate) {
			s.log.Debug("佣金已存在（重复回调），幂等跳过",
				"order_no", order.OrderNo, "user_id", beneficiary, "level", level)
			return nil
		}
		return fmt.Errorf("写入 %d 级佣金失败（order_no=%s）: %w", level, order.OrderNo, err)
	}
	s.log.Info("生成分销佣金",
		"order_no", order.OrderNo, "beneficiary", beneficiary, "from_user", order.UserID,
		"level", level, "amount_micro", micro, "ratio_bps", ratio)
	return nil
}

// SettleDue 把冷却期满的 pending 佣金转为 settled，返回本次结算条数。
//
// cutoff = now - SettleCoolingDays 天；只有 created_at 严格早于 cutoff 的才结算，
// 正好等于 cutoff 的条目留到下一轮，给退款套利留出完整冷却窗口。
// SettleCoolingDays <= 0 表示不设冷却（cutoff = now）。
func (s *Service) SettleDue(ctx context.Context, now time.Time, limit int) (int, error) {
	if s.st == nil {
		return 0, fmt.Errorf("affiliate: store 未初始化")
	}
	if limit <= 0 {
		limit = defaultSettleLimit
	}
	coolingDays := s.cfg.Affiliate.SettleCoolingDays
	cutoff := now
	if coolingDays > 0 {
		cutoff = now.AddDate(0, 0, -coolingDays)
	}

	settled, offset := 0, 0
	var firstErr error
	// 按最旧优先扫描（ListByState 约定按 id 升序，即按创建时间升序）：
	// 冷却期已满的条目集中在列表头部，通常第一页就能取满 limit。
	for page := 0; page < maxScanPages && settled < limit; page++ {
		batch, _, err := s.st.Commissions().ListByState(ctx, model.CommissionPending, limit, offset)
		if err != nil {
			return settled, fmt.Errorf("列出待结算佣金失败: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		offset += len(batch)

		for _, c := range batch {
			if !c.CreatedAt.Before(cutoff) {
				continue // 冷却期未满
			}
			if err := s.st.Commissions().UpdateState(ctx, c.ID, model.CommissionSettled, now); err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("结算佣金 %d 失败: %w", c.ID, err)
				}
				s.log.Error("结算佣金失败", "commission_id", c.ID, "err", err)
				continue
			}
			settled++
			if settled >= limit {
				break
			}
		}
		if len(batch) < limit {
			break // 已到末页
		}
	}
	if settled > 0 {
		s.log.Info("佣金结算完成", "settled", settled, "cutoff", cutoff, "cooling_days", coolingDays)
	}
	return settled, firstErr
}

// ratioBps 返回层级对应的返佣基点。
func (s *Service) ratioBps(level int) int32 {
	switch level {
	case 1:
		return s.cfg.Affiliate.Level1RatioBps
	case 2:
		return s.cfg.Affiliate.Level2RatioBps
	}
	return 0
}

// sameIP 判断下单人与上级是否为同一登录 IP（空 IP 不比较，避免误杀老数据）。
func sameIP(a, b *model.User) bool {
	if a == nil || b == nil {
		return false
	}
	ip := a.LastLoginIP
	return ip != "" && ip == b.LastLoginIP
}
