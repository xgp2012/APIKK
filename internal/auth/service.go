package auth

// 本文件实现 auth.Service 全部方法：
//  1. AuthenticateAPIKey —— 数据面鉴权（热路径，失败关闭）。
//  2. Register / Login / Refresh / Logout —— 控制面会话生命周期。
//  3. ParseSession —— 访问令牌解析（JWT + jti 黑名单）。
//  4. ChangePassword —— 改密并吊销全部刷新令牌。
//  5. CreateToken / RotateToken —— API Key 生命周期（明文只出现一次）。
//  6. LoadUserGroup —— 分组倍率与限额（L1 缓存 + settings 落库 + 内置兜底）。
//  7. IssueStepUp / VerifyStepUp —— 敏感操作二次验证（RFC 6238 TOTP 已接入）。
//  8. TOTP 绑定管理（EnableTOTP/DisableTOTP/TOTPStatus）与 jti 黑名单吊销（RevokeSession）。
//
// 依赖边界：本包只通过 store.Store 持久化，不直接改余额；令牌明文不落库；
// 所有日志使用 observability 的掩码函数。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/store"
)

// 缓存键与 settings 键（集中定义，避免各调用点拼错）。
const (
	groupCacheKeyFmt      = "gh:group:%s"          // 分组倍率缓存（TTL ≤ 30s）
	jtiBlacklistKeyFmt    = "gh:jti:black:%s"      // 已吊销访问令牌的 jti
	stepUpKeyFmt          = "gh:stepup:%s"         // step-up 票据 → userID
	loginFailUserKeyFmt   = "gh:loginfail:user:%s" // 用户维度失败计数
	loginFailIPKeyFmt     = "gh:loginfail:ip:%s"   // IP 维度失败计数
	settingsGroupKeyFmt   = "usergroup:%s"         // settings 中的分组 JSON
	refreshSettingsKeyFmt = "refresh:%s"           // 刷新令牌记录（键 = sha256 哈希）
	refreshIndexKeyFmt    = "refresh:index:%d"     // 用户在役刷新令牌哈希列表
	totpSettingsKeyFmt    = "totp:%d"              // settings 中的 TOTP 绑定状态 JSON
	totpUsedKeyFmt        = "gh:totp:used:%d:%s"   // 已使用的动态码（防同码重放）
)

// 策略参数（plan 14.2 / 任务书）。
const (
	defaultGroupName = "default"

	groupCacheTTLMax = 30 * time.Second // 分组缓存上界，配置更短时取配置

	loginWindow      = 15 * time.Minute
	loginFailUserMax = 5  // 用户 5 次/15min
	loginFailIPMax   = 20 // IP 20 次/15min

	stepUpTicketBytes = 24

	// totpUsedTTL 同一动态码的去重窗口：覆盖 ±1 时间窗（最长 90s），窗口内不可重放。
	totpUsedTTL = 90 * time.Second

	minPasswordLen = 8
	maxPasswordLen = 128
	minUsernameLen = 3
	maxUsernameLen = 64
	maxEmailLen    = 191
	maxTokenNameLn = 64

	minPepperLen      = 16 // pepper 至少 16 字节；生产建议 32+
	minJWTSecretLen   = 16 // HS256 密钥至少 16 字节；生产固定 32 字节
	recommendedSecret = 32

	// tokenTypeBearer 会话令牌类型。
	tokenTypeBearer = "Bearer"
)

// usernamePattern 用户名：字母数字开头，允许 - 与 _，3–64 位。
var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{2,63}$`)

// weakPasswords 内置常见弱口令黑名单（v1 内置 30 条；生产可替换为本地大字典）。
var weakPasswords = map[string]struct{}{
	"123456": {}, "12345678": {}, "123456789": {}, "1234567890": {},
	"password": {}, "password1": {}, "passw0rd": {}, "passw0rd!": {},
	"qwerty": {}, "qwerty123": {}, "qwertyuiop": {}, "1q2w3e4r": {},
	"abc123": {}, "abcd1234": {}, "a123456": {}, "123qwe": {},
	"111111": {}, "000000": {}, "123123": {}, "888888": {},
	"iloveyou": {}, "admin": {}, "admin123": {}, "administrator": {},
	"root": {}, "letmein": {}, "welcome": {}, "monkey": {},
	"dragon": {}, "sunshine": {}, "princess": {}, "superman": {},
	"qazwsx": {}, "zxcvbnm": {}, "asdfghjkl": {}, "master": {},
}

// builtinGroups 内置分组表（settings 中读不到时兜底，S1 的 mem 实现预置同名键）。
var builtinGroups = map[string]model.UserGroup{
	"default": {Name: "default", DisplayName: "默认分组", Ratio: 1.0, IsDefault: true},
	"vip":     {Name: "vip", DisplayName: "VIP 分组", Ratio: 0.85},
	"svip":    {Name: "svip", DisplayName: "SVIP 分组", Ratio: 0.75},
	"free":    {Name: "free", DisplayName: "免费分组", Ratio: 1.0},
}

// dummyPasswordHash 固定盐的 Argon2id 哈希，用于用户不存在时仍消耗等价算力，
// 降低通过响应时间枚举用户名的风险（本值不对应任何真实口令）。
var dummyPasswordHash = "$argon2id$v=19$m=65536,t=3,p=4$" +
	strings.Repeat("A", 22) + "$" + strings.Repeat("A", 43)

// ServiceDeps 构造鉴权服务所需的依赖（字段与 docs/CONTRACTS.md 第 2 节一致）。
type ServiceDeps struct {
	Cfg       *config.Config
	Store     store.Store
	Cache     cache.Cache
	Log       *slog.Logger
	Pepper    string // API Key 哈希 pepper（32+ 字节）
	JWTSecret []byte // 会话签名密钥（32 字节）
}

// ServiceImpl 是 auth.Service 的唯一实现。
// 命名说明：auth.go 已冻结 type Service interface，故实现类型名不能复用一个已存在的
// 标识符；NewService 的返回类型因此为 *ServiceImpl，可直接赋给 auth.Service。
type ServiceImpl struct {
	cfg        *config.Config
	st         store.Store
	cache      cache.Cache
	log        *slog.Logger
	pepper     string
	jwtSecret  []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
	stepUpTTL  time.Duration
	groupTTL   time.Duration
	// now 可注入的时钟（测试用），默认 time.Now。
	now func() time.Time
}

// 编译期断言：ServiceImpl 必须完整实现 auth.Service。
var _ Service = (*ServiceImpl)(nil)

// NewService 构造鉴权服务并校验关键依赖（缺失即失败，不静默降级）。
func NewService(deps ServiceDeps) (*ServiceImpl, error) {
	if deps.Cfg == nil {
		return nil, errors.New("auth: ServiceDeps.Cfg is required")
	}
	if deps.Store == nil {
		return nil, errors.New("auth: ServiceDeps.Store is required")
	}
	if len(deps.Pepper) < minPepperLen {
		return nil, fmt.Errorf("auth: pepper must be at least %d bytes, got %d", minPepperLen, len(deps.Pepper))
	}
	if len(deps.JWTSecret) < minJWTSecretLen {
		return nil, fmt.Errorf("auth: jwt secret must be at least %d bytes, got %d", minJWTSecretLen, len(deps.JWTSecret))
	}

	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	ch := deps.Cache
	if ch == nil {
		// 无共享缓存时退化为进程内缓存；语义仍正确（只是跨实例不共享）。
		ch = cache.NewMemory()
	}

	sf := &ServiceImpl{
		cfg:        deps.Cfg,
		st:         deps.Store,
		cache:      ch,
		log:        log,
		pepper:     deps.Pepper,
		jwtSecret:  append([]byte(nil), deps.JWTSecret...),
		accessTTL:  deps.Cfg.Auth.AccessTTL,
		refreshTTL: deps.Cfg.Auth.RefreshTTL,
		stepUpTTL:  deps.Cfg.Auth.StepUpTTL,
		now:        time.Now,
	}
	if sf.accessTTL <= 0 {
		sf.accessTTL = 15 * time.Minute
	}
	if sf.refreshTTL <= 0 {
		sf.refreshTTL = 7 * 24 * time.Hour
	}
	if sf.stepUpTTL <= 0 {
		sf.stepUpTTL = 5 * time.Minute
	}
	sf.groupTTL = groupCacheTTL(deps.Cfg)

	if len(deps.JWTSecret) < recommendedSecret {
		log.Warn("jwt secret shorter than 32 bytes", slog.Int("bytes", len(deps.JWTSecret)))
	}
	return sf, nil
}

// groupCacheTTL 分组缓存 TTL：取 min(30s, cache.local_ttl)。
func groupCacheTTL(cfg *config.Config) time.Duration {
	ttl := groupCacheTTLMax
	if cfg != nil && cfg.Cache.LocalTTL > 0 && cfg.Cache.LocalTTL < ttl {
		ttl = cfg.Cache.LocalTTL
	}
	if ttl <= 0 {
		ttl = groupCacheTTLMax
	}
	return ttl
}

// ---------------------------------------------------------------- 数据面鉴权

// AuthenticateAPIKey 校验 API Key 并返回 Principal。
// 顺序：哈希查库 → 状态 → 过期 → IP 白名单 → 令牌额度 → 用户与分组。
// 失败语义：令牌不可识别 401；令牌存在但不可用（禁用/过期/IP/额度）403。
func (s *ServiceImpl) AuthenticateAPIKey(ctx context.Context, rawKey, clientIP string) (*Principal, error) {
	key := strings.TrimSpace(rawKey)
	if key == "" {
		return s.failAuth(rawKey, clientIP, model.Unauthorized("缺少 API Key"))
	}

	hash := security.HashAPIKey(s.pepper, key)
	tok, err := s.st.Tokens().GetByKeyHash(ctx, hash)
	if err != nil {
		if isNotFound(err) {
			return s.failAuth(rawKey, clientIP, model.Unauthorized("API Key 无效"))
		}
		return s.failAuth(rawKey, clientIP, model.Internal(err))
	}
	if tok == nil || tok.DeletedAt != nil {
		return s.failAuth(rawKey, clientIP, model.Unauthorized("API Key 无效"))
	}

	now := s.now()
	switch tok.Status {
	case model.TokenStatusActive:
		// 正常路径。
	case model.TokenStatusDisabled:
		return s.failAuth(rawKey, clientIP, tokenErr(403, model.ErrTokenDisabled, "令牌已被禁用"))
	case model.TokenStatusExpired:
		return s.failAuth(rawKey, clientIP, tokenErr(403, model.ErrTokenExpired, "令牌已过期"))
	case model.TokenStatusExhaust:
		return s.failAuth(rawKey, clientIP, tokenErr(403, model.ErrQuotaExhausted, "令牌额度已耗尽"))
	default:
		return s.failAuth(rawKey, clientIP, model.Unauthorized("API Key 无效"))
	}
	if tok.ExpiresAt != nil && !now.Before(*tok.ExpiresAt) {
		return s.failAuth(rawKey, clientIP, tokenErr(403, model.ErrTokenExpired, "令牌已过期"))
	}
	if !ipAllowed(tok.AllowedIPs, clientIP) {
		return s.failAuth(rawKey, clientIP, tokenErr(403, model.ErrIPNotAllowed, "来源 IP 不在令牌白名单内"))
	}
	if !tok.Unlimited() && tok.QuotaUsed >= tok.QuotaLimit {
		return s.failAuth(rawKey, clientIP, tokenErr(403, model.ErrQuotaExhausted, "令牌额度已耗尽"))
	}

	user, err := s.st.Users().GetByID(ctx, tok.UserID)
	if err != nil {
		if isNotFound(err) {
			return s.failAuth(rawKey, clientIP, model.Unauthorized("API Key 无效"))
		}
		return s.failAuth(rawKey, clientIP, model.Internal(err))
	}
	if user == nil || user.DeletedAt != nil {
		return s.failAuth(rawKey, clientIP, model.Unauthorized("API Key 无效"))
	}
	if user.Status != model.UserStatusActive {
		return s.failAuth(rawKey, clientIP, model.Forbidden("账号已被停用").WithParam("user"))
	}

	groupName := user.Group
	if tok.Group != nil && strings.TrimSpace(*tok.Group) != "" {
		groupName = strings.TrimSpace(*tok.Group)
	}
	group, err := s.LoadUserGroup(ctx, groupName)
	if err != nil {
		// LoadUserGroup 自身有内置兜底；到此处说明缓存与 settings 同时异常，
		// 为避免误放行到错误倍率，仍用内置 default 继续（倍率高者只影响计费，不影响鉴权）。
		group = defaultGroup(groupName)
	}
	ratio := group.Ratio
	if ratio <= 0 {
		ratio = 1.0
	}

	// 异步回写访问时间：不阻塞热路径，失败只记调试日志。
	tokenID := tok.ID
	go func() {
		tctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.st.Tokens().TouchAccessed(tctx, tokenID, s.now()); err != nil {
			s.log.Debug("touch token accessed failed",
				slog.Uint64("token_id", tokenID),
				slog.String("err", err.Error()))
		}
	}()

	return &Principal{
		User:   user,
		Token:  tok,
		Group:  group,
		Ratio:  ratio,
		Scopes: nil,
	}, nil
}

// failAuth 统一记录鉴权失败（掩码后）并原样返回错误。
func (s *ServiceImpl) failAuth(rawKey, clientIP string, err error) (*Principal, error) {
	ge := model.AsError(err)
	s.log.Debug("api key authentication failed",
		slog.String("key", observability.MaskKey(strings.TrimSpace(rawKey))),
		slog.String("client_ip", observability.MaskIP(clientIP)),
		slog.String("error_code", string(ge.Code)))
	return nil, err
}

// tokenErr 构造携带具体 ErrorCode 的 403。
func tokenErr(status int, code model.ErrorCode, msg string) *model.GatewayError {
	return model.NewError(status, code, msg)
}

// ipAllowed 判断 clientIP 是否命中白名单（空白名单 = 全部放行）。
// 支持 CIDR 与单 IP；客户端 IP 非法时 fail-closed。
func ipAllowed(allow []string, clientIP string) bool {
	if len(allow) == 0 {
		return true
	}
	ip, ok := parseClientIP(clientIP)
	if !ok {
		return false
	}
	for _, raw := range allow {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			p, err := netip.ParsePrefix(entry)
			if err != nil {
				continue // 非法条目跳过，不因脏数据放行/拒绝整条令牌
			}
			if p.Contains(ip) {
				return true
			}
			continue
		}
		a, err := netip.ParseAddr(entry)
		if err != nil {
			continue
		}
		if a.Unmap() == ip {
			return true
		}
	}
	return false
}

// parseClientIP 解析客户端 IP，兼容 "ip" 与 "ip:port" 两种输入。
func parseClientIP(raw string) (netip.Addr, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return netip.Addr{}, false
	}
	if a, err := netip.ParseAddr(v); err == nil {
		return a.Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(v); err == nil {
		return ap.Addr().Unmap(), true
	}
	return netip.Addr{}, false
}

// validateCIDRList 校验白名单条目，任一条目非法即返回 400。
func validateCIDRList(list []string) error {
	for _, raw := range list {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			return model.BadRequest("IP 白名单包含空条目").WithParam("allowed_ips")
		}
		if strings.Contains(entry, "/") {
			if _, err := netip.ParsePrefix(entry); err != nil {
				return model.BadRequest("IP 白名单 CIDR 非法: " + entry).WithParam("allowed_ips")
			}
			continue
		}
		if _, err := netip.ParseAddr(entry); err != nil {
			return model.BadRequest("IP 白名单地址非法: " + entry).WithParam("allowed_ips")
		}
	}
	return nil
}

// ---------------------------------------------------------------- 注册与登录

// Register 注册新用户：校验 → 唯一性 → Argon2id → 邀请码 → 会话。
func (s *ServiceImpl) Register(ctx context.Context, in RegisterInput) (Tokens, error) {
	username := strings.TrimSpace(in.Username)
	if err := validateUsername(username); err != nil {
		return Tokens{}, err
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if email != "" {
		if err := validateEmail(email); err != nil {
			return Tokens{}, err
		}
	}
	if err := validatePassword(in.Password); err != nil {
		return Tokens{}, err
	}
	if strings.Contains(strings.ToLower(in.Password), strings.ToLower(username)) {
		return Tokens{}, model.BadRequest("密码不能包含用户名").WithParam("password")
	}

	// 唯一性预检（并发下仍以 store 的唯一约束为准，Create 的 ErrDuplicate 会映射 409）。
	if _, err := s.st.Users().GetByUsername(ctx, username); err == nil {
		return Tokens{}, model.Conflict("用户名已被占用")
	} else if !isNotFound(err) {
		return Tokens{}, model.Internal(err)
	}
	if email != "" {
		if _, err := s.st.Users().GetByEmail(ctx, email); err == nil {
			return Tokens{}, model.Conflict("邮箱已被注册")
		} else if !isNotFound(err) {
			return Tokens{}, model.Internal(err)
		}
	}

	pwHash, err := security.HashPassword(in.Password)
	if err != nil {
		return Tokens{}, model.Internal(err)
	}
	inviteCode, err := s.allocInviteCode(ctx)
	if err != nil {
		return Tokens{}, err
	}

	var inviterID *uint64
	if code := strings.ToLower(strings.TrimSpace(in.InviteCode)); code != "" {
		inviter, err := s.st.Users().GetByInviteCode(ctx, code)
		if err != nil {
			if isNotFound(err) {
				return Tokens{}, model.BadRequest("邀请码无效").WithParam("invite_code")
			}
			return Tokens{}, model.Internal(err)
		}
		id := inviter.ID
		inviterID = &id
	}

	uUUID, err := newUUIDv4()
	if err != nil {
		return Tokens{}, model.Internal(err)
	}
	u := &model.User{
		UUID:         uUUID,
		Username:     username,
		PasswordHash: &pwHash,
		Role:         model.RoleUser,
		Group:        defaultGroupName,
		Status:       model.UserStatusActive,
		InviteCode:   inviteCode,
		InviterID:    inviterID,
		AffCodeUsed:  inviterID != nil,
		LastLoginIP:  strings.TrimSpace(in.ClientIP),
	}
	if email != "" {
		u.Email = &email
	}
	if err := s.st.Users().Create(ctx, u); err != nil {
		if errors.Is(err, model.ErrDuplicate) {
			return Tokens{}, model.Conflict("用户名或邮箱已存在")
		}
		return Tokens{}, model.Internal(err)
	}
	// 新用户默认分组、免费额度 0（额度只能经 AddQuota/入账链路变动，此处不写余额）。
	s.log.Info("user registered",
		slog.String("username", username),
		slog.String("email", observability.MaskEmail(email)),
		slog.String("client_ip", observability.MaskIP(in.ClientIP)),
		slog.Bool("invited", inviterID != nil))
	return s.issueSession(ctx, u, u.Group)
}

// allocInviteCode 生成唯一邀请码，冲突重试 5 次。
func (s *ServiceImpl) allocInviteCode(ctx context.Context) (string, error) {
	for i := 0; i < 5; i++ {
		code, err := security.InviteCode()
		if err != nil {
			return "", model.Internal(err)
		}
		_, err = s.st.Users().GetByInviteCode(ctx, code)
		if err != nil {
			if isNotFound(err) {
				return code, nil
			}
			return "", model.Internal(err)
		}
	}
	return "", model.NewError(500, model.ErrInternal, "邀请码生成失败，请重试")
}

// Login 按用户名或邮箱登录，带用户/IP 双维度失败计数。
func (s *ServiceImpl) Login(ctx context.Context, in LoginInput) (Tokens, error) {
	account := strings.TrimSpace(in.Account)
	if account == "" || in.Password == "" {
		return Tokens{}, model.BadRequest("用户名/邮箱与密码不能为空")
	}
	if err := s.checkLoginThrottle(ctx, account, in.ClientIP); err != nil {
		return Tokens{}, err
	}

	user, findErr := s.findUserByAccount(ctx, account)
	if findErr != nil && !isNotFound(findErr) {
		return Tokens{}, model.Internal(findErr)
	}
	if findErr != nil || user == nil || user.PasswordHash == nil || *user.PasswordHash == "" {
		// 用户不存在/无密码：仍然计算一次 Argon2 以保持响应时间恒定。
		security.VerifyPassword(dummyPasswordHash, in.Password)
		s.recordLoginFailure(ctx, account, in.ClientIP)
		return Tokens{}, model.Unauthorized("用户名或密码错误")
	}
	if !security.VerifyPassword(*user.PasswordHash, in.Password) {
		s.recordLoginFailure(ctx, account, in.ClientIP)
		return Tokens{}, model.Unauthorized("用户名或密码错误")
	}
	if !user.Active() {
		return Tokens{}, model.Forbidden("账号已被停用")
	}

	s.clearLoginFailure(ctx, account, in.ClientIP)

	now := s.now()
	user.LastLoginAt = &now
	user.LastLoginIP = strings.TrimSpace(in.ClientIP)
	if err := s.st.Users().Update(ctx, user); err != nil {
		// 登录时间回写失败不影响会话签发（非资金/权限数据）。
		s.log.Warn("update last login failed",
			slog.String("username", observability.MaskKey(user.Username)),
			slog.String("err", err.Error()))
	}
	s.log.Info("user login",
		slog.String("username", user.Username),
		slog.String("client_ip", observability.MaskIP(in.ClientIP)))
	return s.issueSession(ctx, user, user.Group)
}

// findUserByAccount 先按用户名、再按邮箱查找。
func (s *ServiceImpl) findUserByAccount(ctx context.Context, account string) (*model.User, error) {
	if u, err := s.st.Users().GetByUsername(ctx, account); err == nil {
		return u, nil
	} else if !isNotFound(err) {
		return nil, err
	}
	if strings.Contains(account, "@") {
		if u, err := s.st.Users().GetByEmail(ctx, strings.ToLower(account)); err == nil {
			return u, nil
		} else if !isNotFound(err) {
			return nil, err
		}
	}
	return nil, model.ErrNoRows
}

// checkLoginThrottle 在验密前检查失败计数（用户 5 次 / IP 20 次，窗口 15min）。
func (s *ServiceImpl) checkLoginThrottle(ctx context.Context, account, clientIP string) error {
	if raw, ok := s.cache.Get(ctx, fmt.Sprintf(loginFailUserKeyFmt, strings.ToLower(account))); ok {
		if n := parseCounter(raw); n >= loginFailUserMax {
			return model.TooManyRequests(model.ErrRateLimited, "登录失败次数过多，请 15 分钟后再试")
		}
	}
	if ip := strings.TrimSpace(clientIP); ip != "" {
		if raw, ok := s.cache.Get(ctx, fmt.Sprintf(loginFailIPKeyFmt, ip)); ok {
			if n := parseCounter(raw); n >= loginFailIPMax {
				return model.TooManyRequests(model.ErrRateLimited, "该 IP 登录失败次数过多，请稍后再试")
			}
		}
	}
	return nil
}

// recordLoginFailure 失败计数 +1（TTL 固定 15 分钟窗口内累计）。
func (s *ServiceImpl) recordLoginFailure(ctx context.Context, account, clientIP string) {
	if _, err := s.cache.Incr(ctx, fmt.Sprintf(loginFailUserKeyFmt, strings.ToLower(account)), 1, loginWindow); err != nil {
		s.log.Warn("login failure counter failed", slog.String("err", err.Error()))
	}
	if ip := strings.TrimSpace(clientIP); ip != "" {
		if _, err := s.cache.Incr(ctx, fmt.Sprintf(loginFailIPKeyFmt, ip), 1, loginWindow); err != nil {
			s.log.Warn("login ip counter failed", slog.String("err", err.Error()))
		}
	}
}

// clearLoginFailure 登录成功后清零计数。
func (s *ServiceImpl) clearLoginFailure(ctx context.Context, account, clientIP string) {
	keys := []string{fmt.Sprintf(loginFailUserKeyFmt, strings.ToLower(account))}
	if ip := strings.TrimSpace(clientIP); ip != "" {
		keys = append(keys, fmt.Sprintf(loginFailIPKeyFmt, ip))
	}
	s.cache.Del(ctx, keys...)
}

// ---------------------------------------------------------------- 会话令牌

// issueSession 签发访问令牌（JWT）+ 刷新令牌（不透明串），并登记刷新令牌索引。
func (s *ServiceImpl) issueSession(ctx context.Context, u *model.User, group string) (Tokens, error) {
	if u == nil {
		return Tokens{}, model.Unauthorized("用户不存在")
	}
	if group == "" {
		group = defaultGroupName
	}
	jti, err := security.RandomToken(16)
	if err != nil {
		return Tokens{}, model.Internal(err)
	}
	now := s.now()
	exp := now.Add(s.accessTTL)
	claims := Claims{
		Subject:   u.UUID,
		UserID:    u.ID,
		Role:      string(u.Role),
		Group:     group,
		JTI:       jti,
		IssuedAt:  now.Unix(),
		ExpiresAt: exp.Unix(),
	}
	access, err := signClaims(s.jwtSecret, claims)
	if err != nil {
		return Tokens{}, model.Internal(err)
	}
	refresh, err := s.newRefreshToken(ctx, u.ID)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{
		AccessToken:  access,
		RefreshToken: refresh,
		TokenType:    tokenTypeBearer,
		ExpiresAt:    exp,
		User:         u,
	}, nil
}

// refreshRecord 刷新令牌记录（只存哈希键下的元数据，明文不落库）。
type refreshRecord struct {
	UserID    uint64     `json:"user_id"`
	ExpiresAt time.Time  `json:"expires_at"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// hashRefreshToken 计算刷新令牌的 sha256 十六进制摘要（库中只存该摘要）。
func hashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newRefreshToken 生成并登记新的刷新令牌，返回明文。
func (s *ServiceImpl) newRefreshToken(ctx context.Context, userID uint64) (string, error) {
	plain, err := security.RandomToken(32) // 32 字节随机 → base64url 43 字符
	if err != nil {
		return "", model.Internal(err)
	}
	hash := hashRefreshToken(plain)
	now := s.now()
	rec := refreshRecord{
		UserID:    userID,
		ExpiresAt: now.Add(s.refreshTTL),
		CreatedAt: now,
	}
	if err := s.saveRefreshRecord(ctx, hash, rec); err != nil {
		return "", model.Internal(err)
	}
	if err := s.indexRefreshAdd(ctx, userID, hash); err != nil {
		return "", model.Internal(err)
	}
	return plain, nil
}

// saveRefreshRecord 写入刷新令牌记录（settings 键 refresh:{hash}）。
func (s *ServiceImpl) saveRefreshRecord(ctx context.Context, hash string, rec refreshRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.st.Settings().Set(ctx, fmt.Sprintf(refreshSettingsKeyFmt, hash), string(raw))
}

// loadRefreshRecord 读取刷新令牌记录；不存在返回 model.ErrNoRows。
func (s *ServiceImpl) loadRefreshRecord(ctx context.Context, hash string) (refreshRecord, error) {
	raw, err := s.st.Settings().Get(ctx, fmt.Sprintf(refreshSettingsKeyFmt, hash))
	if err != nil {
		if isNotFound(err) {
			return refreshRecord{}, model.ErrNoRows
		}
		return refreshRecord{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return refreshRecord{}, model.ErrNoRows
	}
	var rec refreshRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return refreshRecord{}, fmt.Errorf("auth: decode refresh record: %w", err)
	}
	if rec.UserID == 0 {
		return refreshRecord{}, model.ErrNoRows
	}
	return rec, nil
}

// refreshIndex 读取用户在役刷新令牌哈希列表。
func (s *ServiceImpl) refreshIndex(ctx context.Context, userID uint64) []string {
	raw, err := s.st.Settings().Get(ctx, fmt.Sprintf(refreshIndexKeyFmt, userID))
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var hashes []string
	if err := json.Unmarshal([]byte(raw), &hashes); err != nil {
		return nil
	}
	return hashes
}

// setRefreshIndex 覆盖写入用户在役刷新令牌哈希列表。
func (s *ServiceImpl) setRefreshIndex(ctx context.Context, userID uint64, hashes []string) error {
	if hashes == nil {
		hashes = []string{}
	}
	raw, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	return s.st.Settings().Set(ctx, fmt.Sprintf(refreshIndexKeyFmt, userID), string(raw))
}

// indexRefreshAdd 把新哈希加入索引（已存在则不重复）。
func (s *ServiceImpl) indexRefreshAdd(ctx context.Context, userID uint64, hash string) error {
	hashes := s.refreshIndex(ctx, userID)
	for _, h := range hashes {
		if h == hash {
			return nil
		}
	}
	hashes = append(hashes, hash)
	return s.setRefreshIndex(ctx, userID, hashes)
}

// indexRefreshRemove 从索引移除哈希（轮换/登出后旧令牌不再出现在役集合）。
func (s *ServiceImpl) indexRefreshRemove(ctx context.Context, userID uint64, hash string) error {
	hashes := s.refreshIndex(ctx, userID)
	kept := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if h != hash {
			kept = append(kept, h)
		}
	}
	return s.setRefreshIndex(ctx, userID, kept)
}

// Refresh 轮换刷新令牌；检测到已吊销令牌被再次使用则判定重放，吊销该用户全部刷新令牌。
func (s *ServiceImpl) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	plain := strings.TrimSpace(refreshToken)
	if plain == "" {
		return Tokens{}, model.Unauthorized("缺少刷新令牌")
	}
	hash := hashRefreshToken(plain)
	rec, err := s.loadRefreshRecord(ctx, hash)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			return Tokens{}, model.Unauthorized("刷新令牌无效")
		}
		return Tokens{}, model.Internal(err)
	}
	if rec.RevokedAt != nil {
		// 重放：该令牌已轮换/注销后又被使用 → 视为凭据泄露，全端下线。
		if err := s.revokeAllRefresh(ctx, rec.UserID); err != nil {
			s.log.Error("revoke all refresh tokens after replay failed",
				slog.Uint64("user_id", rec.UserID),
				slog.String("err", err.Error()))
		}
		s.log.Warn("refresh token replay detected, all sessions revoked",
			slog.Uint64("user_id", rec.UserID),
			slog.String("token_hash", observability.MaskKey(hash)))
		return Tokens{}, model.Unauthorized("刷新令牌已失效，请重新登录")
	}
	now := s.now()
	if !now.Before(rec.ExpiresAt) {
		rec.RevokedAt = &now
		_ = s.saveRefreshRecord(ctx, hash, rec)
		_ = s.indexRefreshRemove(ctx, rec.UserID, hash)
		return Tokens{}, model.NewError(401, model.ErrTokenExpired, "刷新令牌已过期，请重新登录")
	}

	user, err := s.st.Users().GetByID(ctx, rec.UserID)
	if err != nil {
		if isNotFound(err) {
			return Tokens{}, model.Unauthorized("用户不存在")
		}
		return Tokens{}, model.Internal(err)
	}
	if !user.Active() {
		return Tokens{}, model.Forbidden("账号已被停用")
	}

	// 轮换：旧记录置 revoked_at，写入新记录并更新索引。
	rec.RevokedAt = &now
	if err := s.saveRefreshRecord(ctx, hash, rec); err != nil {
		return Tokens{}, model.Internal(err)
	}
	if err := s.indexRefreshRemove(ctx, rec.UserID, hash); err != nil {
		return Tokens{}, model.Internal(err)
	}
	return s.issueSession(ctx, user, user.Group)
}

// revokeAllRefresh 吊销某用户全部刷新令牌（改密、重放检测、强制下线）。
func (s *ServiceImpl) revokeAllRefresh(ctx context.Context, userID uint64) error {
	hashes := s.refreshIndex(ctx, userID)
	now := s.now()
	var firstErr error
	for _, hash := range hashes {
		rec, err := s.loadRefreshRecord(ctx, hash)
		if err != nil {
			if errors.Is(err, model.ErrNoRows) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if rec.RevokedAt != nil {
			continue
		}
		rec.RevokedAt = &now
		if err := s.saveRefreshRecord(ctx, hash, rec); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := s.setRefreshIndex(ctx, userID, nil); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Logout 吊销给定刷新令牌（幂等：令牌不存在也返回成功）。
func (s *ServiceImpl) Logout(ctx context.Context, refreshToken string) error {
	plain := strings.TrimSpace(refreshToken)
	if plain == "" {
		return nil
	}
	hash := hashRefreshToken(plain)
	rec, err := s.loadRefreshRecord(ctx, hash)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			return nil
		}
		return model.Internal(err)
	}
	if rec.RevokedAt != nil {
		return nil
	}
	now := s.now()
	rec.RevokedAt = &now
	if err := s.saveRefreshRecord(ctx, hash, rec); err != nil {
		return model.Internal(err)
	}
	if err := s.indexRefreshRemove(ctx, rec.UserID, hash); err != nil {
		return model.Internal(err)
	}
	return nil
}

// ParseSession 解析控制面访问令牌：签名 → 过期 → jti 黑名单 → 用户 → 分组。
func (s *ServiceImpl) ParseSession(ctx context.Context, accessToken string) (*Principal, error) {
	claims, err := parseClaims(s.jwtSecret, accessToken, s.now())
	if err != nil {
		if errors.Is(err, errTokenExpired) {
			return nil, model.NewError(401, model.ErrTokenExpired, "会话已过期，请刷新令牌")
		}
		return nil, model.Unauthorized("会话令牌无效")
	}
	if claims.JTI != "" {
		if _, ok := s.cache.Get(ctx, fmt.Sprintf(jtiBlacklistKeyFmt, claims.JTI)); ok {
			return nil, model.Unauthorized("会话已被吊销")
		}
	}
	user, err := s.st.Users().GetByUUID(ctx, claims.Subject)
	if err != nil {
		if isNotFound(err) {
			return nil, model.Unauthorized("会话令牌无效")
		}
		return nil, model.Internal(err)
	}
	if user == nil || user.DeletedAt != nil {
		return nil, model.Unauthorized("会话令牌无效")
	}
	if user.Status != model.UserStatusActive {
		return nil, model.Forbidden("账号已被停用")
	}
	groupName := claims.Group
	if groupName == "" {
		groupName = user.Group
	}
	group, err := s.LoadUserGroup(ctx, groupName)
	if err != nil {
		group = defaultGroup(groupName)
	}
	ratio := group.Ratio
	if ratio <= 0 {
		ratio = 1.0
	}
	return &Principal{
		User:   user,
		Group:  group,
		Ratio:  ratio,
		Scopes: nil,
		StepUp: false,
	}, nil
}

// ChangePassword 校验旧密码 → 更新哈希 → 吊销该用户全部刷新令牌。
func (s *ServiceImpl) ChangePassword(ctx context.Context, userID uint64, oldPw, newPw string) error {
	if oldPw == "" || newPw == "" {
		return model.BadRequest("旧密码与新密码不能为空")
	}
	if err := validatePassword(newPw); err != nil {
		return err
	}
	if oldPw == newPw {
		return model.BadRequest("新密码不能与旧密码相同")
	}
	user, err := s.st.Users().GetByID(ctx, userID)
	if err != nil {
		if isNotFound(err) {
			return model.NotFound("用户不存在")
		}
		return model.Internal(err)
	}
	if user.PasswordHash == nil || !security.VerifyPassword(*user.PasswordHash, oldPw) {
		return model.Unauthorized("旧密码错误")
	}
	if strings.Contains(strings.ToLower(newPw), strings.ToLower(user.Username)) {
		return model.BadRequest("密码不能包含用户名").WithParam("password")
	}
	hash, err := security.HashPassword(newPw)
	if err != nil {
		return model.Internal(err)
	}
	user.PasswordHash = &hash
	if err := s.st.Users().Update(ctx, user); err != nil {
		return model.Internal(err)
	}
	if err := s.revokeAllRefresh(ctx, userID); err != nil {
		// 改密成功但吊销失败：返回错误，调用方应提示重新登录（fail-visible）。
		s.log.Error("revoke refresh tokens after password change failed",
			slog.Uint64("user_id", userID),
			slog.String("err", err.Error()))
		return model.Internal(err)
	}
	s.log.Info("password changed", slog.Uint64("user_id", userID))
	return nil
}

// ---------------------------------------------------------------- API Key 管理

// CreateToken 创建 API Key：明文仅返回一次，库中只存哈希与前缀。
func (s *ServiceImpl) CreateToken(ctx context.Context, in TokenCreateInput) (*TokenCreateResult, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, model.BadRequest("令牌名称不能为空").WithParam("name")
	}
	if utf8.RuneCountInString(name) > maxTokenNameLn {
		return nil, model.BadRequest("令牌名称过长").WithParam("name")
	}
	// 配额上限：-1（无限）或 >= 0；其它负值一律拒绝，避免「负额度」绕过额度检查。
	if in.QuotaLimit < -1 {
		return nil, model.BadRequest("quota_limit 必须为 -1（无限）或 >= 0").WithParam("quota_limit")
	}
	if in.RateLimitQPS < 0 {
		return nil, model.BadRequest("rate_limit_qps 不能为负数").WithParam("rate_limit_qps")
	}
	if in.AllowedIPs != nil {
		if err := validateCIDRList(in.AllowedIPs); err != nil {
			return nil, err
		}
	}
	now := s.now()
	if in.ExpiresAt != nil && !now.Before(*in.ExpiresAt) {
		return nil, model.BadRequest("过期时间必须晚于当前时间").WithParam("expires_at")
	}
	if _, err := s.st.Users().GetByID(ctx, in.UserID); err != nil {
		if isNotFound(err) {
			return nil, model.NotFound("用户不存在")
		}
		return nil, model.Internal(err)
	}

	var group *string
	if in.Group != nil {
		g := strings.TrimSpace(*in.Group)
		if g != "" {
			group = &g
		}
	}

	plain, prefix, hash, err := security.NewAPIKey(s.pepper)
	if err != nil {
		return nil, model.Internal(err)
	}
	uuid, err := newUUIDv4()
	if err != nil {
		return nil, model.Internal(err)
	}
	tok := &model.Token{
		UUID:          uuid,
		UserID:        in.UserID,
		Name:          name,
		KeyPrefix:     prefix,
		KeyHash:       hash,
		Group:         group,
		Status:        model.TokenStatusActive,
		QuotaLimit:    in.QuotaLimit,
		QuotaUsed:     0,
		RateLimitQPS:  in.RateLimitQPS,
		ExpiresAt:     in.ExpiresAt,
		AllowedModels: in.AllowedModels,
		AllowedIPs:    in.AllowedIPs,
	}
	if err := s.st.Tokens().Create(ctx, tok); err != nil {
		if errors.Is(err, model.ErrDuplicate) {
			return nil, model.Conflict("令牌哈希冲突，请重试")
		}
		return nil, model.Internal(err)
	}
	s.log.Info("api token created",
		slog.Uint64("user_id", in.UserID),
		slog.String("token_uuid", tok.UUID),
		slog.String("key_prefix", prefix))
	return &TokenCreateResult{Token: tok, Plain: plain}, nil
}

// RotateToken 轮换 API Key：校验归属 → 新 key → 重置已用额度 → 返回新明文。
func (s *ServiceImpl) RotateToken(ctx context.Context, userID uint64, tokenUUID string) (string, error) {
	uuid := strings.TrimSpace(tokenUUID)
	if uuid == "" {
		return "", model.BadRequest("令牌 ID 不能为空")
	}
	tok, err := s.st.Tokens().GetByUUID(ctx, uuid)
	if err != nil {
		if isNotFound(err) {
			return "", model.NotFound("令牌不存在")
		}
		return "", model.Internal(err)
	}
	if tok == nil || tok.DeletedAt != nil {
		return "", model.NotFound("令牌不存在")
	}
	// 对象级鉴权：非本人令牌一律 403（不区分存在性以外的信息）。
	if tok.UserID != userID {
		return "", model.Forbidden("无权操作该令牌")
	}

	plain, prefix, hash, err := security.NewAPIKey(s.pepper)
	if err != nil {
		return "", model.Internal(err)
	}
	tok.KeyHash = hash
	tok.KeyPrefix = prefix
	tok.QuotaUsed = 0
	tok.Status = model.TokenStatusActive
	tok.AccessedAt = nil
	if err := s.st.Tokens().Update(ctx, tok); err != nil {
		return "", model.Internal(err)
	}
	s.log.Info("api token rotated",
		slog.Uint64("user_id", userID),
		slog.String("token_uuid", tok.UUID),
		slog.String("key_prefix", prefix))
	return plain, nil
}

// ---------------------------------------------------------------- 分组

// LoadUserGroup 读取分组倍率与限额：缓存优先 → settings JSON → 内置表。
func (s *ServiceImpl) LoadUserGroup(ctx context.Context, name string) (model.UserGroup, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = defaultGroupName
	}
	cacheKey := fmt.Sprintf(groupCacheKeyFmt, key)
	if raw, ok := s.cache.Get(ctx, cacheKey); ok {
		var cached model.UserGroup
		if err := json.Unmarshal(raw, &cached); err == nil && cached.Ratio > 0 {
			return cached, nil
		}
	}

	group, err := s.loadGroupFromSettings(ctx, key)
	if err != nil {
		// 读不到（无该键 / JSON 非法 / store 报错）→ 内置表兜底。
		group = defaultGroup(key)
	}
	if group.Ratio <= 0 {
		group.Ratio = 1.0
	}
	if group.Name == "" {
		group.Name = key
	}
	if raw, err := json.Marshal(group); err == nil {
		s.cache.Set(ctx, cacheKey, raw, s.groupTTL)
	}
	return group, nil
}

// loadGroupFromSettings 从 settings 的 usergroup:{name} 读取分组 JSON。
func (s *ServiceImpl) loadGroupFromSettings(ctx context.Context, name string) (model.UserGroup, error) {
	raw, err := s.st.Settings().Get(ctx, fmt.Sprintf(settingsGroupKeyFmt, name))
	if err != nil {
		return model.UserGroup{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return model.UserGroup{}, model.ErrNoRows
	}
	var group model.UserGroup
	if err := json.Unmarshal([]byte(raw), &group); err != nil {
		return model.UserGroup{}, fmt.Errorf("auth: decode user group %q: %w", name, err)
	}
	if group.Name == "" {
		group.Name = name
	}
	return group, nil
}

// defaultGroup 返回内置分组；未知名回落到 default 倍率 1.0（保留 name 以便追踪）。
func defaultGroup(name string) model.UserGroup {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = defaultGroupName
	}
	if g, ok := builtinGroups[key]; ok {
		return g
	}
	return model.UserGroup{
		Name:        key,
		DisplayName: key,
		Ratio:       1.0,
		IsDefault:   true,
	}
}

// ---------------------------------------------------------------- step-up

// principalKey ctx 中 Principal 的键（用于 VerifyStepUp 核对票据归属）。
type principalKey struct{}

// WithPrincipal 把已鉴权 Principal 挂到 ctx。
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFromContext 取 ctx 中的 Principal，未挂载返回 nil。
func PrincipalFromContext(ctx context.Context) *Principal {
	if ctx == nil {
		return nil
	}
	if p, ok := ctx.Value(principalKey{}).(*Principal); ok {
		return p
	}
	return nil
}

// IssueStepUp 签发 step-up 票据（敏感操作二次验证）。
// 校验规则（RFC 6238，30s 步长 / 6 位 / ±1 时间窗）：
//   - 未绑定 TOTP：空码仍按「仅校验当前会话」的兼容路径发票据；传 6 位码返回 400（提示先绑定）；
//   - 已绑定 TOTP：必须携带动态码，码错误 401；同一码在 90s 内只可使用一次（防重放，重放 401）；
//   - 码格式非法（非 6 位数字）：400。
//
// 成功后沿用既有票据逻辑：随机票据 → cache（键 gh:stepup:{ticket}，TTL = step_up_ttl）。
func (s *ServiceImpl) IssueStepUp(ctx context.Context, accessToken, totpCode string) (string, error) {
	principal, err := s.ParseSession(ctx, accessToken)
	if err != nil {
		return "", err
	}
	if principal == nil || principal.User == nil {
		return "", model.Unauthorized("会话无效")
	}
	userID := principal.User.ID

	rec, recErr := s.loadTOTPRecord(ctx, userID)
	if recErr != nil && !errors.Is(recErr, model.ErrNoRows) {
		return "", model.Internal(recErr)
	}
	bound := recErr == nil && rec.Enabled && rec.Secret != ""

	code := strings.TrimSpace(totpCode)
	if !bound && code == "" {
		// 兼容路径：未绑定 TOTP 的账号仅校验当前会话即可获得票据（是否强制绑定由上层策略决定）。
		return s.issueStepUpTicket(ctx, userID)
	}
	if !bound {
		return "", model.BadRequest("尚未绑定 TOTP，请先在安全设置中完成绑定").WithParam("totp_code")
	}
	if code == "" {
		// 已绑定却传空码：绝不降级放行，否则二次验证形同虚设。
		return "", model.Unauthorized("该账号已启用 TOTP，必须提供动态验证码").WithParam("totp_code")
	}
	if len(code) != 6 || !isDigits(code) {
		return "", model.BadRequest("TOTP 验证码必须为 6 位数字").WithParam("totp_code")
	}

	// 防同码重放：±1 窗内同一动态码只能成功使用一次（TTL 90s 覆盖最长窗口）。
	usedKey := fmt.Sprintf(totpUsedKeyFmt, userID, code)
	if _, ok := s.cache.Get(ctx, usedKey); ok {
		return "", model.Unauthorized("该验证码已被使用，请使用验证器的下一个动态码")
	}
	if !VerifyTOTP(rec.Secret, code, s.now()) {
		return "", model.Unauthorized("TOTP 验证码错误")
	}
	s.cache.Set(ctx, usedKey, []byte("1"), totpUsedTTL)

	return s.issueStepUpTicket(ctx, userID)
}

// issueStepUpTicket 生成一次性 step-up 票据并登记到 cache（与用户绑定）。
func (s *ServiceImpl) issueStepUpTicket(ctx context.Context, userID uint64) (string, error) {
	ticket, err := security.RandomToken(stepUpTicketBytes)
	if err != nil {
		return "", model.Internal(err)
	}
	s.cache.Set(ctx, fmt.Sprintf(stepUpKeyFmt, ticket),
		[]byte(strconv.FormatUint(userID, 10)), s.stepUpTTL)
	return ticket, nil
}

// RevokeSession 把访问令牌的 jti 写入黑名单，使其立即失效（登出、改密）。
// TTL 取令牌剩余有效期（exp - now）；令牌已过期时无需写黑名单，幂等返回 nil。
// 说明：auth.Service 已冻结、无法新增方法，本方法由 httpapi 通过类型断言调用。
func (s *ServiceImpl) RevokeSession(ctx context.Context, accessToken string) error {
	raw := strings.TrimSpace(accessToken)
	if raw == "" {
		return model.Unauthorized("缺少访问令牌")
	}
	now := s.now()
	claims, err := parseClaims(s.jwtSecret, raw, now)
	if err != nil {
		if errors.Is(err, errTokenExpired) {
			return nil // 已过期的令牌本就不被接受，无需再吊销
		}
		return model.Unauthorized("会话令牌无效")
	}
	if claims.JTI == "" {
		return nil // 无 jti 的旧格式令牌无法定位，按幂等处理
	}
	ttl := time.Unix(claims.ExpiresAt, 0).Sub(now)
	if ttl <= 0 {
		return nil
	}
	s.cache.Set(ctx, fmt.Sprintf(jtiBlacklistKeyFmt, claims.JTI), []byte("1"), ttl)
	s.log.Info("session revoked",
		slog.Uint64("user_id", claims.UserID),
		slog.String("jti", observability.MaskKey(claims.JTI)),
		slog.Int64("ttl_seconds", int64(ttl.Seconds())))
	return nil
}

// ---------------------------------------------------------------- TOTP 绑定

// totpRecord TOTP 绑定状态。存储位置：Settings 键 totp:{userID}（JSON）。
// 选择依据：model.User 没有 TOTP 字段且 model 已冻结，按 CONTRACTS v1.1 第 6 条用 Settings 承载；
// 该键只包含用户自助安全的非资金数据，不涉及冻结表的字段变更。
type totpRecord struct {
	Secret    string    `json:"secret"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

// loadTOTPRecord 读取 TOTP 绑定记录；未绑定返回 model.ErrNoRows。
func (s *ServiceImpl) loadTOTPRecord(ctx context.Context, userID uint64) (totpRecord, error) {
	raw, err := s.st.Settings().Get(ctx, fmt.Sprintf(totpSettingsKeyFmt, userID))
	if err != nil {
		if isNotFound(err) {
			return totpRecord{}, model.ErrNoRows
		}
		return totpRecord{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return totpRecord{}, model.ErrNoRows
	}
	var rec totpRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return totpRecord{}, fmt.Errorf("auth: decode totp record of user %d: %w", userID, err)
	}
	if rec.Secret == "" && !rec.Enabled {
		return totpRecord{}, model.ErrNoRows
	}
	return rec, nil
}

// saveTOTPRecord 覆盖写入 TOTP 绑定记录。
func (s *ServiceImpl) saveTOTPRecord(ctx context.Context, userID uint64, rec totpRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.st.Settings().Set(ctx, fmt.Sprintf(totpSettingsKeyFmt, userID), string(raw))
}

// EnableTOTP 为用户绑定（或轮换）TOTP 密钥并置为启用。
// 密钥格式非法返回 400；用户不存在返回 404。调用方必须先完成一次动态码校验。
// 该方法是 ServiceImpl 的扩展方法（auth.Service 冻结，不能新增接口方法）。
func (s *ServiceImpl) EnableTOTP(ctx context.Context, userID uint64, secret string) error {
	if userID == 0 {
		return model.BadRequest("用户 ID 不能为空")
	}
	norm, err := normalizeTOTPSecret(secret)
	if err != nil {
		return model.BadRequest("TOTP 密钥格式非法（需 base32 编码，至少 80 bit）").WithParam("secret")
	}
	if _, err := s.st.Users().GetByID(ctx, userID); err != nil {
		if isNotFound(err) {
			return model.NotFound("用户不存在")
		}
		return model.Internal(err)
	}

	rec := totpRecord{CreatedAt: s.now().UTC()}
	if old, lerr := s.loadTOTPRecord(ctx, userID); lerr == nil {
		if !old.CreatedAt.IsZero() {
			rec.CreatedAt = old.CreatedAt
		}
	} else if !errors.Is(lerr, model.ErrNoRows) {
		return model.Internal(lerr)
	}
	rec.Secret = norm
	rec.Enabled = true
	if err := s.saveTOTPRecord(ctx, userID, rec); err != nil {
		return model.Internal(err)
	}
	// 注意：密钥绝不写日志，只记录动作与用户。
	s.log.Info("totp enabled", slog.Uint64("user_id", userID))
	return nil
}

// DisableTOTP 关闭 TOTP 并清空密钥（幂等：未绑定时直接返回成功）。
// 该方法是 ServiceImpl 的扩展方法（auth.Service 冻结，不能新增接口方法）。
func (s *ServiceImpl) DisableTOTP(ctx context.Context, userID uint64) error {
	if userID == 0 {
		return model.BadRequest("用户 ID 不能为空")
	}
	rec, err := s.loadTOTPRecord(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			return nil
		}
		return model.Internal(err)
	}
	rec.Secret = ""
	rec.Enabled = false
	rec.CreatedAt = s.now().UTC()
	if err := s.saveTOTPRecord(ctx, userID, rec); err != nil {
		return model.Internal(err)
	}
	s.log.Info("totp disabled", slog.Uint64("user_id", userID))
	return nil
}

// TOTPStatus 查询绑定状态；未绑定返回 (false, "", nil)。
// 密钥仅在服务内部使用，HTTP 层不得把它回显给客户端。
// 该方法是 ServiceImpl 的扩展方法（auth.Service 冻结，不能新增接口方法）。
func (s *ServiceImpl) TOTPStatus(ctx context.Context, userID uint64) (bool, string, error) {
	rec, err := s.loadTOTPRecord(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrNoRows) {
			return false, "", nil
		}
		return false, "", model.Internal(err)
	}
	return rec.Enabled && rec.Secret != "", rec.Secret, nil
}

// VerifyStepUp 校验 step-up 票据是否有效；若 ctx 已挂 Principal 则同时核对用户归属。
func (s *ServiceImpl) VerifyStepUp(ctx context.Context, ticket string) error {
	t := strings.TrimSpace(ticket)
	if t == "" {
		return model.Unauthorized("缺少 step-up 票据")
	}
	raw, ok := s.cache.Get(ctx, fmt.Sprintf(stepUpKeyFmt, t))
	if !ok {
		return model.Unauthorized("step-up 票据无效或已过期")
	}
	uid, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil {
		return model.Unauthorized("step-up 票据无效或已过期")
	}
	if p := PrincipalFromContext(ctx); p != nil && p.User != nil && p.User.ID != uid {
		return model.Forbidden("step-up 票据与当前用户不匹配")
	}
	return nil
}

// ---------------------------------------------------------------- 校验工具

// validateUsername 校验用户名格式与长度。
func validateUsername(name string) error {
	if utf8.RuneCountInString(name) < minUsernameLen || len(name) > maxUsernameLen {
		return model.BadRequest("用户名长度需为 3–64 个字符").WithParam("username")
	}
	if !usernamePattern.MatchString(name) {
		return model.BadRequest("用户名只能包含字母、数字、下划线与连字符，且以字母或数字开头").WithParam("username")
	}
	return nil
}

// validateEmail 校验邮箱格式与长度（RFC 5322 简化解析）。
func validateEmail(email string) error {
	if len(email) > maxEmailLen {
		return model.BadRequest("邮箱过长").WithParam("email")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email, "@") {
		return model.BadRequest("邮箱格式非法").WithParam("email")
	}
	return nil
}

// validatePassword 校验密码长度与弱口令。
func validatePassword(pw string) error {
	n := utf8.RuneCountInString(pw)
	if n < minPasswordLen {
		return model.BadRequest("密码至少 8 个字符").WithParam("password")
	}
	if len(pw) > maxPasswordLen {
		return model.BadRequest("密码不能超过 128 字节").WithParam("password")
	}
	if isWeakPassword(pw) {
		return model.BadRequest("密码过于简单，请更换更复杂的密码").WithParam("password")
	}
	return nil
}

// isWeakPassword 弱口令判定：黑名单命中、纯数字、单字符重复。
func isWeakPassword(pw string) bool {
	lower := strings.ToLower(strings.TrimSpace(pw))
	if _, bad := weakPasswords[lower]; bad {
		return true
	}
	if isDigits(lower) {
		return true
	}
	if len(lower) > 0 {
		repeated := true
		for i := 1; i < len(lower); i++ {
			if lower[i] != lower[0] {
				repeated = false
				break
			}
		}
		if repeated {
			return true
		}
	}
	return false
}

// isDigits 判断是否全部为 ASCII 数字。
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseCounter 解析缓存中的计数器值（非法按 0）。
func parseCounter(raw []byte) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// isNotFound 归一 store 的「未找到」错误（契约用 model.ErrNoRows，兼容 database/sql）。
func isNotFound(err error) bool {
	return errors.Is(err, model.ErrNoRows) || errors.Is(err, sql.ErrNoRows)
}
