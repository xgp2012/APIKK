package model

import (
	"errors"
	"fmt"
)

// ErrorCode 网关对外错误码（同时用于 X-GateHub-Error-Code 响应头）。
type ErrorCode string

const (
	ErrInvalidRequest     ErrorCode = "invalid_request"
	ErrUnauthorized       ErrorCode = "unauthorized"
	ErrForbidden          ErrorCode = "forbidden"
	ErrNotFound           ErrorCode = "not_found"
	ErrConflict           ErrorCode = "conflict"
	ErrQuotaExhausted     ErrorCode = "quota_exhausted"
	ErrRateLimited        ErrorCode = "rate_limited"
	ErrModelNotAllowed    ErrorCode = "model_not_allowed"
	ErrNoAvailableChannel ErrorCode = "no_available_channel"
	ErrUpstreamError      ErrorCode = "upstream_error"
	ErrUpstreamTimeout    ErrorCode = "upstream_timeout"
	ErrUpstreamAuth       ErrorCode = "upstream_auth"
	ErrUpstreamRateLimit  ErrorCode = "upstream_rate_limited"
	ErrInternal           ErrorCode = "internal_error"
	ErrServiceUnavailable ErrorCode = "service_unavailable"
	ErrTokenExpired       ErrorCode = "token_expired"
	ErrTokenDisabled      ErrorCode = "token_disabled"
	ErrIPNotAllowed       ErrorCode = "ip_not_allowed"
	ErrPaymentVerify      ErrorCode = "payment_verify_failed"
	ErrDegraded           ErrorCode = "degraded"
)

// GatewayError 统一错误体。对外输出 OpenAI 风格错误 JSON，同时保留内部诊断信息。
type GatewayError struct {
	HTTPStatus  int       `json:"-"`
	Code        ErrorCode `json:"code"`
	Type        string    `json:"type"`
	Message     string    `json:"message"`
	Param       string    `json:"param,omitempty"`
	Retryable   bool      `json:"-"`
	UpstreamRaw []byte    `json:"-"`
	ChannelID   uint64    `json:"-"`
	Cause       error     `json:"-"`
}

// Error 实现 error 接口。
func (e *GatewayError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s (%v)", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap 支持 errors.Is/As。
func (e *GatewayError) Unwrap() error { return e.Cause }

// NewError 构造错误。
func NewError(status int, code ErrorCode, msg string) *GatewayError {
	return &GatewayError{HTTPStatus: status, Code: code, Message: msg, Type: openAITypeOf(status)}
}

// WithCause 附加底层原因。
func (e *GatewayError) WithCause(err error) *GatewayError {
	e.Cause = err
	return e
}

// WithParam 附加参数名。
func (e *GatewayError) WithParam(p string) *GatewayError {
	e.Param = p
	return e
}

func openAITypeOf(status int) string {
	switch {
	case status == 400:
		return "invalid_request_error"
	case status == 401:
		return "authentication_error"
	case status == 402:
		return "insufficient_quota"
	case status == 403:
		return "permission_error"
	case status == 404:
		return "not_found_error"
	case status == 409:
		return "conflict_error"
	case status == 429:
		return "rate_limit_error"
	case status >= 500:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

// AsError 将任意 error 归一为 *GatewayError。
func AsError(err error) *GatewayError {
	if err == nil {
		return nil
	}
	var ge *GatewayError
	if errors.As(err, &ge) {
		return ge
	}
	return &GatewayError{
		HTTPStatus: 500,
		Code:       ErrInternal,
		Type:       "api_error",
		Message:    "internal error",
		Cause:      err,
	}
}

// 常见错误的快捷构造。

// BadRequest 400。
func BadRequest(msg string) *GatewayError {
	return NewError(400, ErrInvalidRequest, msg)
}

// Unauthorized 401。
func Unauthorized(msg string) *GatewayError {
	return NewError(401, ErrUnauthorized, msg)
}

// Forbidden 403。
func Forbidden(msg string) *GatewayError {
	return NewError(403, ErrForbidden, msg)
}

// NotFound 404。
func NotFound(msg string) *GatewayError {
	return NewError(404, ErrNotFound, msg)
}

// Conflict 409。
func Conflict(msg string) *GatewayError {
	return NewError(409, ErrConflict, msg)
}

// TooManyRequests 429（可重试）。
func TooManyRequests(code ErrorCode, msg string) *GatewayError {
	e := NewError(429, code, msg)
	e.Retryable = true
	return e
}

// Internal 500。
func Internal(err error) *GatewayError {
	e := NewError(500, ErrInternal, "internal error")
	e.Cause = err
	return e
}

// Upstream 上游错误透传。
func Upstream(status int, code ErrorCode, msg string) *GatewayError {
	e := NewError(status, code, msg)
	e.Retryable = status == 429 || status == 500 || status == 502 || status == 503 || status == 504
	return e
}

// 哨兵错误，供 store 层复用。
var (
	ErrNoRows    = errors.New("no rows")
	ErrDuplicate = errors.New("duplicate key")
	ErrImmutable = errors.New("immutable record")
)
