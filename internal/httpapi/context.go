package httpapi

import (
	"context"

	"github.com/gatehub/gatehub/internal/auth"
)

type ctxKey int

const (
	ctxRequestID ctxKey = iota
	ctxPrincipal
)

// contextWithRequestID 注入请求 ID。
func contextWithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxRequestID, id)
}

// RequestIDFrom 读取请求 ID。
func RequestIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxRequestID).(string); ok {
		return v
	}
	return ""
}

// contextWithPrincipal 注入鉴权主体。
func contextWithPrincipal(ctx context.Context, p *auth.Principal) context.Context {
	return context.WithValue(ctx, ctxPrincipal, p)
}

// PrincipalFrom 读取鉴权主体（未鉴权返回 nil）。
func PrincipalFrom(ctx context.Context) *auth.Principal {
	p, _ := ctx.Value(ctxPrincipal).(*auth.Principal)
	return p
}

// MustPrincipal 读取鉴权主体，缺失视为未授权（handler 内部使用）。
func MustPrincipal(ctx context.Context) (*auth.Principal, bool) {
	p := PrincipalFrom(ctx)
	if p == nil {
		return nil, false
	}
	return p, true
}
