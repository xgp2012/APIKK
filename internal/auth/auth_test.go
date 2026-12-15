package auth

// auth 包单测。覆盖：
//  1. Argon2id 口令哈希往返；
//  2. API Key 哈希一致性与 pepper 敏感性（库中不可逆推出明文）；
//  3. JWT 签发/解析、过期、篡改与算法混淆拒绝；
//  4. 刷新令牌轮换、旧令牌重放（全端下线）；
//  5. API Key 鉴权规则（IP 白名单 / 令牌额度 / 禁用 / 过期 / 未知 key）；
//  6. 控制面会话解析与 jti 黑名单；
//  7. 令牌创建/轮换的归属校验（越权 403）与旧 key 立即失效；
//  8. 分组读取的缓存优先与内置兜底；
//  9. 登录失败计数（用户 5 次/15min → 429）；
//  10. 注册校验（弱口令/非法用户名/重复用户名 409）；
//  11. 改密后刷新令牌全部吊销；
//  12. step-up 票据（签发/校验/跨用户拒绝/未绑定 TOTP 时的提示语义）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
)

// testPepper 与 testJWTSecret 为单测固定凭据（长度满足 NewService 校验）。
var (
	testPepper    = strings.Repeat("pepper-", 8)
	testJWTSecret = []byte("0123456789abcdef0123456789abcdef")
)

// newTestService 构造一个使用内存缓存与 fake store 的服务实例。
func newTestService(t *testing.T) (*ServiceImpl, *fakeStore) {
	t.Helper()
	fs := &fakeStore{db: newFakeDB()}
	svc, err := NewService(ServiceDeps{
		Cfg:       config.Default(),
		Store:     fs,
		Cache:     cache.NewMemory(),
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Pepper:    testPepper,
		JWTSecret: testJWTSecret,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.cache.Close() })
	return svc, fs
}

// requireStatus 断言错误为预期 HTTP 状态（通过 model.GatewayError）。
func requireStatus(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望返回状态 %d 的错误，实际为 nil", want)
	}
	ge := model.AsError(err)
	if ge.HTTPStatus != want {
		t.Fatalf("状态 = %d，期望 %d（原文：%v）", ge.HTTPStatus, want, err)
	}
}

// requireCode 断言错误码。
func requireCode(t *testing.T, err error, want model.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误码 %s，实际为 nil", want)
	}
	ge := model.AsError(err)
	if ge.Code != want {
		t.Fatalf("错误码 = %s，期望 %s（原文：%v）", ge.Code, want, err)
	}
}

func mustUUID(t *testing.T) string {
	t.Helper()
	id, err := newUUIDv4()
	if err != nil {
		t.Fatalf("生成 UUID: %v", err)
	}
	return id
}

// seedUser 直接落一个可鉴权的用户（不经过注册，避免多余 Argon2 开销）。
func seedUser(t *testing.T, fs *fakeStore, username string) *model.User {
	t.Helper()
	pw := dummyPasswordHash
	u := &model.User{
		UUID:         mustUUID(t),
		Username:     username,
		PasswordHash: &pw,
		Role:         model.RoleUser,
		Group:        "default",
		Status:       model.UserStatusActive,
		InviteCode:   username + "1234",
	}
	if err := fs.Users().Create(context.Background(), u); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return u
}

// TestPasswordHashRoundTrip 口令哈希往返（Argon2id）。
func TestPasswordHashRoundTrip(t *testing.T) {
	hash, err := security.HashPassword("Str0ng!pass")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !security.VerifyPassword(hash, "Str0ng!pass") {
		t.Fatal("正确口令校验失败")
	}
	if security.VerifyPassword(hash, "Str0ng!pas") {
		t.Fatal("错误口令居然通过校验")
	}
	if security.VerifyPassword("not-a-phc-hash", "Str0ng!pass") {
		t.Fatal("非法哈希格式居然通过校验")
	}
	// 每次哈希使用新盐，结果必须不同（不可被彩虹表猜解）。
	hash2, err := security.HashPassword("Str0ng!pass")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if hash == hash2 {
		t.Fatal("相同口令生成了完全相同的哈希（盐未随机化）")
	}
}

// TestAPIKeyHashConsistency API Key 哈希与 pepper 一致性。
func TestAPIKeyHashConsistency(t *testing.T) {
	plain, prefix, hash, err := security.NewAPIKey(testPepper)
	if err != nil {
		t.Fatalf("NewAPIKey: %v", err)
	}
	if !strings.HasPrefix(plain, "sk-") || len(plain) != 3+security.KeyPrefixLen+32 {
		t.Fatalf("API Key 格式不符：%q（长度 %d）", plain, len(plain))
	}
	if prefix != plain[:3+security.KeyPrefixLen] {
		t.Fatalf("前缀 = %q，期望 %q", prefix, plain[:3+security.KeyPrefixLen])
	}
	if hash != security.HashAPIKey(testPepper, plain) {
		t.Fatal("NewAPIKey 返回的哈希与 HashAPIKey 不一致")
	}
	if hash == security.HashAPIKey("another-pepper-0000", plain) {
		t.Fatal("不同 pepper 得到相同哈希（pepper 未参与）")
	}
	if len(hash) != 64 {
		t.Fatalf("哈希长度 = %d，期望 64（sha256 十六进制）", len(hash))
	}
}

// TestJWTParseAndExpiry JWT 解析、过期与篡改拒绝。
func TestJWTParseAndExpiry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	claims := Claims{
		Subject:   "user-uuid-1",
		UserID:    7,
		Role:      string(model.RoleUser),
		Group:     "default",
		JTI:       "jti-1",
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(time.Minute).Unix(),
	}
	raw, err := signClaims(testJWTSecret, claims)
	if err != nil {
		t.Fatalf("signClaims: %v", err)
	}
	got, err := parseClaims(testJWTSecret, raw, now)
	if err != nil {
		t.Fatalf("parseClaims: %v", err)
	}
	if got.Subject != claims.Subject || got.UserID != claims.UserID ||
		got.JTI != claims.JTI || got.Group != claims.Group || got.ExpiresAt != claims.ExpiresAt {
		t.Fatalf("解析结果不一致：%+v vs %+v", got, claims)
	}

	// 过期：now 超过 exp。
	if _, err := parseClaims(testJWTSecret, raw, now.Add(2*time.Minute)); !errors.Is(err, errTokenExpired) {
		t.Fatalf("过期令牌应返回 errTokenExpired，实际 %v", err)
	}
	// 篡改签名。
	if _, err := parseClaims(testJWTSecret, raw+"x", now); !errors.Is(err, errInvalidToken) {
		t.Fatalf("签名被篡改应返回 errInvalidToken，实际 %v", err)
	}
	// 换密钥。
	if _, err := parseClaims([]byte("ffffffffffffffffffffffffffffffff"), raw, now); !errors.Is(err, errInvalidToken) {
		t.Fatalf("错误密钥应返回 errInvalidToken，实际 %v", err)
	}
	// 算法混淆：alg=none 必须被拒绝。
	noneHeader := base64RawURL(`{"alg":"none","typ":"JWT"}`)
	parts := strings.Split(raw, ".")
	noneToken := noneHeader + "." + parts[1] + "."
	if _, err := parseClaims(testJWTSecret, noneToken, now); !errors.Is(err, errInvalidToken) {
		t.Fatalf("alg=none 应被拒绝，实际 %v", err)
	}
	// 结构残缺。
	if _, err := parseClaims(testJWTSecret, "only-one-part", now); !errors.Is(err, errInvalidToken) {
		t.Fatalf("残缺令牌应返回 errInvalidToken，实际 %v", err)
	}
}

// base64RawURL 测试辅助：base64url 无填充编码。
func base64RawURL(s string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var b strings.Builder
	var acc uint32
	var bits uint
	for i := 0; i < len(s); i++ {
		acc = acc<<8 | uint32(s[i])
		bits += 8
		for bits >= 6 {
			bits -= 6
			b.WriteByte(alphabet[(acc>>bits)&0x3f])
		}
	}
	if bits > 0 {
		b.WriteByte(alphabet[(acc<<(6-bits))&0x3f])
	}
	return b.String()
}

// TestRefreshRotationAndReplay 刷新令牌轮换 + 重放检测（全端下线）。
func TestRefreshRotationAndReplay(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()

	toks, err := svc.Register(ctx, RegisterInput{
		Username: "alice",
		Email:    "Alice@Example.com",
		Password: "Str0ng!pass",
		ClientIP: "203.0.113.5",
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if toks.AccessToken == "" || toks.RefreshToken == "" {
		t.Fatal("注册后未返回访问令牌/刷新令牌")
	}
	if toks.User.Group != defaultGroupName || toks.User.QuotaAvailable != 0 {
		t.Fatalf("新用户默认值不符：group=%q quota=%d", toks.User.Group, toks.User.QuotaAvailable)
	}
	if toks.User.Email == nil || *toks.User.Email != "alice@example.com" {
		t.Fatalf("邮箱未归一化为小写：%v", toks.User.Email)
	}

	// 刷新令牌明文绝不落库（settings 的键与值都不含明文）。
	all, err := fs.Settings().All(ctx)
	if err != nil {
		t.Fatalf("settings all: %v", err)
	}
	for k, v := range all {
		if strings.Contains(k, toks.RefreshToken) || strings.Contains(v, toks.RefreshToken) {
			t.Fatalf("刷新令牌明文被写入 settings：%s=%s", k, v)
		}
	}
	// 应存在 sha256 哈希键。
	if _, err := svc.loadRefreshRecord(ctx, hashRefreshToken(toks.RefreshToken)); err != nil {
		t.Fatalf("刷新令牌哈希记录未落库：%v", err)
	}

	rotated, err := svc.Refresh(ctx, toks.RefreshToken)
	if err != nil {
		t.Fatalf("首次刷新失败：%v", err)
	}
	if rotated.RefreshToken == toks.RefreshToken {
		t.Fatal("轮换后刷新令牌未变化")
	}
	if rotated.AccessToken == toks.AccessToken {
		t.Fatal("轮换后访问令牌未变化（jti 应重新生成）")
	}

	// 旧令牌重放 → 401，并吊销该用户全部刷新令牌。
	_, err = svc.Refresh(ctx, toks.RefreshToken)
	requireStatus(t, err, 401)

	// 新令牌已被连坐吊销。
	_, err = svc.Refresh(ctx, rotated.RefreshToken)
	requireStatus(t, err, 401)
}

// TestAuthenticateAPIKeyRules API Key 鉴权规则。
func TestAuthenticateAPIKeyRules(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()
	user := seedUser(t, fs, "bob")

	created, err := svc.CreateToken(ctx, TokenCreateInput{
		UserID:       user.ID,
		Name:         "prod",
		QuotaLimit:   100,
		RateLimitQPS: 10,
		AllowedIPs:   []string{"10.0.0.0/8", "192.168.1.5"},
	})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if created.Token.KeyHash == created.Plain {
		t.Fatal("库中保存了明文密钥")
	}
	if created.Token.KeyHash != security.HashAPIKey(testPepper, created.Plain) {
		t.Fatal("落库哈希与明文不匹配")
	}

	p, err := svc.AuthenticateAPIKey(ctx, created.Plain, "10.1.2.3")
	if err != nil {
		t.Fatalf("白名单内 IP 鉴权失败：%v", err)
	}
	if p.User.ID != user.ID || p.Token.UUID != created.Token.UUID {
		t.Fatal("Principal 用户/令牌挂载错误")
	}
	if p.Group.Name != "default" || p.Ratio != 1.0 {
		t.Fatalf("分组/倍率不符：%+v ratio=%v", p.Group, p.Ratio)
	}

	// 单 IP 条目命中。
	if _, err := svc.AuthenticateAPIKey(ctx, created.Plain, "192.168.1.5"); err != nil {
		t.Fatalf("单 IP 条目应放行：%v", err)
	}
	// IP 不在白名单 → 403 ip_not_allowed。
	_, err = svc.AuthenticateAPIKey(ctx, created.Plain, "203.0.113.9")
	requireStatus(t, err, 403)
	requireCode(t, err, model.ErrIPNotAllowed)

	// 未知 key → 401。
	_, err = svc.AuthenticateAPIKey(ctx, "sk-unknown-key", "10.1.2.3")
	requireStatus(t, err, 401)
	requireCode(t, err, model.ErrUnauthorized)

	// 额度耗尽（QuotaUsed >= QuotaLimit）→ 403。
	tok := *created.Token
	tok.QuotaUsed = 100
	if err := fs.Tokens().Update(ctx, &tok); err != nil {
		t.Fatalf("更新令牌: %v", err)
	}
	_, err = svc.AuthenticateAPIKey(ctx, created.Plain, "10.1.2.3")
	requireStatus(t, err, 403)
	requireCode(t, err, model.ErrQuotaExhausted)

	// 禁用 → 403 token_disabled。
	tok.QuotaUsed = 0
	tok.Status = model.TokenStatusDisabled
	if err := fs.Tokens().Update(ctx, &tok); err != nil {
		t.Fatalf("更新令牌: %v", err)
	}
	_, err = svc.AuthenticateAPIKey(ctx, created.Plain, "10.1.2.3")
	requireStatus(t, err, 403)
	requireCode(t, err, model.ErrTokenDisabled)

	// 过期 → 403 token_expired。
	past := time.Now().Add(-time.Minute)
	tok.Status = model.TokenStatusActive
	tok.ExpiresAt = &past
	if err := fs.Tokens().Update(ctx, &tok); err != nil {
		t.Fatalf("更新令牌: %v", err)
	}
	_, err = svc.AuthenticateAPIKey(ctx, created.Plain, "10.1.2.3")
	requireStatus(t, err, 403)
	requireCode(t, err, model.ErrTokenExpired)

	// 无限额度（-1）即使 QuotaUsed 很大也放行。
	tok.ExpiresAt = nil
	tok.QuotaLimit = -1
	tok.QuotaUsed = 1 << 40
	if err := fs.Tokens().Update(ctx, &tok); err != nil {
		t.Fatalf("更新令牌: %v", err)
	}
	if _, err := svc.AuthenticateAPIKey(ctx, created.Plain, "10.1.2.3"); err != nil {
		t.Fatalf("无限额度令牌应放行：%v", err)
	}
}

// TestParseSessionAndJTIBlacklist 会话解析与 jti 黑名单。
func TestParseSessionAndJTIBlacklist(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()
	user := seedUser(t, fs, "carol")

	toks, err := svc.issueSession(ctx, user, "default")
	if err != nil {
		t.Fatalf("issueSession: %v", err)
	}
	p, err := svc.ParseSession(ctx, toks.AccessToken)
	if err != nil {
		t.Fatalf("ParseSession: %v", err)
	}
	if p.User.UUID != user.UUID || p.Token != nil {
		t.Fatal("控制面 Principal 不应挂 Token，且用户应一致")
	}

	claims, err := parseClaims(svc.jwtSecret, toks.AccessToken, svc.now())
	if err != nil {
		t.Fatalf("parseClaims: %v", err)
	}
	svc.cache.Set(ctx, fmt.Sprintf(jtiBlacklistKeyFmt, claims.JTI), []byte("1"), time.Minute)
	_, err = svc.ParseSession(ctx, toks.AccessToken)
	requireStatus(t, err, 401)
	requireCode(t, err, model.ErrUnauthorized)

	// 非法令牌。
	_, err = svc.ParseSession(ctx, "not.a.jwt")
	requireStatus(t, err, 401)

	// 过期访问令牌（时钟前移）。
	svc.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	_, err = svc.ParseSession(ctx, toks.AccessToken)
	requireStatus(t, err, 401)
	requireCode(t, err, model.ErrTokenExpired)
}

// TestCreateAndRotateToken 令牌创建/轮换：越权 403、旧 key 立即失效。
func TestCreateAndRotateToken(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()
	owner := seedUser(t, fs, "dave")
	other := seedUser(t, fs, "erin")

	// 非法配额上限（-2）→ 400；合法值只有 -1 与 >= 0。
	_, err := svc.CreateToken(ctx, TokenCreateInput{UserID: owner.ID, Name: "bad", QuotaLimit: -2})
	requireStatus(t, err, 400)

	// 非法 CIDR → 400。
	_, err = svc.CreateToken(ctx, TokenCreateInput{UserID: owner.ID, Name: "bad", QuotaLimit: -1, AllowedIPs: []string{"not-a-cidr"}})
	requireStatus(t, err, 400)

	// 名称为空 → 400。
	_, err = svc.CreateToken(ctx, TokenCreateInput{UserID: owner.ID, Name: "   ", QuotaLimit: -1})
	requireStatus(t, err, 400)

	created, err := svc.CreateToken(ctx, TokenCreateInput{
		UserID:        owner.ID,
		Name:          "ci",
		QuotaLimit:    -1,
		AllowedModels: []string{"gpt-4o-mini"},
	})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if created.Token.Status != model.TokenStatusActive || created.Token.QuotaUsed != 0 {
		t.Fatalf("新令牌初始状态不符：%+v", created.Token)
	}

	// 他人的令牌不可轮换 → 403。
	_, err = svc.RotateToken(ctx, other.ID, created.Token.UUID)
	requireStatus(t, err, 403)
	requireCode(t, err, model.ErrForbidden)

	// 不存在的令牌 → 404。
	_, err = svc.RotateToken(ctx, owner.ID, "no-such-uuid")
	requireStatus(t, err, 404)

	// 本人轮换成功，旧 key 立即失效。
	newPlain, err := svc.RotateToken(ctx, owner.ID, created.Token.UUID)
	if err != nil {
		t.Fatalf("RotateToken: %v", err)
	}
	if newPlain == created.Plain {
		t.Fatal("轮换后明文未变化")
	}
	_, err = svc.AuthenticateAPIKey(ctx, created.Plain, "10.0.0.1")
	requireStatus(t, err, 401)

	p, err := svc.AuthenticateAPIKey(ctx, newPlain, "10.0.0.1")
	if err != nil {
		t.Fatalf("新 key 鉴权失败：%v", err)
	}
	if p.Token.UUID != created.Token.UUID || p.Token.QuotaUsed != 0 {
		t.Fatal("轮换后令牌 UUID/已用额度不符")
	}
}

// TestLoadUserGroup 分组：settings 优先、缓存命中、内置兜底。
func TestLoadUserGroup(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()

	// 未知名 → 内置 default，倍率 1.0。
	g, err := svc.LoadUserGroup(ctx, "ghost")
	if err != nil {
		t.Fatalf("LoadUserGroup: %v", err)
	}
	if g.Name != "ghost" || g.Ratio != 1.0 {
		t.Fatalf("未知分组应回落 1.0：%+v", g)
	}

	// settings 预置 vip（模拟 S1 mem 实现与 MySQL 后台写入）。
	if err := fs.Settings().Set(ctx, "usergroup:vip", `{"name":"vip","display_name":"VIP","ratio":0.8,"rpm_limit":60}`); err != nil {
		t.Fatalf("写入分组: %v", err)
	}
	g, err = svc.LoadUserGroup(ctx, "vip")
	if err != nil {
		t.Fatalf("LoadUserGroup: %v", err)
	}
	if g.Ratio != 0.8 || g.RPMLimit != 60 {
		t.Fatalf("settings 分组未生效：%+v", g)
	}

	// 缓存优先：改动 settings 后短 TTL 内仍返回旧值（避免热路径击穿）。
	if err := fs.Settings().Set(ctx, "usergroup:vip", `{"name":"vip","ratio":0.5}`); err != nil {
		t.Fatalf("写入分组: %v", err)
	}
	g, err = svc.LoadUserGroup(ctx, "vip")
	if err != nil {
		t.Fatalf("LoadUserGroup: %v", err)
	}
	if g.Ratio != 0.8 {
		t.Fatalf("应命中缓存（0.8），实际 %v", g.Ratio)
	}

	// 内置表命中：svip 0.75。
	g, err = svc.LoadUserGroup(ctx, "svip")
	if err != nil {
		t.Fatalf("LoadUserGroup: %v", err)
	}
	if g.Ratio != 0.75 {
		t.Fatalf("内置 svip 倍率应为 0.75，实际 %v", g.Ratio)
	}

	// 分组缓存 TTL 必须 ≤ 30s。
	if svc.groupTTL > 30*time.Second || svc.groupTTL <= 0 {
		t.Fatalf("分组缓存 TTL 越界：%v", svc.groupTTL)
	}
}

// TestLoginThrottle 登录失败计数与 429。
func TestLoginThrottle(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	if _, err := svc.Register(ctx, RegisterInput{
		Username: "frank",
		Password: "Str0ng!pass",
		Email:    "frank@example.com",
		ClientIP: "198.51.100.7",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// 邮箱登录成功。
	toks, err := svc.Login(ctx, LoginInput{Account: "frank@example.com", Password: "Str0ng!pass", ClientIP: "198.51.100.7"})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if toks.AccessToken == "" {
		t.Fatal("登录未返回访问令牌")
	}

	// 连续 5 次错误口令 → 401；第 6 次 → 429。
	for i := 0; i < loginFailUserMax; i++ {
		_, err := svc.Login(ctx, LoginInput{Account: "frank", Password: "wrong-password", ClientIP: "198.51.100.7"})
		requireStatus(t, err, 401)
	}
	_, err = svc.Login(ctx, LoginInput{Account: "frank", Password: "Str0ng!pass", ClientIP: "198.51.100.7"})
	requireStatus(t, err, 429)
	requireCode(t, err, model.ErrRateLimited)

	// 换 IP 仍受「用户维度」限制（计数键按账号而非 IP）。
	_, err = svc.Login(ctx, LoginInput{Account: "frank", Password: "Str0ng!pass", ClientIP: "198.51.100.8"})
	requireStatus(t, err, 429)
}

// TestRegisterValidation 注册校验与唯一性冲突。
func TestRegisterValidation(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	cases := []struct {
		name string
		in   RegisterInput
	}{
		{"弱口令-纯数字", RegisterInput{Username: "weakuser", Password: "1234567890"}},
		{"弱口令-黑名单", RegisterInput{Username: "weakuser", Password: "qwerty123"}},
		{"弱口令-过短", RegisterInput{Username: "weakuser", Password: "Ab1!"}},
		{"用户名非法-中文", RegisterInput{Username: "用户名", Password: "Str0ng!pass"}},
		{"用户名非法-首字符", RegisterInput{Username: "-abc", Password: "Str0ng!pass"}},
		{"用户名过短", RegisterInput{Username: "ab", Password: "Str0ng!pass"}},
		{"邮箱非法", RegisterInput{Username: "weakuser", Email: "not-an-email", Password: "Str0ng!pass"}},
		{"密码含用户名", RegisterInput{Username: "weakuser", Password: "weakuser123"}},
	}
	for _, c := range cases {
		if _, err := svc.Register(ctx, c.in); err == nil {
			t.Fatalf("%s：应返回 400", c.name)
		} else {
			requireStatus(t, err, 400)
		}
	}

	first := RegisterInput{Username: "gina", Email: "gina@example.com", Password: "Str0ng!pass"}
	if _, err := svc.Register(ctx, first); err != nil {
		t.Fatalf("Register: %v", err)
	}
	// 用户名冲突 → 409（在 Argon2 之前短路，不消耗算力）。
	_, err := svc.Register(ctx, RegisterInput{Username: "gina", Password: "Str0ng!pass"})
	requireStatus(t, err, 409)
	requireCode(t, err, model.ErrConflict)
	// 邮箱冲突 → 409。
	_, err = svc.Register(ctx, RegisterInput{Username: "gina2", Email: "gina@example.com", Password: "Str0ng!pass"})
	requireStatus(t, err, 409)

	// 无效邀请码 → 400。
	_, err = svc.Register(ctx, RegisterInput{Username: "gina3", Password: "Str0ng!pass", InviteCode: "zzzzzzzz"})
	requireStatus(t, err, 400)

	// 有效邀请码 → 绑定 inviter_id。
	inviter, err := svc.st.Users().GetByUsername(ctx, "gina")
	if err != nil {
		t.Fatalf("查邀请人: %v", err)
	}
	invited, err := svc.Register(ctx, RegisterInput{Username: "hank", Password: "Str0ng!pass", InviteCode: inviter.InviteCode})
	if err != nil {
		t.Fatalf("带邀请码注册失败：%v", err)
	}
	if invited.User.InviterID == nil || *invited.User.InviterID != inviter.ID {
		t.Fatal("inviter_id 未绑定")
	}
}

// TestChangePasswordRevokesRefresh 改密后全部刷新令牌吊销。
func TestChangePasswordRevokesRefresh(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()

	pwHash, err := security.HashPassword("Oldpass!123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	u := &model.User{
		UUID:         mustUUID(t),
		Username:     "henry",
		PasswordHash: &pwHash,
		Role:         model.RoleUser,
		Group:        "default",
		Status:       model.UserStatusActive,
		InviteCode:   "henry123",
	}
	if err := fs.Users().Create(ctx, u); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	toks, err := svc.issueSession(ctx, u, "default")
	if err != nil {
		t.Fatalf("issueSession: %v", err)
	}

	// 旧密码错误 → 401。
	requireStatus(t, svc.ChangePassword(ctx, u.ID, "bad-old-pw", "Newpass!456"), 401)
	// 新旧相同 → 400。
	requireStatus(t, svc.ChangePassword(ctx, u.ID, "Oldpass!123", "Oldpass!123"), 400)
	// 新密码弱 → 400。
	requireStatus(t, svc.ChangePassword(ctx, u.ID, "Oldpass!123", "12345678"), 400)
	// 正常改密。
	if err := svc.ChangePassword(ctx, u.ID, "Oldpass!123", "Newpass!456"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	// 刷新令牌全部吊销。
	requireStatus(t, mustErr(svc.Refresh(ctx, toks.RefreshToken)), 401)
	// 旧密码失效、新密码可用。
	requireStatus(t, mustErr(svc.Login(ctx, LoginInput{Account: "henry", Password: "Oldpass!123"})), 401)
	if _, err := svc.Login(ctx, LoginInput{Account: "henry", Password: "Newpass!456"}); err != nil {
		t.Fatalf("新密码登录失败：%v", err)
	}
}

// mustErr 把 (Tokens, error) 归一为 error，便于断言。
func mustErr(_ Tokens, err error) error { return err }

// TestStepUpSkeleton step-up 票据骨架行为。
func TestStepUpSkeleton(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()
	user := seedUser(t, fs, "grace")
	toks, err := svc.issueSession(ctx, user, "default")
	if err != nil {
		t.Fatalf("issueSession: %v", err)
	}

	// 空 TOTP：骨架路径直接发票据。
	ticket, err := svc.IssueStepUp(ctx, toks.AccessToken, "")
	if err != nil {
		t.Fatalf("IssueStepUp: %v", err)
	}
	if ticket == "" {
		t.Fatal("未返回 step-up 票据")
	}
	if err := svc.VerifyStepUp(ctx, ticket); err != nil {
		t.Fatalf("VerifyStepUp: %v", err)
	}
	// 无票据/伪造票据 → 401。
	requireStatus(t, svc.VerifyStepUp(ctx, ""), 401)
	requireStatus(t, svc.VerifyStepUp(ctx, "bogus-ticket"), 401)

	// 票据与其它用户不匹配 → 403。
	otherCtx := WithPrincipal(ctx, &Principal{User: &model.User{ID: user.ID + 100}})
	requireStatus(t, svc.VerifyStepUp(otherCtx, ticket), 403)
	// 同一用户 ctx → 通过。
	if err := svc.VerifyStepUp(WithPrincipal(ctx, &Principal{User: user}), ticket); err != nil {
		t.Fatalf("同用户票据校验失败：%v", err)
	}

	// 传入 6 位数字但账号未绑定 TOTP → 400（区分「未绑定」与「验证码错误」，TOTP 细节见 totp_test.go）。
	_, err = svc.IssueStepUp(ctx, toks.AccessToken, "123456")
	requireStatus(t, err, 400)
	// 非 6 位 → 400。
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, toks.AccessToken, "abc")), 400)

	// 无效访问令牌 → 401。
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, "not-a-token", "")), 401)
}

// mustStrErr 把 (string, error) 归一为 error。
func mustStrErr(_ string, err error) error { return err }
