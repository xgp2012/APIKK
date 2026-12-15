// Package quota 实现「预扣 → 结算/释放」的额度管理。
// 硬约束（plan 5 节不变量 2）：任何代码不得直接 UPDATE 用户余额，只能经本包两条路径。
package quota

import (
	"context"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// Reservation 预扣凭证。
type Reservation struct {
	HoldID      string
	UserID      uint64
	TokenID     uint64
	AmountMicro int64
	ExpiresAt   time.Time
	// Degraded 标记本次预扣发生在 Redis 降级态（只做上限校验，事后结算）。
	Degraded bool
}

// ReserveInput 预扣入参。
type ReserveInput struct {
	UserID      uint64
	TokenID     uint64
	AmountMicro int64
	TTL         time.Duration
}

// Service 额度服务。
type Service interface {
	// Reserve 预扣额度。余额不足返回 402 QuotaExhausted。
	Reserve(ctx context.Context, in ReserveInput) (*Reservation, error)
	// Settle 按实际费用结算，退还差额；超出预扣部分补扣。返回实际扣款额。
	Settle(ctx context.Context, r *Reservation, actualMicro int64) (int64, error)
	// Release 全额释放（请求失败不收费）。
	Release(ctx context.Context, r *Reservation) error
	// Balance 查询可用余额（权威来源为 DB）。
	Balance(ctx context.Context, userID uint64) (int64, error)
	// ReapExpired 释放超时未结算的预扣（worker 定时任务）。
	ReapExpired(ctx context.Context, now time.Time, limit int) (int, error)
}

// 确保 model 包被引用（预扣状态常量与实体在 model 中定义）。
var (
	_ = model.HoldStateHeld
	_ = model.HoldStateSettled
	_ = model.HoldStateReleased
)
