package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
)

// totpFakeAuth 在 fakeAuth 基础上增加可选 TOTP 能力（用于强制 2FA 中间件测试）。
type totpFakeAuth struct {
	*fakeAuth
	enabled bool
	err     error
}

func (f *totpFakeAuth) TOTPStatus(context.Context, uint64) (bool, string, error) {
	if f.err != nil {
		return false, "", f.err
	}
	return f.enabled, "JBSWY3DPEHPK3PXP", nil
}

// plainAuth 只满足 auth.Service（无 TOTPStatus），用于验证「能力缺失即拒绝」。
type plainAuth struct{ auth.Service }

// newGuardServer 构造仅用于中间件测试的 Server。
func newGuardServer(a auth.Service, require2FA bool) *Server {
	cfg := &config.Config{}
	cfg.Auth.Require2FAAdmin = require2FA
	return &Server{Cfg: cfg, Auth: a}
}

// guardRequest 造一个已注入管理员的请求。
func guardRequest(role model.Role) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	p := &auth.Principal{User: &model.User{ID: 7, UUID: "u-admin", Role: role}}
	return req.WithContext(contextWithPrincipal(req.Context(), p))
}

func TestRequireAdminTOTPDisabledPassesThrough(t *testing.T) {
	s := newGuardServer(&totpFakeAuth{fakeAuth: &fakeAuth{}, enabled: false}, false)
	rec := httptest.NewRecorder()
	s.requireAdminTOTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, guardRequest(model.RoleAdmin))
	if rec.Code != http.StatusOK {
		t.Fatalf("未开启强制 2FA 时不应拦截，得到 %d", rec.Code)
	}
}

func TestRequireAdminTOTPBoundPasses(t *testing.T) {
	s := newGuardServer(&totpFakeAuth{fakeAuth: &fakeAuth{}, enabled: true}, true)
	rec := httptest.NewRecorder()
	s.requireAdminTOTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, guardRequest(model.RoleAdmin))
	if rec.Code != http.StatusOK {
		t.Fatalf("已绑定 TOTP 应放行，得到 %d（body=%s）", rec.Code, rec.Body.String())
	}
}

func TestRequireAdminTOTPUnboundDenied(t *testing.T) {
	s := newGuardServer(&totpFakeAuth{fakeAuth: &fakeAuth{}, enabled: false}, true)
	rec := httptest.NewRecorder()
	s.requireAdminTOTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("未绑定时不应调用下游处理器")
	})).ServeHTTP(rec, guardRequest(model.RoleAdmin))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("未绑定 TOTP 应 403，得到 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "totp") {
		t.Fatalf("错误体应指明 totp 参数，得到 %s", rec.Body.String())
	}
}

func TestRequireAdminTOTPStatusErrorDenied(t *testing.T) {
	s := newGuardServer(&totpFakeAuth{fakeAuth: &fakeAuth{}, err: context.DeadlineExceeded}, true)
	rec := httptest.NewRecorder()
	s.requireAdminTOTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("状态查询失败时不应放行")
	})).ServeHTTP(rec, guardRequest(model.RoleAdmin))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("状态查询失败应按未绑定拒绝（fail-closed），得到 %d", rec.Code)
	}
}

func TestRequireAdminTOTPWithoutCapabilityDenied(t *testing.T) {
	// 嵌入了冻结接口但没有 TOTPStatus 的实现：不能假定「已绑定」，必须拒绝。
	s := newGuardServer(&plainAuth{}, true)
	rec := httptest.NewRecorder()
	s.requireAdminTOTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("能力缺失时不应放行")
	})).ServeHTTP(rec, guardRequest(model.RoleAdmin))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("鉴权服务不支持 TOTP 时应 503，得到 %d", rec.Code)
	}
}

func TestRequireAdminTOTPRequiresPrincipal(t *testing.T) {
	s := newGuardServer(&totpFakeAuth{fakeAuth: &fakeAuth{}, enabled: true}, true)
	rec := httptest.NewRecorder()
	s.requireAdminTOTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("缺少主体时不应放行")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("缺少会话应 401，得到 %d", rec.Code)
	}
}

// 未开启强制 2FA 时，即使鉴权服务不支持 TOTP 也不应影响管理面（避免升级即停机）。
func TestRequireAdminTOTPDisabledIgnoresCapability(t *testing.T) {
	s := newGuardServer(&plainAuth{}, false)
	rec := httptest.NewRecorder()
	s.requireAdminTOTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, guardRequest(model.RoleAdmin))
	if rec.Code != http.StatusOK {
		t.Fatalf("未开启时应直接放行，得到 %d", rec.Code)
	}
}
