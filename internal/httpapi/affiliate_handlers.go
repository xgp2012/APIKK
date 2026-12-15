package httpapi

// 分销与资金类用户端点：
//   GET /affiliate/summary、GET /affiliate/commissions、
//   GET|POST /withdrawals（POST 需 step-up）、GET|POST /invoices。
//
// 越权防护：佣金/提现/发票列表一律以 principal.User.ID 为过滤条件，不信任客户端参数。

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gatehub/gatehub/internal/model"
)

// withdrawRequest 提现申请入参。
type withdrawRequest struct {
	AmountYuan  yuanAmount      `json:"amount_yuan"`
	Amount      yuanAmount      `json:"amount"`
	Method      string          `json:"method"`
	AccountInfo json.RawMessage `json:"account_info"`
}

// invoiceRequest 发票申请入参。
type invoiceRequest struct {
	OrderIDs  []string `json:"order_ids"`
	TitleType string   `json:"title_type"`
	Title     string   `json:"title"`
	TaxNo     string   `json:"tax_no"`
	Email     string   `json:"email"`
}

// 发票金额门槛（plan 9.5：已支付订单合计 ≥ 100 元）。
const minInvoiceMicro int64 = 100 * microPerYuanUnit

// handleAffiliateSummary GET /api/v1/affiliate/summary
func (s *Server) handleAffiliateSummary(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	ctx := r.Context()
	settled, pending, err := s.Store.Commissions().SumByUser(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	invitees, err := s.Store.Users().CountByInviter(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	user, err := s.Store.Users().GetByID(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	occupied, err := s.withdrawOccupied(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	available := settled - occupied
	if available < 0 {
		available = 0
	}
	minWithdraw := int64(10 * microPerYuanUnit)
	l1, l2 := int32(800), int32(200)
	if s.Cfg != nil {
		if s.Cfg.Affiliate.MinWithdrawMicro > 0 {
			minWithdraw = s.Cfg.Affiliate.MinWithdrawMicro
		}
		if s.Cfg.Affiliate.Level1RatioBps > 0 {
			l1 = s.Cfg.Affiliate.Level1RatioBps
		}
		if s.Cfg.Affiliate.Level2RatioBps > 0 {
			l2 = s.Cfg.Affiliate.Level2RatioBps
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"invite_code":             user.InviteCode,
		"invitees":                invitees,
		"settled_micro":           settled,
		"pending_micro":           pending,
		"withdraw_occupied_micro": occupied,
		"withdrawable_micro":      available,
		"settled_yuan":            microToYuan(settled),
		"pending_yuan":            microToYuan(pending),
		"withdrawable_yuan":       microToYuan(available),
		"min_withdraw_micro":      minWithdraw,
		"level1_ratio":            float64(l1) / 10000,
		"level2_ratio":            float64(l2) / 10000,
		"cooling_days":            s.settleCoolingDays(),
	})
}

// handleAffiliateCommissions GET /api/v1/affiliate/commissions
func (s *Server) handleAffiliateCommissions(w http.ResponseWriter, r *http.Request) {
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
	list, total, err := s.Store.Commissions().ListByUser(r.Context(), p.User.ID, page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// handleListWithdrawals GET /api/v1/withdrawals
func (s *Server) handleListWithdrawals(w http.ResponseWriter, r *http.Request) {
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
	list, total, err := s.Store.Withdrawals().List(r.Context(), &p.User.ID, status, page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// handleCreateWithdrawal POST /api/v1/withdrawals（中间件已要求 step-up）
// 规则（plan 9.3 / D-06）：金额 ≥ 最低提现额、不超过「已结算佣金 − 在途提现」、收款信息必填。
func (s *Server) handleCreateWithdrawal(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req withdrawRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	rawAmount := string(req.AmountYuan)
	if strings.TrimSpace(rawAmount) == "" {
		rawAmount = string(req.Amount)
	}
	amountMicro, err := parseYuanMicro(rawAmount, s.microPerYuan())
	if err != nil {
		writeError(w, model.BadRequest("提现金额非法: "+err.Error()).WithParam("amount_yuan"))
		return
	}
	method := strings.ToLower(strings.TrimSpace(req.Method))
	if method == "" {
		method = "alipay"
	}
	account := strings.TrimSpace(string(req.AccountInfo))
	if account == "" || account == "null" {
		writeError(w, model.BadRequest("请提供收款账户信息").WithParam("account_info"))
		return
	}
	if len(account) > 2000 {
		writeError(w, model.BadRequest("收款账户信息过长").WithParam("account_info"))
		return
	}

	minWithdraw := int64(10 * microPerYuanUnit)
	if s.Cfg != nil && s.Cfg.Affiliate.MinWithdrawMicro > 0 {
		minWithdraw = s.Cfg.Affiliate.MinWithdrawMicro
	}
	if amountMicro < minWithdraw {
		writeError(w, model.BadRequest("单笔提现不得低于 "+microToYuan(minWithdraw)+" 元").WithParam("amount_yuan"))
		return
	}
	ctx := r.Context()
	settled, _, err := s.Store.Commissions().SumByUser(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	occupied, err := s.withdrawOccupied(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	available := settled - occupied
	if available < 0 {
		available = 0
	}
	if amountMicro > available {
		writeError(w, model.BadRequest("可提现佣金不足，当前可用 "+microToYuan(available)+" 元").WithParam("amount_yuan"))
		return
	}

	rec := &model.Withdrawal{
		UserID:      p.User.ID,
		AmountMicro: amountMicro,
		Method:      method,
		AccountInfo: account,
		Status:      model.WithdrawalApplied,
	}
	// 资金动作：审计先行（fail-closed）。
	if !s.mustAudit(w, r, "withdrawal.apply", "withdrawal:new", map[string]any{
		"amount_micro": amountMicro,
		"method":       method,
		"settled":      settled,
		"occupied":     occupied,
	}) {
		return
	}
	if err := s.Store.Withdrawals().Create(ctx, rec); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// settleCoolingDays 结算冷却天数（默认 7）。
func (s *Server) settleCoolingDays() int {
	if s.Cfg != nil && s.Cfg.Affiliate.SettleCoolingDays > 0 {
		return s.Cfg.Affiliate.SettleCoolingDays
	}
	return 7
}

// withdrawOccupied 统计用户在途提现（applied/approved/paid）占用的金额。
func (s *Server) withdrawOccupied(ctx context.Context, userID uint64) (int64, error) {
	list, _, err := s.Store.Withdrawals().List(ctx, &userID, "", 200, 0)
	if err != nil {
		return 0, err
	}
	var sum int64
	for _, w := range list {
		switch w.Status {
		case model.WithdrawalApplied, model.WithdrawalApproved, model.WithdrawalPaid:
			sum += w.AmountMicro
		}
	}
	return sum, nil
}

// handleListInvoices GET /api/v1/invoices
func (s *Server) handleListInvoices(w http.ResponseWriter, r *http.Request) {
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
	list, total, err := s.Store.Invoices().List(r.Context(), &p.User.ID, strings.ToLower(queryString(r, "status")), page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// handleCreateInvoice POST /api/v1/invoices
func (s *Server) handleCreateInvoice(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req invoiceRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if len(req.OrderIDs) == 0 {
		writeError(w, model.BadRequest("请选择需要开票的订单").WithParam("order_ids"))
		return
	}
	titleType := strings.ToLower(strings.TrimSpace(req.TitleType))
	if titleType != "personal" && titleType != "company" {
		writeError(w, model.BadRequest("title_type 仅支持 personal|company").WithParam("title_type"))
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		writeError(w, model.BadRequest("发票抬头不能为空").WithParam("title"))
		return
	}
	taxNo := strings.TrimSpace(req.TaxNo)
	if titleType == "company" && taxNo == "" {
		writeError(w, model.BadRequest("企业抬头必须提供税号").WithParam("tax_no"))
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" && p.User.Email != nil {
		email = strings.ToLower(*p.User.Email)
	}
	if err := validateEmailShape(email); err != nil {
		writeError(w, model.BadRequest("接收邮箱非法").WithParam("email"))
		return
	}

	// 校验每个订单：必须属于本人且已支付，避免拿别人订单开票（IDOR）。
	var amount int64
	seen := make(map[string]struct{}, len(req.OrderIDs))
	normalized := make([]string, 0, len(req.OrderIDs))
	for _, no := range req.OrderIDs {
		no = strings.TrimSpace(no)
		if no == "" {
			continue
		}
		if _, dup := seen[no]; dup {
			continue
		}
		seen[no] = struct{}{}
		o, err := s.loadOwnOrder(r.Context(), p, no)
		if err != nil {
			writeError(w, err)
			return
		}
		if o.Status != model.OrderStatusPaid {
			writeError(w, model.BadRequest("订单未支付，不能开票: "+no).WithParam("order_ids"))
			return
		}
		amount += o.AmountMicro
		normalized = append(normalized, no)
	}
	if len(normalized) == 0 {
		writeError(w, model.BadRequest("没有有效订单").WithParam("order_ids"))
		return
	}
	if amount < minInvoiceMicro {
		writeError(w, model.BadRequest("开票金额需满 100 元，当前合计 "+microToYuan(amount)+" 元").WithParam("order_ids"))
		return
	}
	inv := &model.Invoice{
		UserID:      p.User.ID,
		OrderIDs:    normalized,
		TitleType:   titleType,
		Title:       title,
		AmountMicro: amount,
		Email:       email,
		Status:      model.InvoiceApplied,
	}
	if taxNo != "" {
		inv.TaxNo = &taxNo
	}
	// 开票申请属财务动作：审计失败即拒绝（不可有「无痕开票」）。
	if !s.mustAudit(w, r, "invoice.apply", "invoice:new", map[string]any{
		"order_ids":    normalized,
		"amount_micro": amount,
		"title_type":   titleType,
		"title":        title,
	}) {
		return
	}
	if err := s.Store.Invoices().Create(r.Context(), inv); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, inv)
}
