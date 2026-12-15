package httpapi

// 通知与支付回调。
//
// POST /pay/epay/notify 是唯一开放写入口，必须满足（plan 9.1 / 14.1）：
//   验签 → pid → trade_status → 金额与订单一分不差 → 幂等入账 → 原始报文留档 → 纯文本 success。
// 任何校验失败都返回纯文本 fail（易支付会重试），并落审计与订单 failed 状态便于排查。

import (
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/payment"
)

// notifyRequest 通知已读入参。
type notifyReadRequest struct {
	IDs []uint64 `json:"ids"`
	All bool     `json:"all"`
}

// writePlain 输出纯文本（易支付协议要求响应体就是 "success"/"fail"）。
func writePlain(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// handleEpayNotify POST /api/v1/pay/epay/notify
func (s *Server) handleEpayNotify(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writePlain(w, http.StatusServiceUnavailable, "fail")
		return
	}
	form, err := collectForm(r)
	if err != nil {
		writePlain(w, http.StatusBadRequest, "fail")
		return
	}
	res, err := s.verifyEpayNotify(form)
	if err != nil {
		// 验签/金额换算失败：留档 + 审计（actor 为系统），回 fail 让上游重试但不入账。
		if s.Log != nil {
			s.Log.Warn("epay notify rejected", "err", err.Error(), "client_ip", ClientIP(r))
		}
		s.auditSoft(r.Context(), r, "pay.notify_rejected", "epay:"+form["out_trade_no"], map[string]any{
			"reason": err.Error(),
			"money":  form["money"],
		})
		status := http.StatusBadRequest
		if ge := model.AsError(err); ge.HTTPStatus >= 500 {
			status = http.StatusBadGateway
		}
		writePlain(w, status, "fail")
		return
	}
	if !res.SignVerified || res.TradeStatus != payment.TradeSuccess {
		writePlain(w, http.StatusBadRequest, "fail")
		return
	}

	ctx := r.Context()
	order, err := s.Store.Orders().GetByOrderNo(ctx, res.OrderNo)
	if err != nil || order == nil {
		writePlain(w, http.StatusNotFound, "fail")
		return
	}

	// 幂等：已入账订单直接 success（易支付会重复通知，最多 10 次）。
	if order.Status == model.OrderStatusPaid {
		writePlain(w, http.StatusOK, "success")
		return
	}
	if order.Status == model.OrderStatusRefunded {
		// 已退款订单再收到成功回调属异常，记审计（不重复入账）。
		s.auditSoft(ctx, r, "pay.notify_after_refund", "order:"+order.OrderNo, map[string]any{
			"trade_no": res.ProviderTradeNo,
			"money":    res.MoneyMicro,
		})
		writePlain(w, http.StatusOK, "success")
		return
	}

	// 金额严格比对（微元整数，杜绝分/元换算误差导致的少收）。
	if order.AmountMicro != res.MoneyMicro {
		order.Status = model.OrderStatusFailed
		rawText := formRawText(form)
		order.RawNotify = &rawText
		if uerr := s.Store.Orders().Update(ctx, order); uerr != nil && s.Log != nil {
			s.Log.Error("标记订单金额异常失败", "order_no", order.OrderNo, "err", uerr.Error())
		}
		s.auditSoft(ctx, r, "pay.amount_mismatch", "order:"+order.OrderNo, map[string]any{
			"expected_micro": order.AmountMicro,
			"notified_micro": res.MoneyMicro,
			"trade_no":       res.ProviderTradeNo,
		})
		writePlain(w, http.StatusBadRequest, "fail")
		return
	}

	// 同一上游交易号不得对应多个本站订单（唯一索引 uk_orders_provider_trade 的显式前置校验）。
	if res.ProviderTradeNo != "" {
		if other, gerr := s.Store.Orders().GetByProviderTradeNo(ctx, model.PayProviderEpay, res.ProviderTradeNo); gerr == nil && other != nil && other.OrderNo != order.OrderNo {
			s.auditSoft(ctx, r, "pay.trade_no_reused", "order:"+order.OrderNo, map[string]any{
				"trade_no":    res.ProviderTradeNo,
				"other_order": other.OrderNo,
			})
			writePlain(w, http.StatusConflict, "fail")
			return
		}
	}

	now := time.Now().UTC()
	tradeNo := res.ProviderTradeNo
	rawText := formRawText(form)
	order.Status = model.OrderStatusPaid
	order.PaidAt = &now
	order.ProviderTradeNo = &tradeNo
	order.RawNotify = &rawText
	// 状态机 created/pending(/closed 补单) → paid；这里先落状态作为幂等门闩。
	if err := s.Store.Orders().Update(ctx, order); err != nil {
		if s.Log != nil {
			s.Log.Error("订单置 paid 失败", "order_no", order.OrderNo, "err", err.Error())
		}
		writePlain(w, http.StatusInternalServerError, "fail")
		return
	}

	// 加额度（唯一合法入口：store.Users().AddQuota）。失败回滚状态为 pending 让上游重试。
	balance, err := s.Store.Users().AddQuota(ctx, order.UserID, order.CreditMicro)
	if err != nil {
		order.Status = model.OrderStatusPending
		order.PaidAt = nil
		if rerr := s.Store.Orders().Update(ctx, order); rerr != nil && s.Log != nil {
			s.Log.Error("订单状态回滚失败，需人工对账", "order_no", order.OrderNo, "err", rerr.Error())
		}
		if s.Log != nil {
			s.Log.Error("入账失败", "order_no", order.OrderNo, "err", err.Error())
		}
		writePlain(w, http.StatusInternalServerError, "fail")
		return
	}

	// 分销佣金：失败不阻断入账（佣金可由 worker 重算/人工补），但要留痕。
	if aff, aerr := s.affiliateService(); aerr == nil && aff != nil {
		if cerr := aff.OnOrderPaid(ctx, order); cerr != nil && s.Log != nil {
			s.Log.Error("分销佣金计算失败（订单已入账）",
				"order_no", order.OrderNo, "err", cerr.Error())
		}
	} else if aerr != nil && s.Log != nil {
		s.Log.Warn("分销服务不可用，跳过佣金计算", "order_no", order.OrderNo, "err", aerr.Error())
	}

	s.auditSoft(ctx, r, "pay.order_paid", "order:"+order.OrderNo, map[string]any{
		"trade_no":      res.ProviderTradeNo,
		"money_micro":   res.MoneyMicro,
		"credit_micro":  order.CreditMicro,
		"balance_after": balance,
		"pay_type":      res.PayType,
	})
	if s.Log != nil {
		s.Log.Info("充值入账成功",
			"order_no", order.OrderNo, "user_id", order.UserID,
			"amount_micro", order.AmountMicro, "credit_micro", order.CreditMicro)
	}
	writePlain(w, http.StatusOK, "success")
}

// handleListNotifications GET /api/v1/notifications
// 说明：store.Store 契约目前未提供 NotificationRepo（见 internal/store/store.go），
// v1 因此只返回「站点公告」（settings site:announcement），并按未读状态标记；
// 待 store 增加 Notifications() 后在此接入分页查询。
func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	items := make([]map[string]any, 0, 1)
	if raw, err := s.Store.Settings().Get(r.Context(), "site:announcement"); err == nil {
		body := strings.TrimSpace(raw)
		// settings.v 可能是 JSON 字符串，解出可读文本。
		var text string
		if err := jsonUnmarshalText(body, &text); err == nil {
			body = strings.TrimSpace(text)
		}
		if body != "" {
			items = append(items, map[string]any{
				"id":         "announcement",
				"channel":    "inbox",
				"title":      "站点公告",
				"body":       body,
				"read_at":    nil,
				"created_at": nil,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data":   items,
		"total":  len(items),
		"unread": len(items),
		"note":   "站内信持久化依赖 store.NotificationRepo（契约暂未提供），当前仅返回站点公告",
	})
}

// handleReadNotifications POST /api/v1/notifications/read
// 幂等：当前仅接受 ids/all，返回 204；持久化待 NotificationRepo 就绪后接入。
func (s *Server) handleReadNotifications(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	if _, ok := MustPrincipal(r.Context()); !ok {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req notifyReadRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if !req.All && len(req.IDs) == 0 {
		writeError(w, model.BadRequest("需提供 ids 或 all=true"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
