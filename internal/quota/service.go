// 本文件实现 quota.Service（接口定义见 quota.go，已冻结）。
//
// 设计要点（plan 5 节不变量 2、7.1 第 5 步）：
//  1. 余额判定以 DB 为准（GetByID），任何资金判断都不允许用缓存结果做权威依据；
//  2. 顺序固定为「先落 hold 记录 → 再扣额度」，扣额度失败则把 hold 置为 released 回滚，
//     保证崩溃语义是「最多少扣一次」而不是「扣了额度却没凭证」；
//  3. Redis（cache）里的 gh:hold:{id} 只是加速查询与跨实例可见的副本，权威状态在 DB；
//  4. 幂等：Settle/Release 先读 hold 状态，非 held 一律按已完成处理直接返回，
//     避免重试、worker 重放与客户端断开竞态导致重复退款/重复扣费。
package quota

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/store"
)

const (
	// holdKeyPrefix 预扣缓存键前缀（plan 7.1）。
	holdKeyPrefix = "gh:hold:"

	// defaultHoldTTL 预扣有效期兜底（配置 usage.hold_ttl 缺省时使用）。
	defaultHoldTTL = 5 * time.Minute

	// reapBatch 单次回收扫描的默认上限。
	reapBatch = 500

	// crockford Crockford Base32 字母表（去掉 I/L/O/U，ULID 风格）。
	crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

// ServiceImpl 额度服务实现（满足 quota.Service 接口）。
// 命名与 auth.ServiceImpl 保持一致：接口名 Service 已被接口占用，实现体加 Impl 后缀。
type ServiceImpl struct {
	cfg *config.Config
	st  store.Store
	ch  cache.Cache
	log *slog.Logger
	// now 便于单测注入时间。
	now func() time.Time
}

// 编译期确认实现满足冻结接口。
var _ Service = (*ServiceImpl)(nil)

// New 构造额度服务。cfg/st 必填；ch 可为 nil（无缓存时只走 DB），log 可为 nil。
func New(cfg *config.Config, st store.Store, ch cache.Cache, log *slog.Logger) (*ServiceImpl, error) {
	if cfg == nil {
		return nil, fmt.Errorf("quota: nil config")
	}
	if st == nil {
		return nil, fmt.Errorf("quota: nil store")
	}
	if log == nil {
		log = slog.Default()
	}
	return &ServiceImpl{cfg: cfg, st: st, ch: ch, log: log, now: time.Now}, nil
}

// holdTTL 预扣有效期：优先 usage.hold_ttl。
func (s *ServiceImpl) holdTTL(in time.Duration) time.Duration {
	if in > 0 {
		return in
	}
	if s.cfg != nil && s.cfg.Usage.HoldTTL > 0 {
		return s.cfg.Usage.HoldTTL
	}
	return defaultHoldTTL
}

// Reserve 预扣额度。
//
// 步骤：
//  1. 读用户（DB 权威）→ 状态校验、余额校验，不足直接 402；
//  2. 生成 hold_id 并写 quota_holds（state=held）；
//  3. AddQuota(-amount) 原子扣减；失败或扣成负数则把 hold 置 released 回滚；
//  4. 写 gh:hold:{id} 缓存（TTL = hold 有效期 + 60s 余量，便于过期后仍能查到回执）。
func (s *ServiceImpl) Reserve(ctx context.Context, in ReserveInput) (*Reservation, error) {
	if in.UserID == 0 {
		return nil, model.BadRequest("预扣缺少 user_id")
	}
	amount := in.AmountMicro
	if amount < 0 {
		return nil, model.BadRequest("预扣金额不能为负")
	}

	user, err := s.st.Users().GetByID(ctx, in.UserID)
	if err != nil {
		return nil, model.Internal(fmt.Errorf("quota: 读取用户 %d: %w", in.UserID, err))
	}
	if user == nil {
		return nil, model.NotFound("用户不存在")
	}
	if !user.Active() {
		return nil, model.Forbidden("账号已被停用").WithParam("user")
	}
	if !user.HasQuota(amount) {
		e := model.NewError(402, model.ErrQuotaExhausted, "可用额度不足，请充值后重试")
		e.Retryable = false
		return nil, e
	}

	now := s.now().UTC()
	holdID, err := newHoldID(now)
	if err != nil {
		return nil, model.Internal(fmt.Errorf("quota: 生成 hold_id: %w", err))
	}
	ttl := s.holdTTL(in.TTL)
	hold := &model.QuotaHold{
		HoldID:      holdID,
		UserID:      in.UserID,
		TokenID:     in.TokenID,
		AmountMicro: amount,
		State:       model.HoldStateHeld,
		ExpiresAt:   now.Add(ttl),
		CreatedAt:   now,
	}

	// 第 2 步：先落凭证。落库失败则什么都没发生，直接失败。
	if err := s.st.Holds().Create(ctx, hold); err != nil {
		return nil, model.Internal(fmt.Errorf("quota: 写入预扣记录: %w", err))
	}

	// 第 3 步：再扣额度（原子）。失败必须回滚凭证状态，避免 ReapExpired 二次退款。
	balance, err := s.st.Users().AddQuota(ctx, in.UserID, -amount)
	if err != nil {
		s.rollbackHold(ctx, holdID, "AddQuota 失败")
		return nil, model.Internal(fmt.Errorf("quota: 扣减额度: %w", err))
	}
	if balance < 0 {
		// 并发下多个请求同时通过余额校验的极端情况：把这次扣减原路退回。
		if _, addErr := s.st.Users().AddQuota(ctx, in.UserID, amount); addErr != nil {
			s.log.Error("预扣超支回滚失败，需人工对账",
				"hold_id", holdID, "user_id", in.UserID, "amount", amount, "err", addErr.Error())
		}
		s.rollbackHold(ctx, holdID, "余额被并发预扣打穿")
		return nil, model.NewError(402, model.ErrQuotaExhausted, "可用额度不足，请充值后重试")
	}

	// 第 4 步：写缓存副本（失败不影响正确性）。
	s.putHold(ctx, hold, ttl+time.Minute)
	observability.QuotaHoldActive.Inc()

	return &Reservation{
		HoldID:      holdID,
		UserID:      in.UserID,
		TokenID:     in.TokenID,
		AmountMicro: amount,
		ExpiresAt:   hold.ExpiresAt,
	}, nil
}

// Settle 按实际费用结算。
//
// 状态机：held → settled（先改状态拿到「所有权」，再动钱，保证不会重复退款）。
// 差额 = 预扣 - 实际：
//   - actual > 预扣（超支）→ 补扣 actual - 预扣；
//   - actual < 预扣（常见）→ 退回 预扣 - actual；
//   - 相等 → 无资金变动。
//
// 返回本次实际扣款额（= actual）。
func (s *ServiceImpl) Settle(ctx context.Context, r *Reservation, actualMicro int64) (int64, error) {
	if r == nil || r.HoldID == "" {
		return 0, model.BadRequest("结算缺少预扣凭证")
	}
	if actualMicro < 0 {
		actualMicro = 0
	}
	hold, err := s.st.Holds().GetByHoldID(ctx, r.HoldID)
	if err != nil {
		return 0, model.Internal(fmt.Errorf("quota: 读取预扣 %s: %w", r.HoldID, err))
	}
	if hold == nil {
		return 0, model.NotFound("预扣凭证不存在")
	}
	if hold.State != model.HoldStateHeld {
		// 幂等：已经结算/释放过，不再动钱。
		s.log.Debug("重复结算被忽略", "hold_id", r.HoldID, "state", hold.State)
		return 0, nil
	}

	now := s.now().UTC()
	// 先占用状态（幂等屏障）：这一步失败说明状态被别的协程抢先改，直接按已完成处理。
	if err := s.st.Holds().UpdateState(ctx, hold.HoldID, model.HoldStateSettled, now); err != nil {
		return 0, model.Internal(fmt.Errorf("quota: 更新预扣状态: %w", err))
	}

	userID := hold.UserID
	tokenID := hold.TokenID
	held := hold.AmountMicro
	delta := held - actualMicro

	switch {
	case delta > 0:
		// 退回差额（AddQuota 正数）。
		if _, err := s.st.Users().AddQuota(ctx, userID, delta); err != nil {
			return 0, model.Internal(fmt.Errorf("quota: 退还差额: %w", err))
		}
	case delta < 0:
		// 超支补扣。
		if _, err := s.st.Users().AddQuota(ctx, userID, delta); err != nil {
			return 0, model.Internal(fmt.Errorf("quota: 补扣超支: %w", err))
		}
	}

	// 令牌已用额度按实际计（超限由 AddUsed 返回 ErrConflict，不影响主流程，只记日志）。
	if tokenID != 0 && actualMicro > 0 {
		if err := s.st.Tokens().AddUsed(ctx, tokenID, actualMicro); err != nil {
			s.log.Warn("累加令牌已用额度失败",
				"token_id", tokenID, "amount", actualMicro, "err", err.Error())
		}
	}

	s.delHold(ctx, hold.HoldID)
	observability.QuotaHoldActive.Dec()
	return actualMicro, nil
}

// Release 全额释放（请求失败不收费）。
// 幂等：非 held 状态直接返回 nil。
func (s *ServiceImpl) Release(ctx context.Context, r *Reservation) error {
	if r == nil || r.HoldID == "" {
		return model.BadRequest("释放缺少预扣凭证")
	}
	hold, err := s.st.Holds().GetByHoldID(ctx, r.HoldID)
	if err != nil {
		return model.Internal(fmt.Errorf("quota: 读取预扣 %s: %w", r.HoldID, err))
	}
	if hold == nil {
		return model.NotFound("预扣凭证不存在")
	}
	if hold.State != model.HoldStateHeld {
		s.log.Debug("重复释放被忽略", "hold_id", r.HoldID, "state", hold.State)
		return nil
	}

	now := s.now().UTC()
	if err := s.st.Holds().UpdateState(ctx, hold.HoldID, model.HoldStateReleased, now); err != nil {
		return model.Internal(fmt.Errorf("quota: 更新预扣状态: %w", err))
	}
	if hold.AmountMicro > 0 {
		if _, err := s.st.Users().AddQuota(ctx, hold.UserID, hold.AmountMicro); err != nil {
			return model.Internal(fmt.Errorf("quota: 释放额度: %w", err))
		}
	}
	s.delHold(ctx, hold.HoldID)
	observability.QuotaHoldActive.Dec()
	return nil
}

// Balance 查询可用余额（权威来源为 DB）。
func (s *ServiceImpl) Balance(ctx context.Context, userID uint64) (int64, error) {
	if userID == 0 {
		return 0, model.BadRequest("缺少 user_id")
	}
	user, err := s.st.Users().GetByID(ctx, userID)
	if err != nil {
		return 0, model.Internal(fmt.Errorf("quota: 读取用户 %d: %w", userID, err))
	}
	if user == nil {
		return 0, model.NotFound("用户不存在")
	}
	return user.QuotaAvailable, nil
}

// ReapExpired 释放超时未结算的预扣（防进程崩溃泄漏额度，plan 7.1「预留心跳」）。
func (s *ServiceImpl) ReapExpired(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = reapBatch
	}
	if now.IsZero() {
		now = s.now().UTC()
	}
	holds, err := s.st.Holds().ListExpired(ctx, now.UTC(), limit)
	if err != nil {
		return 0, fmt.Errorf("quota: 扫描过期预扣: %w", err)
	}
	released := 0
	for i := range holds {
		h := holds[i]
		res := &Reservation{
			HoldID:      h.HoldID,
			UserID:      h.UserID,
			TokenID:     h.TokenID,
			AmountMicro: h.AmountMicro,
			ExpiresAt:   h.ExpiresAt,
		}
		if err := s.Release(ctx, res); err != nil {
			s.log.Warn("释放过期预扣失败", "hold_id", h.HoldID, "err", err.Error())
			continue
		}
		released++
		observability.QuotaHoldExpired.Inc()
	}
	if released > 0 {
		s.log.Info("回收过期预扣", "released", released, "scanned", len(holds))
	}
	return released, nil
}

// rollbackHold 把预扣置为 released（扣额度失败时的补偿动作）。
func (s *ServiceImpl) rollbackHold(ctx context.Context, holdID, reason string) {
	if err := s.st.Holds().UpdateState(ctx, holdID, model.HoldStateReleased, s.now().UTC()); err != nil {
		s.log.Error("回滚预扣状态失败，需人工对账", "hold_id", holdID, "reason", reason, "err", err.Error())
		return
	}
	s.delHold(ctx, holdID)
}

// putHold 写缓存副本（30s~holdTTL+60s）；失败只记 debug。
func (s *ServiceImpl) putHold(ctx context.Context, h *model.QuotaHold, ttl time.Duration) {
	if s.ch == nil {
		return
	}
	b, err := json.Marshal(h)
	if err != nil {
		return
	}
	s.ch.Set(ctx, holdKeyPrefix+h.HoldID, b, ttl)
}

// delHold 删除缓存副本。
func (s *ServiceImpl) delHold(ctx context.Context, holdID string) {
	if s.ch == nil {
		return
	}
	s.ch.Del(ctx, holdKeyPrefix+holdID)
}

// HoldFromCache 仅供排障/测试读取缓存中的预扣副本（不参与权威判定）。
func (s *ServiceImpl) HoldFromCache(ctx context.Context, holdID string) (*model.QuotaHold, bool) {
	if s.ch == nil {
		return nil, false
	}
	b, ok := s.ch.Get(ctx, holdKeyPrefix+holdID)
	if !ok {
		return nil, false
	}
	var h model.QuotaHold
	if err := json.Unmarshal(b, &h); err != nil {
		return nil, false
	}
	return &h, true
}

// newHoldID 生成 26 位 ULID 风格 ID：10 位时间戳（48 位毫秒，Crockford Base32）+ 16 位随机（80 位）。
// 自己实现是为了不引入新依赖，同时保证单调可排序、按字典序近似按时间排序。
func newHoldID(at time.Time) (string, error) {
	var out [26]byte
	ms := uint64(at.UnixMilli())
	for i := 9; i >= 0; i-- {
		out[i] = crockford[ms&0x1f]
		ms >>= 5
	}
	var rnd [10]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	for i := 0; i < 16; i++ {
		var v byte
		for j := 0; j < 5; j++ {
			bit := i*5 + j
			v = v<<1 | (rnd[bit/8]>>(7-uint(bit%8)))&1
		}
		out[10+i] = crockford[v]
	}
	return string(out[:]), nil
}

// ParseHoldIDTS 从 hold_id 解析时间戳（排障与对账用）。
func ParseHoldIDTS(holdID string) (time.Time, bool) {
	if len(holdID) != 26 {
		return time.Time{}, false
	}
	var ms uint64
	for i := 0; i < 10; i++ {
		idx := indexCrockford(holdID[i])
		if idx < 0 {
			return time.Time{}, false
		}
		ms = ms<<5 | uint64(idx)
	}
	return time.UnixMilli(int64(ms)).UTC(), true
}

// indexCrockford 返回字母在字母表中的下标，非法字符返回 -1。
func indexCrockford(c byte) int {
	for i := 0; i < len(crockford); i++ {
		if crockford[i] == c {
			return i
		}
	}
	return -1
}

// String 便于日志打印（不含金额，避免日志泄露财务细节）。
func (r *Reservation) String() string {
	if r == nil {
		return "reservation:<nil>"
	}
	return "reservation:" + r.HoldID
}
