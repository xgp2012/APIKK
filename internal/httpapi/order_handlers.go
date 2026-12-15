package httpapi

// 充值订单与卡密兑换：
//   GET|POST /orders、GET /orders/{no}、POST /orders/{no}/cancel、POST /redemptions/redeem。
//
// 设计要点：
//   - 金额一律微元；下单时按 settings 的赠送策略计算到账额度（calcCredit）；
//   - 易支付开启时返回 pay_url（跳转收银台），未开启时返回 provider=manual 与人工转账说明；
//   - 卡密只存哈希，兑换顺序为「先落 used（防重复）→ 再加额度」，加额度失败回滚卡密状态。

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// createOrderRequest 下单入参。
// amount_yuan 支持 JSON 数字或字符串；amount 为兼容字段。
type createOrderRequest struct {
	AmountYuan yuanAmount `json:"amount_yuan"`
	Amount     yuanAmount `json:"amount"`
	PayMethod  string     `json:"pay_method"`
	Kind       string     `json:"kind"`
}

// redeemRequest 卡密兑换入参。
type redeemRequest struct {
	Code string `json:"code"`
}

// manualInstructions 人工转账说明（settings 键 pay:manual 可覆盖）。
type manualInstructions struct {
	BankName    string `json:"bank_name"`
	AccountName string `json:"account_name"`
	AccountNo   string `json:"account_no"`
	Remark      string `json:"remark"`
}

// handleCreateOrder POST /api/v1/orders
func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req createOrderRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	rawAmount := string(req.AmountYuan)
	if strings.TrimSpace(rawAmount) == "" {
		rawAmount = string(req.Amount)
	}
	perYuan := s.microPerYuan()
	amountMicro, err := parseYuanMicro(rawAmount, perYuan)
	if err != nil {
		writeError(w, model.BadRequest("充值金额非法: "+err.Error()).WithParam("amount_yuan"))
		return
	}
	minMicro := int64(minRechargeYuan) * perYuan
	maxMicro := int64(maxRechargeYuan) * perYuan
	if amountMicro < minMicro || amountMicro > maxMicro {
		writeError(w, model.BadRequest("单笔充值金额需在 1–50000 元之间").WithParam("amount_yuan"))
		return
	}

	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = model.OrderKindRecharge
	}
	switch kind {
	case model.OrderKindRecharge, model.OrderKindInvoiceFee:
	default:
		writeError(w, model.BadRequest("kind 仅支持 recharge|invoice_fee").WithParam("kind"))
		return
	}
	method := strings.ToLower(strings.TrimSpace(req.PayMethod))
	if method == "" {
		method = "alipay"
	}

	ctx := r.Context()
	isFirst, err := s.isFirstCharge(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	policy := s.loadBonusPolicy(ctx)
	creditMicro := calcCreditWith(amountMicro, isFirst, policy)
	firstBonus, tierBonus := policy.normalized().bonusFor(amountMicro, isFirst)

	orderNo, err := newOrderNo(time.Now())
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}

	provider := model.PayProviderManual
	status := model.OrderStatusCreated
	var payURL string
	var manual *manualInstructions

	if s.epayEnabled() {
		url, err := s.buildPayURL(orderNo, amountMicro, method, s.orderSubject(kind, amountMicro))
		if err != nil {
			// 支付渠道配置错误属服务端问题：不下单（避免产生无法支付的订单）。
			writeError(w, model.NewError(http.StatusBadGateway, model.ErrUpstreamError,
				"支付渠道不可用，请稍后重试或使用人工转账").WithCause(err))
			return
		}
		provider = model.PayProviderEpay
		status = model.OrderStatusPending
		payURL = url
	} else {
		manual = s.manualInstructions(ctx)
	}

	o := &model.Order{
		OrderNo:     orderNo,
		UserID:      p.User.ID,
		Kind:        kind,
		AmountMicro: amountMicro,
		CreditMicro: creditMicro,
		PayMethod:   method,
		Provider:    provider,
		Status:      status,
		ClientIP:    ClientIP(r),
	}
	if err := s.Store.Orders().Create(ctx, o); err != nil {
		writeError(w, model.Internal(err))
		return
	}

	resp := map[string]any{
		"order":        o,
		"provider":     provider,
		"pay_url":      payURL,
		"credit_micro": creditMicro,
		"credit_yuan":  microToYuan(creditMicro),
		"bonus": map[string]any{
			"first_charge_micro": firstBonus,
			"tier_micro":         tierBonus,
			"is_first_charge":    isFirst,
		},
	}
	if manual != nil {
		resp["manual_instructions"] = manual
		resp["pay_url"] = ""
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleListOrders GET /api/v1/orders?status=&page=&page_size=
func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	status := strings.ToLower(queryString(r, "status"))
	if status != "" && !validOrderStatus(status) {
		writeError(w, model.BadRequest("status 取值非法").WithParam("status"))
		return
	}
	orders, total, err := s.Store.Orders().List(r.Context(), &p.User.ID, status, page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, orders, total)
}

// handleGetOrder GET /api/v1/orders/{no}
func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	o, err := s.loadOwnOrder(r.Context(), p, urlParam(r, "no"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

// handleCancelOrder POST /api/v1/orders/{no}/cancel（仅 created/pending）
func (s *Server) handleCancelOrder(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	o, err := s.loadOwnOrder(r.Context(), p, urlParam(r, "no"))
	if err != nil {
		writeError(w, err)
		return
	}
	if o.Status != model.OrderStatusCreated && o.Status != model.OrderStatusPending {
		writeError(w, model.Conflict("当前订单状态不可取消: "+o.Status))
		return
	}
	now := time.Now().UTC()
	o.Status = model.OrderStatusClosed
	o.ClosedAt = &now
	if err := s.Store.Orders().Update(r.Context(), o); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	s.auditSoft(r.Context(), r, "order.cancel", "order:"+o.OrderNo, map[string]any{
		"previous_status": model.OrderStatusPending,
	})
	writeJSON(w, http.StatusOK, o)
}

// handleRedeem POST /api/v1/redemptions/redeem
//
// 兑换流程（plan 9.2）：
//  1. 规范化卡密 → hashRedemptionCode 查库（不存在 → 404，避免枚举有效码）；
//  2. 状态/有效期校验（used/disabled/expired 分别给出明确原因）；
//  3. 先写审计（fail-closed），再置 used（防并发重复兑换），再加额度；
//  4. 加额度失败则把卡密回滚为 unused，避免「已消费但没到账」。
func (s *Server) handleRedeem(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req redeemRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	code := normalizeRedemptionCode(req.Code)
	if code == "" {
		writeError(w, model.BadRequest("卡密不能为空").WithParam("code"))
		return
	}
	ctx := r.Context()
	hash := hashRedemptionCode(s.keyPepper(), code)

	rec, err := s.Store.Redemptions().GetByCodeHash(ctx, hash)
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("卡密无效或不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	if rec == nil {
		writeError(w, model.NotFound("卡密无效或不存在"))
		return
	}
	now := time.Now().UTC()
	switch rec.Status {
	case model.RedemptionUnused:
	case model.RedemptionUsed:
		writeError(w, model.Conflict("卡密已被使用"))
		return
	case model.RedemptionDisabled:
		writeError(w, model.Forbidden("卡密已被禁用"))
		return
	case model.RedemptionExpired:
		writeError(w, model.BadRequest("卡密已过期"))
		return
	default:
		writeError(w, model.Conflict("卡密状态异常: "+rec.Status))
		return
	}
	if rec.ExpiresAt != nil && !now.Before(*rec.ExpiresAt) {
		writeError(w, model.BadRequest("卡密已过期"))
		return
	}
	if rec.CreditMicro <= 0 {
		writeError(w, model.Conflict("卡密面额异常，请联系客服"))
		return
	}

	// 同进程并发门闩：cache 自增标记「正在兑换」。跨实例的真正幂等依赖 store
	// 对 redemptions 的条件更新（UPDATE ... WHERE status='unused'），见报告中的阻塞点说明。
	lockKey := "redeem:lock:" + hash
	gateOn := false
	if s.Cache != nil {
		if n, cerr := s.Cache.Incr(ctx, lockKey, 1, 24*time.Hour); cerr == nil {
			if n > 1 {
				writeError(w, model.Conflict("卡密正在兑换或已被使用"))
				return
			}
			gateOn = true
		}
	}
	release := func() {
		if gateOn {
			s.Cache.Del(ctx, lockKey)
		}
	}

	// 审计先行：记录「某用户尝试兑换某卡密」的意图，失败则整笔拒绝（ADR-004）。
	if !s.mustAudit(w, r, "redemption.redeem", "redemption:"+rec.CodePrefix, map[string]any{
		"batch_no":     rec.BatchNo,
		"credit_micro": rec.CreditMicro,
		"user_id":      p.User.ID,
	}) {
		release()
		return
	}

	rec.Status = model.RedemptionUsed
	usedBy := p.User.ID
	rec.UsedBy = &usedBy
	rec.UsedAt = &now
	if err := s.Store.Redemptions().Update(ctx, rec); err != nil {
		release()
		writeError(w, model.Internal(err))
		return
	}
	balance, err := s.Store.Users().AddQuota(ctx, p.User.ID, rec.CreditMicro)
	if err != nil {
		// 补偿：卡密回滚为未使用，保证用户可重试。
		rec.Status = model.RedemptionUnused
		rec.UsedBy = nil
		rec.UsedAt = nil
		if rbErr := s.Store.Redemptions().Update(ctx, rec); rbErr != nil && s.Log != nil {
			s.Log.Error("卡密回滚失败，需人工对账",
				"redemption_prefix", rec.CodePrefix, "batch_no", rec.BatchNo, "err", rbErr.Error())
		}
		release()
		writeError(w, model.Internal(err))
		return
	}
	// quota_changes 流水：store.Store 契约当前未提供 QuotaChangeRepo（只有 Audits 等 14 个仓储），
	// 因此 v1 跳过写入并在审计明细中记录余额变动；待 store 增加 QuotaChanges() 后在此补写。
	s.auditSoft(ctx, r, "redemption.redeemed", "redemption:"+rec.CodePrefix, map[string]any{
		"credit_micro":  rec.CreditMicro,
		"balance_after": balance,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"code_prefix":   rec.CodePrefix,
		"batch_no":      rec.BatchNo,
		"credit_micro":  rec.CreditMicro,
		"credit_yuan":   microToYuan(rec.CreditMicro),
		"balance_micro": balance,
		"balance_yuan":  microToYuan(balance),
	})
}

// isFirstCharge 判断是否首充：历史「已支付」订单数为 0。
// 注意：pending/closed 订单不计入，避免用户取消后再下单丢失首充资格；
// 并发下单极端情况下可能同时判定为首充（赠送金额有上限，且由对账兜底）。
func (s *Server) isFirstCharge(ctx context.Context, userID uint64) (bool, error) {
	_, total, err := s.Store.Orders().List(ctx, &userID, model.OrderStatusPaid, 1, 0)
	if err != nil {
		return false, err
	}
	return total == 0, nil
}

// orderSubject 生成支付订单标题（易支付 name 字段）。
func (s *Server) orderSubject(kind string, amountMicro int64) string {
	title := "额度充值"
	if kind == model.OrderKindInvoiceFee {
		title = "发票工本费"
	}
	return title + "-" + microToYuan(amountMicro) + "元"
}

// manualInstructions 人工转账说明：优先读 settings 键 pay:manual（JSON），否则给占位。
func (s *Server) manualInstructions(ctx context.Context) *manualInstructions {
	out := &manualInstructions{
		BankName:    "（未配置）请在后台设置 pay:manual",
		AccountName: "GateHub",
		AccountNo:   "0000 0000 0000 0000",
		Remark:      "转账备注请填写订单号；到账后由管理员手动入账（1 个工作日内）",
	}
	if s.Store == nil {
		return out
	}
	raw, err := s.Store.Settings().Get(ctx, "pay:manual")
	if err != nil || strings.TrimSpace(raw) == "" {
		return out
	}
	parsed := &manualInstructions{}
	if err := jsonUnmarshalText(raw, parsed); err != nil {
		return out
	}
	if parsed.BankName == "" && parsed.AccountNo == "" {
		return out
	}
	if parsed.Remark == "" {
		parsed.Remark = out.Remark
	}
	return parsed
}

// validOrderStatus 校验订单状态取值。
func validOrderStatus(s string) bool {
	switch s {
	case model.OrderStatusCreated, model.OrderStatusPending, model.OrderStatusPaid,
		model.OrderStatusClosed, model.OrderStatusRefunded, model.OrderStatusFailed:
		return true
	}
	return false
}
