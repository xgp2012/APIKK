package auth

// TOTP（RFC 6238）单测。覆盖：
//  1. RFC 6238 附录 B 官方向量（SHA1 种子 "12345678901234567890"，8 位动态码）；
//  2. ±1 时间窗、错误码/非法码、跨密钥拒绝（常量时间比较的语义正确性）；
//  3. GenerateTOTPSecret 的 base32 无填充、随机性与归一化容忍；
//  4. otpauth:// provisioning URI 结构；
//  5. IssueStepUp 的 TOTP 校验、未绑定/错误码/空码/同码重放语义；
//  6. EnableTOTP / DisableTOTP / TOTPStatus 与 settings 存储位置；
//  7. RevokeSession 的 jti 黑名单写入、TTL = 剩余有效期与即时失效链路。

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
)

// rfc6238SHA1Seed RFC 6238 附录 B 的 SHA1 种子（20 字节 ASCII）。
const rfc6238SHA1Seed = "12345678901234567890"

// rfc6238SHA1Secret 上述种子的 base32 无填充编码（Google Authenticator 兼容形态）。
const rfc6238SHA1Secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// TestTOTPRFC6238Vectors 官方测试向量：8 位动态码取截断值 mod 10^8，6 位码取其末 6 位。
func TestTOTPRFC6238Vectors(t *testing.T) {
	if got := totpEncoding().EncodeToString([]byte(rfc6238SHA1Seed)); got != rfc6238SHA1Secret {
		t.Fatalf("base32 编码不符：got=%s want=%s", got, rfc6238SHA1Secret)
	}
	key, err := decodeTOTPSecret(rfc6238SHA1Secret)
	if err != nil {
		t.Fatalf("decodeTOTPSecret: %v", err)
	}
	if len(key) != 20 {
		t.Fatalf("种子解码长度 = %d，期望 20", len(key))
	}

	cases := []struct {
		unix  int64
		want8 string // RFC 6238 附录 B（SHA1）
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	}
	for _, tc := range cases {
		t.Run(tc.want8, func(t *testing.T) {
			at := time.Unix(tc.unix, 0).UTC()
			counter := uint64(tc.unix / int64(totpStepSeconds))

			// 直接校验 RFC 的 8 位向量，确认动态截断与 31 位掩码完全正确。
			if got := fmt.Sprintf("%08d", hotpValue(key, counter)%100_000_000); got != tc.want8 {
				t.Fatalf("T=%d 8 位向量 = %s，期望 %s", tc.unix, got, tc.want8)
			}

			code, err := TOTPCode(rfc6238SHA1Secret, at)
			if err != nil {
				t.Fatalf("TOTPCode: %v", err)
			}
			want6 := tc.want8[len(tc.want8)-6:]
			if code != want6 {
				t.Fatalf("T=%d 6 位动态码 = %s，期望 %s", tc.unix, code, want6)
			}
			if !VerifyTOTP(rfc6238SHA1Secret, code, at) {
				t.Fatalf("T=%d 当前窗口校验失败", tc.unix)
			}
			// ±1 窗：前后各 30s 仍应接受。
			if !VerifyTOTP(rfc6238SHA1Secret, code, at.Add(totpStepSeconds*time.Second)) ||
				!VerifyTOTP(rfc6238SHA1Secret, code, at.Add(-totpStepSeconds*time.Second)) {
				t.Fatalf("T=%d 的码在 ±1 窗口内应通过", tc.unix)
			}
		})
	}
}

// TestVerifyTOTPWindow ±1 窗内通过、±2 窗拒绝、跨密钥拒绝。
func TestVerifyTOTPWindow(t *testing.T) {
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	base := time.Unix(1_700_000_000, 0).UTC()
	code, err := TOTPCode(secret, base)
	if err != nil {
		t.Fatalf("TOTPCode: %v", err)
	}

	for name, at := range map[string]time.Time{
		"当前窗口": base,
		"前一窗口": base.Add(-30 * time.Second),
		"后一窗口": base.Add(30 * time.Second),
	} {
		if !VerifyTOTP(secret, code, at) {
			t.Fatalf("%s：码应通过校验", name)
		}
	}
	for name, at := range map[string]time.Time{
		"前两窗口": base.Add(-60 * time.Second),
		"后两窗口": base.Add(60 * time.Second),
	} {
		if VerifyTOTP(secret, code, at) {
			t.Fatalf("%s：超出自适应窗口，不应通过", name)
		}
	}

	// 同一时刻不同密钥的动态码互不通用。
	other, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	if VerifyTOTP(other, code, base) {
		t.Fatal("其它密钥的动态码不应通过")
	}
}

// TestVerifyTOTPRejectsInvalid 格式非法、错误码与非法密钥一律 fail-closed。
func TestVerifyTOTPRejectsInvalid(t *testing.T) {
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	at := time.Unix(1_700_000_000, 0).UTC()
	code, err := TOTPCode(secret, at)
	if err != nil {
		t.Fatalf("TOTPCode: %v", err)
	}

	// 位数/字符非法。
	for _, bad := range []string{"", "12345", "1234567", "abcdef", "12345a", "12 345", "１２３４５６"} {
		if VerifyTOTP(secret, bad, at) {
			t.Fatalf("非法验证码 %q 不应通过", bad)
		}
	}
	// 同窗口内的错误数字。
	if wrong := tamperCode(t, secret, at); VerifyTOTP(secret, wrong, at) {
		t.Fatalf("错误动态码 %q 不应通过", wrong)
	}
	// 非法密钥（空/非 base32/长度不足）。
	for _, badSecret := range []string{"", "   ", "!!!!", "ABC", "A", "NOT-BASE32"} {
		if VerifyTOTP(badSecret, code, at) {
			t.Fatalf("非法密钥 %q 不应通过", badSecret)
		}
		if _, err := TOTPCode(badSecret, at); err == nil {
			t.Fatalf("非法密钥 %q 的 TOTPCode 应返回错误", badSecret)
		}
	}
}

// TestGenerateTOTPSecret base32 无填充、20 字节随机、归一化容忍空格/小写/填充。
func TestGenerateTOTPSecret(t *testing.T) {
	s1, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	s2, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	if s1 == s2 {
		t.Fatal("两次生成的密钥相同（随机性不足）")
	}
	if strings.Contains(s1, "=") {
		t.Fatalf("密钥不应带 base32 填充: %q", s1)
	}
	if len(s1) != 32 {
		t.Fatalf("20 字节种子的 base32 长度应为 32，实际 %d (%s)", len(s1), s1)
	}
	for i := 0; i < len(s1); i++ {
		if !strings.ContainsRune(totpBase32, rune(s1[i])) {
			t.Fatalf("密钥含非 base32 字符 %q: %s", s1[i], s1)
		}
	}
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s1)
	if err != nil {
		t.Fatalf("标准库 base32 解码失败（不兼容 Google Authenticator？）: %v", err)
	}
	if len(raw) != totpSecretBytes {
		t.Fatalf("解码长度 = %d，期望 %d", len(raw), totpSecretBytes)
	}

	// 归一化：大小写、空格分组、尾部填充都应容忍，且结果一致。
	messy := strings.ToLower(s1[:4]) + " " + strings.ToLower(s1[4:]) + "===="
	norm, err := normalizeTOTPSecret(messy)
	if err != nil {
		t.Fatalf("normalizeTOTPSecret(%q): %v", messy, err)
	}
	if norm != s1 {
		t.Fatalf("归一化结果 = %s，期望 %s", norm, s1)
	}
}

// TestTOTPProvisioningURL otpauth URI 的 label/参数结构。
func TestTOTPProvisioningURL(t *testing.T) {
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	raw := TOTPProvisioningURL("GateHub", "alice@example.com", secret)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("provisioning URL 非法: %v", err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" {
		t.Fatalf("scheme/host 不符: %s://%s", u.Scheme, u.Host)
	}
	if u.Path != "/GateHub:alice@example.com" {
		t.Fatalf("label 不符: %q", u.Path)
	}
	q := u.Query()
	if q.Get("secret") != secret {
		t.Fatalf("secret 参数不符: %q", q.Get("secret"))
	}
	if q.Get("issuer") != "GateHub" {
		t.Fatalf("issuer 参数不符: %q", q.Get("issuer"))
	}
	if q.Get("algorithm") != "SHA1" || q.Get("digits") != "6" || q.Get("period") != "30" {
		t.Fatalf("算法参数不符: %v", q)
	}

	// 空 issuer：label 只含账号，且不写 issuer 参数。
	u2, err := url.Parse(TOTPProvisioningURL("", "bob", secret))
	if err != nil {
		t.Fatalf("provisioning URL 非法: %v", err)
	}
	if u2.Path != "/bob" {
		t.Fatalf("空 issuer 的 label 不符: %q", u2.Path)
	}
	if v := u2.Query().Get("issuer"); v != "" {
		t.Fatalf("空 issuer 不应写 issuer 参数，实际 %q", v)
	}
	// 含空格/特殊字符的账号必须转义而不是破坏 URI。
	u3, err := url.Parse(TOTPProvisioningURL("Gate Hub", "a b", secret))
	if err != nil {
		t.Fatalf("含空格 issuer 的 URL 非法: %v", err)
	}
	if u3.Query().Get("issuer") != "Gate Hub" {
		t.Fatalf("issuer 未正确转义: %q", u3.Query().Get("issuer"))
	}
}

// tamperCode 构造一个当前窗口内必然校验失败的 6 位码。
func tamperCode(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := TOTPCode(secret, at)
	if err != nil {
		t.Fatalf("TOTPCode: %v", err)
	}
	buf := []byte(code)
	last := int(code[len(code)-1] - '0')
	for i := 1; i <= 9; i++ {
		buf[len(buf)-1] = byte('0' + (last+i)%10)
		candidate := string(buf)
		if candidate != code && !VerifyTOTP(secret, candidate, at) {
			return candidate
		}
	}
	return "000000"
}

// mustStrErr 已在 auth_test.go 定义；此文件复用它做 (string, error) 断言。

// TestIssueStepUpWithTOTP 绑定前/后的 IssueStepUp 语义与同码重放。
func TestIssueStepUpWithTOTP(t *testing.T) {
	svc, fs := newTestService(t)
	ctx := context.Background()
	user := seedUser(t, fs, "tina")
	fixed := time.Unix(1_700_000_000, 0).UTC()
	svc.now = func() time.Time { return fixed }

	toks, err := svc.issueSession(ctx, user, "default")
	if err != nil {
		t.Fatalf("issueSession: %v", err)
	}

	// 未绑定：状态 false、密钥为空；6 位码返回 400（区分「未绑定」与「验证码错误」）。
	enabled, stored, err := svc.TOTPStatus(ctx, user.ID)
	if err != nil || enabled || stored != "" {
		t.Fatalf("未绑定时状态应为 (false,\"\")，实际 (%v,%q,%v)", enabled, stored, err)
	}
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, toks.AccessToken, "123456")), 400)
	// 未绑定 + 空码：保留「仅校验当前会话」的兼容路径。
	if _, err := svc.IssueStepUp(ctx, toks.AccessToken, ""); err != nil {
		t.Fatalf("未绑定时空码应可签发票据: %v", err)
	}

	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	// 参数校验：非法密钥/用户。
	requireStatus(t, svc.EnableTOTP(ctx, user.ID, "not-base32!"), 400)
	requireStatus(t, svc.EnableTOTP(ctx, 0, secret), 400)
	requireStatus(t, svc.EnableTOTP(ctx, user.ID+999, secret), 404)

	if err := svc.EnableTOTP(ctx, user.ID, secret); err != nil {
		t.Fatalf("EnableTOTP: %v", err)
	}
	enabled, stored, err = svc.TOTPStatus(ctx, user.ID)
	if err != nil || !enabled || stored != secret {
		t.Fatalf("启用后状态应为 (true,secret)，实际 (%v,%q,%v)", enabled, stored, err)
	}

	// 存储位置：Settings 键 totp:{userID}，JSON 含 secret/enabled/created_at。
	raw, err := fs.Settings().Get(ctx, fmt.Sprintf(totpSettingsKeyFmt, user.ID))
	if err != nil {
		t.Fatalf("读取 totp settings: %v", err)
	}
	var rec totpRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		t.Fatalf("totp settings 不是合法 JSON: %v", err)
	}
	if !rec.Enabled || rec.Secret != secret || rec.CreatedAt.IsZero() {
		t.Fatalf("totp 记录不符: %+v", rec)
	}

	// 已绑定 + 空码：401（绝不降级放行）。
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, toks.AccessToken, "")), 401)
	// 已绑定 + 错误码：401。
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, toks.AccessToken, tamperCode(t, secret, fixed))), 401)
	// 已绑定 + 格式非法：400。
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, toks.AccessToken, "12345")), 400)

	// 正确码：签发票据且可校验。
	code, err := TOTPCode(secret, fixed)
	if err != nil {
		t.Fatalf("TOTPCode: %v", err)
	}
	ticket, err := svc.IssueStepUp(ctx, toks.AccessToken, code)
	if err != nil {
		t.Fatalf("IssueStepUp: %v", err)
	}
	if err := svc.VerifyStepUp(ctx, ticket); err != nil {
		t.Fatalf("VerifyStepUp: %v", err)
	}
	// 同码重放：即使仍在 ±1 窗内也必须 401。
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, toks.AccessToken, code)), 401)

	// 关闭 TOTP：密钥清空、状态 false；关闭后 6 位码回到「未绑定」语义（400）。
	if err := svc.DisableTOTP(ctx, user.ID); err != nil {
		t.Fatalf("DisableTOTP: %v", err)
	}
	enabled, stored, err = svc.TOTPStatus(ctx, user.ID)
	if err != nil || enabled || stored != "" {
		t.Fatalf("关闭后状态应为 (false,\"\")，实际 (%v,%q,%v)", enabled, stored, err)
	}
	if err := svc.DisableTOTP(ctx, user.ID); err != nil {
		t.Fatalf("DisableTOTP 应幂等: %v", err)
	}
	requireStatus(t, mustStrErr(svc.IssueStepUp(ctx, toks.AccessToken, code)), 400)
}

// ttlCache 记录 Set 时写入的 TTL，用于断言 jti 黑名单的存活时间。
type ttlCache struct {
	cache.Cache
	mu   sync.Mutex
	ttls map[string]time.Duration
}

func newTTLCache() *ttlCache {
	return &ttlCache{Cache: cache.NewMemory(), ttls: make(map[string]time.Duration)}
}

func (c *ttlCache) Set(ctx context.Context, key string, val []byte, ttl time.Duration) {
	c.mu.Lock()
	c.ttls[key] = ttl
	c.mu.Unlock()
	c.Cache.Set(ctx, key, val, ttl)
}

func (c *ttlCache) ttlOf(key string) (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ttl, ok := c.ttls[key]
	return ttl, ok
}

// TestRevokeSessionBlacklistsJTI 登出/改密吊销：jti 入黑名单、TTL=剩余有效期、立即失效。
func TestRevokeSessionBlacklistsJTI(t *testing.T) {
	ch := newTTLCache()
	fs := &fakeStore{db: newFakeDB()}
	svc, err := NewService(ServiceDeps{
		Cfg:       config.Default(),
		Store:     fs,
		Cache:     ch,
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Pepper:    testPepper,
		JWTSecret: testJWTSecret,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.cache.Close() })

	ctx := context.Background()
	user := seedUser(t, fs, "victor")
	fixed := time.Unix(1_700_000_000, 0).UTC()
	svc.now = func() time.Time { return fixed }

	toks, err := svc.issueSession(ctx, user, "default")
	if err != nil {
		t.Fatalf("issueSession: %v", err)
	}
	claims, err := parseClaims(svc.jwtSecret, toks.AccessToken, fixed)
	if err != nil {
		t.Fatalf("parseClaims: %v", err)
	}
	if claims.JTI == "" {
		t.Fatal("访问令牌缺少 jti")
	}

	if err := svc.RevokeSession(ctx, toks.AccessToken); err != nil {
		t.Fatalf("RevokeSession: %v", err)
	}
	key := fmt.Sprintf(jtiBlacklistKeyFmt, claims.JTI)
	if _, ok := ch.Get(ctx, key); !ok {
		t.Fatalf("jti 黑名单键未写入: %s", key)
	}
	ttl, ok := ch.ttlOf(key)
	if !ok {
		t.Fatalf("未记录黑名单 TTL: %s", key)
	}
	if want := time.Unix(claims.ExpiresAt, 0).Sub(fixed); ttl != want {
		t.Fatalf("黑名单 TTL = %v，期望剩余有效期 %v", ttl, want)
	}

	// 失效链路：ParseSession 命中黑名单必须 401。
	_, err = svc.ParseSession(ctx, toks.AccessToken)
	requireStatus(t, err, 401)
	requireCode(t, err, model.ErrUnauthorized)

	// 非法/缺失令牌：401（由登出 handler 记为 Warn，不阻断）。
	requireStatus(t, svc.RevokeSession(ctx, "not-a-token"), 401)
	requireStatus(t, svc.RevokeSession(ctx, "   "), 401)

	// 已过期令牌：无需吊销，幂等返回 nil。
	svc.now = func() time.Time { return fixed.Add(48 * time.Hour) }
	if err := svc.RevokeSession(ctx, toks.AccessToken); err != nil {
		t.Fatalf("过期令牌吊销应幂等返回 nil: %v", err)
	}
}
