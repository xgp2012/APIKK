package httpapi

// 本文件放跨 handler 的公共业务逻辑（不写 SQL、不写事务）：
//   - 列表响应包装与分页参数解析；
//   - 金额换算（元 ↔ 微元，严格十进制，绝不走 float 乘法）；
//   - 首充/阶梯赠送策略与纯函数 calcCredit（plan D-05，settings 键可覆盖）；
//   - 订单号与卡密码的生成/规范化/哈希；
//   - 审计写入（fail-closed，ADR-004）；
//   - 包级单例缓存（pepper）与依赖就绪守卫、对象级归属校验。

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
)

// 分页默认值与上限。
const (
	defaultPageSize = 20
	maxPageSize     = 100
)

// 金额基准：1 CNY = 1_000_000 微元（model 层约定）。
const microPerYuanUnit int64 = 1_000_000

// 单笔充值金额上下限（元）。上限防止误输入把额度打爆并绕过对账。
const (
	minRechargeYuan = 1
	maxRechargeYuan = 50000
)

// listBody 列表响应体：{"data": [...], "total": n}（CONTRACTS 第 4 节约定）。
type listBody struct {
	Data  any   `json:"data"`
	Total int64 `json:"total"`
}

// writeList 写列表响应；data 为 nil 时输出空数组而不是 null（前端不必判空）。
func writeList(w http.ResponseWriter, data any, total int64) {
	if data == nil {
		data = []any{}
	}
	writeJSON(w, http.StatusOK, listBody{Data: data, Total: total})
}

// pageParams 分页参数。
type pageParams struct {
	Limit  int
	Offset int
	Page   int
}

// parsePage 解析 ?page=1&page_size=20。超上限截断而不是报错（后台表格翻页容忍度优先）。
func parsePage(r *http.Request) (pageParams, error) {
	page := queryInt(r, "page", 1)
	if page < 1 {
		return pageParams{}, model.BadRequest("page 必须 >= 1").WithParam("page")
	}
	size := queryInt(r, "page_size", defaultPageSize)
	if size < 1 {
		return pageParams{}, model.BadRequest("page_size 必须 >= 1").WithParam("page_size")
	}
	if size > maxPageSize {
		size = maxPageSize
	}
	return pageParams{Limit: size, Offset: (page - 1) * size, Page: page}, nil
}

// queryInt 读取整数查询参数（非法或空返回默认值）。
func queryInt(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

// queryString 读取字符串查询参数（已 trim）。
func queryString(r *http.Request, key string) string {
	return strings.TrimSpace(r.URL.Query().Get(key))
}

// parseTimeParam 解析时间参数：RFC3339 或 2006-01-02（按 UTC 日界）。
func parseTimeParam(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		u := t.UTC()
		return &u, nil
	}
	return nil, model.BadRequest("时间格式非法，需为 RFC3339 或 YYYY-MM-DD: " + raw)
}

// parseTimeRange 解析统一的 from/to 区间（from 含、to 不含）。
func parseTimeRange(r *http.Request) (from, to *time.Time, err error) {
	if from, err = parseTimeParam(queryString(r, "from")); err != nil {
		return nil, nil, err
	}
	if to, err = parseTimeParam(queryString(r, "to")); err != nil {
		return nil, nil, err
	}
	if from != nil && to != nil && !to.After(*from) {
		return nil, nil, model.BadRequest("to 必须晚于 from")
	}
	return from, to, nil
}

// microPerYuan 返回配置的「每元微元数」。
func (s *Server) microPerYuan() int64 {
	if s.Cfg != nil && s.Cfg.Billing.MicroPerYuan > 0 {
		return s.Cfg.Billing.MicroPerYuan
	}
	return microPerYuanUnit
}

// yuanAmount 兼容 JSON 数字与 JSON 字符串两种金额写法。
// 前端为避免浮点精度问题常用字符串（"100.00"）；两者都必须走同一条解析路径。
type yuanAmount string

// UnmarshalJSON 实现 json.Unmarshaler。
func (y *yuanAmount) UnmarshalJSON(b []byte) error {
	raw := strings.TrimSpace(string(b))
	if raw == "" || raw == "null" {
		*y = ""
		return nil
	}
	if strings.HasPrefix(raw, `"`) {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*y = yuanAmount(strings.TrimSpace(s))
		return nil
	}
	*y = yuanAmount(raw)
	return nil
}

// parseYuanMicro 把「元」文本严格换算为微元。
// 采用整数/小数分段，避免 float64 乘 1e6 的舍入误差（例如 10.00 → 9999999）。
func parseYuanMicro(raw string, perYuan int64) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("金额为空")
	}
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if strings.HasPrefix(s, "-") {
		return 0, errors.New("金额不能为负")
	}
	if perYuan <= 0 {
		perYuan = microPerYuanUnit
	}
	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
		if fracPart == "" || strings.Contains(fracPart, ".") {
			return 0, fmt.Errorf("金额格式非法: %q", raw)
		}
	}
	if intPart == "" {
		intPart = "0"
	}
	if !allDigits(intPart) || (fracPart != "" && !allDigits(fracPart)) {
		return 0, fmt.Errorf("金额含非数字字符: %q", raw)
	}
	if len(fracPart) > 6 {
		return 0, fmt.Errorf("金额最多 6 位小数: %q", raw)
	}
	units, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("金额超出范围: %q", raw)
	}
	if units > (math.MaxInt64-perYuan)/perYuan {
		return 0, fmt.Errorf("金额超出范围: %q", raw)
	}
	frac := fracPart
	if frac == "" {
		frac = "0"
	}
	frac += strings.Repeat("0", 6-len(frac))
	fracVal, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("金额小数非法: %q", raw)
	}
	return units*perYuan + fracVal, nil
}

// microToYuan 微元 → 元字符串（两位小数，纯整数运算）。
func microToYuan(micro int64) string {
	sign := ""
	if micro < 0 {
		sign, micro = "-", -micro
	}
	units := micro / microPerYuanUnit
	frac := micro % microPerYuanUnit
	return fmt.Sprintf("%s%d.%02d", sign, units, frac/10000)
}

// allDigits 判断是否全为 ASCII 数字（且非空）。
func allDigits(s string) bool {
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

// ---------------------------------------------------------------- 赠送策略

// bonusTier 阶梯赠送档位。
type bonusTier struct {
	MinMicro   int64 `json:"min_micro"`
	BonusMicro int64 `json:"bonus_micro"`
}

// bonusPolicy 充值赠送策略（settings 键 recharge:bonus 的 JSON 结构）。
type bonusPolicy struct {
	FirstChargeBps int32       `json:"first_charge_bps"`
	Tiers          []bonusTier `json:"tiers"`
}

// defaultBonusPolicy 内置默认策略（plan D-05）：
// 首充 +10%（1000 bps）；满 100 元送 15 元；满 500 元送 100 元。
func defaultBonusPolicy() bonusPolicy {
	return bonusPolicy{
		FirstChargeBps: 1000,
		Tiers: []bonusTier{
			{MinMicro: 100 * microPerYuanUnit, BonusMicro: 15 * microPerYuanUnit},
			{MinMicro: 500 * microPerYuanUnit, BonusMicro: 100 * microPerYuanUnit},
		},
	}
}

// normalized 归一化策略：负值置零、阶梯按门槛升序（后台乱序录入不会取错档）。
func (p bonusPolicy) normalized() bonusPolicy {
	if p.FirstChargeBps < 0 {
		p.FirstChargeBps = 0
	}
	if p.FirstChargeBps > 10000 {
		p.FirstChargeBps = 10000
	}
	out := make([]bonusTier, 0, len(p.Tiers))
	for _, t := range p.Tiers {
		if t.MinMicro <= 0 || t.BonusMicro <= 0 {
			continue
		}
		out = append(out, t)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].MinMicro < out[j-1].MinMicro; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	p.Tiers = out
	return p
}

// bonusFor 计算赠送额：返回（首充赠送, 阶梯赠送）。
// 阶梯只取「满足金额门槛的最高一档」，不累加（避免 500 元同时拿 15 + 100）。
func (p bonusPolicy) bonusFor(amountMicro int64, isFirstCharge bool) (first, tier int64) {
	if amountMicro <= 0 {
		return 0, 0
	}
	if isFirstCharge && p.FirstChargeBps > 0 {
		first = amountMicro / 10000 * int64(p.FirstChargeBps)
	}
	for _, t := range p.Tiers {
		if amountMicro >= t.MinMicro {
			tier = t.BonusMicro
		}
	}
	return first, tier
}

// calcCredit 按内置 D-05 策略计算到账额度（微元）。纯函数，便于表驱动单测。
//
// 规则：credit = amount + firstBonus + tierBonus
//   - firstBonus：仅首充，amount × first_charge_bps / 10000（向下取整，不多发）；
//   - tierBonus：满足 amount >= min_micro 的最高一档 bonus_micro（只取一档）；
//   - 两者可叠加（D-05 的「首充 +10%」与「满 100 送 15」是两套独立优惠）。
//
// 例：首充 100 元 → 100 + 10 + 15 = 125 元额度；非首充 100 元 → 115 元；
// 首充 500 元 → 500 + 50 + 100 = 650 元；首充 50 元 → 50 + 5 = 55 元（未达阶梯）。
func calcCredit(amountMicro int64, isFirstCharge bool) int64 {
	return calcCreditWith(amountMicro, isFirstCharge, defaultBonusPolicy())
}

// calcCreditWith 按给定策略计算到账额度（微元）。
func calcCreditWith(amountMicro int64, isFirstCharge bool, p bonusPolicy) int64 {
	if amountMicro <= 0 {
		return 0
	}
	first, tier := p.normalized().bonusFor(amountMicro, isFirstCharge)
	return amountMicro + first + tier
}

// parseBonusPolicy 解析 settings 中的策略 JSON。
// 兼容两种存储形态：原始 JSON 对象文本，或「JSON 字符串里套 JSON」（部分 store 实现会把
// settings.v 二次编码成字符串）。
func parseBonusPolicy(raw string) (bonusPolicy, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return bonusPolicy{}, errors.New("策略为空")
	}
	if strings.HasPrefix(raw, `"`) {
		var s string
		if err := json.Unmarshal([]byte(raw), &s); err == nil {
			raw = strings.TrimSpace(s)
		}
	}
	var p bonusPolicy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return bonusPolicy{}, err
	}
	return p.normalized(), nil
}

// loadBonusPolicy 读取充值赠送策略：settings "recharge:bonus"（seed 写入键），
// 回退 "recharge_bonus"（任务书键名），都读不到则用默认 D-05。
func (s *Server) loadBonusPolicy(ctx context.Context) bonusPolicy {
	if s.Store == nil {
		return defaultBonusPolicy()
	}
	for _, key := range []string{"recharge:bonus", "recharge_bonus"} {
		raw, err := s.Store.Settings().Get(ctx, key)
		if err != nil || strings.TrimSpace(raw) == "" {
			continue
		}
		if p, perr := parseBonusPolicy(raw); perr == nil {
			return p
		}
	}
	return defaultBonusPolicy()
}

// ---------------------------------------------------------------- 订单号 / 卡密

// orderNoPrefix 订单号前缀（GH + yyyymmdd + 12 位随机，DDL orders.order_no）。
const orderNoPrefix = "GH"

// orderNoRandLen 订单号随机段长度。
const orderNoRandLen = 12

// codeAlphabet 订单号/卡密随机段字母表（去掉易混字符 0/O/1/I）。
const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// randomAlnum 生成 n 位大写字母数字串（模偏差可忽略）。
func randomAlnum(n int) (string, error) {
	if n <= 0 {
		return "", errors.New("随机长度必须为正")
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, n)
	for i := range buf {
		out[i] = codeAlphabet[int(buf[i])%len(codeAlphabet)]
	}
	return string(out), nil
}

// newOrderNo 生成订单号：GH + yyyymmdd（UTC）+ 12 位随机。
// 用 UTC 而非本地时区：多实例（ADR-002）下同一订单在不同机器生成时日期一致，便于对账。
func newOrderNo(now time.Time) (string, error) {
	rnd, err := randomAlnum(orderNoRandLen)
	if err != nil {
		return "", err
	}
	return orderNoPrefix + now.UTC().Format("20060102") + rnd, nil
}

// 卡密码参数：码面形如 GH-XXXX-XXXX-XXXX。
// 说明：plan 9.2 写作「24 位 GH-XXXX-XXXX-XXXX」，实为「前缀 + 3 段 × 4 位 = 14 位有效字符、
// 含分隔符 17 字符」；此处按码面形态实现，段长/段数集中在常量里，若运营要求更长的有效字符，
// 改 redemptionSegLen 即可（生成、规范化、哈希会同步生效）。
const (
	redemptionPrefix = "GH"
	redemptionSegLen = 4
	redemptionSegs   = 3
)

// genRedemptionCode 生成一次性明文卡密与可读前缀（用于人工核对，不含可逆信息）。
func genRedemptionCode() (plain, prefix string, err error) {
	parts := make([]string, 0, redemptionSegs)
	for i := 0; i < redemptionSegs; i++ {
		seg, err := randomAlnum(redemptionSegLen)
		if err != nil {
			return "", "", err
		}
		parts = append(parts, seg)
	}
	plain = redemptionPrefix + "-" + strings.Join(parts, "-")
	prefix = plain[:len(redemptionPrefix)+1+redemptionSegLen] // 形如 GH-XXXX
	return plain, prefix, nil
}

// normalizeRedemptionCode 规范化卡密：去空白/连字符、转大写，再按标准形态重新分组。
// 用户从聊天工具粘贴时常丢连字符或带空格，规范化后才能命中同一哈希。
func normalizeRedemptionCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(code)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	raw := b.String()
	if raw == "" {
		return ""
	}
	parts := make([]string, 0, redemptionSegs)
	head := ""
	if len(raw) > 2 && strings.HasPrefix(raw, redemptionPrefix) {
		head = redemptionPrefix + "-"
		raw = raw[2:]
	}
	for len(raw) > 0 {
		n := redemptionSegLen
		if len(raw) < n {
			n = len(raw)
		}
		parts = append(parts, raw[:n])
		raw = raw[n:]
	}
	return head + strings.Join(parts, "-")
}

// hashRedemptionCode 计算卡密哈希。
//
// 决策依据（任务要求先读 store 实现再定）：migrations/0001_init.up.sql 中
// redemptions.code_hash 的注释是 sha256(pepper||code)，与 tokens.key_hash 同族；
// 因此这里与 store 侧约定统一使用 security.HashAPIKey(pepper, code)（内部为
// HMAC-SHA256(pepper, key) 的十六进制串，长度 64，正好匹配 CHAR(64)）。
// 若 S1/S2 的 store 实现改为裸 sha256(code)，只需把本函数改为 hex(sha256(normalized))，
// 全仓库只有这一处调用点（批量生成与用户兑换都走它）。
func hashRedemptionCode(pepper, code string) string {
	return security.HashAPIKey(pepper, normalizeRedemptionCode(code))
}

// ---------------------------------------------------------------- 审计

// auditWrite 写审计日志（只追加）。
// 失败返回 error，调用方必须据此拒绝本次操作（ADR-004：审计写失败即拒绝，fail-closed）。
func (s *Server) auditWrite(ctx context.Context, r *http.Request, action, target string, detail any) error {
	if s.Store == nil {
		return model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "存储未装配，无法写审计")
	}
	detailJSON := ""
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return model.Internal(fmt.Errorf("审计明细序列化失败: %w", err))
		}
		detailJSON = string(b)
	}
	var actor *uint64
	if p := PrincipalFrom(ctx); p != nil && p.User != nil {
		id := p.User.ID
		actor = &id
	}
	ip := ""
	if r != nil {
		ip = ClientIP(r)
	}
	rec := &model.AuditLog{
		ActorID:   actor,
		Action:    action,
		Target:    target,
		IP:        ip,
		Detail:    detailJSON,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.Store.Audits().Append(ctx, rec); err != nil {
		return model.Internal(fmt.Errorf("审计写入失败，操作已拒绝（fail-closed）: %w", err))
	}
	return nil
}

// mustAudit 写审计失败时直接输出错误并返回 false，handler 必须立即 return。
func (s *Server) mustAudit(w http.ResponseWriter, r *http.Request, action, target string, detail any) bool {
	if err := s.auditWrite(r.Context(), r, action, target, detail); err != nil {
		writeError(w, err)
		return false
	}
	return true
}

// auditSoft 非资金/非权限类审计（失败只记日志，不阻断业务）。
func (s *Server) auditSoft(ctx context.Context, r *http.Request, action, target string, detail any) {
	if err := s.auditWrite(ctx, r, action, target, detail); err != nil && s.Log != nil {
		s.Log.Error("审计写入失败（非关键路径）", "action", action, "target", target, "err", err.Error())
	}
}

// ---------------------------------------------------------------- 依赖就绪守卫

// storeReady 存储就绪检查。
func (s *Server) storeReady(w http.ResponseWriter) bool {
	if s.Store == nil {
		writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "存储未装配"))
		return false
	}
	return true
}

// authReady 鉴权服务就绪检查。
func (s *Server) authReady(w http.ResponseWriter) bool {
	if s.Auth == nil {
		writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "鉴权服务未装配"))
		return false
	}
	return true
}

// catalogReady 目录服务就绪检查。
func (s *Server) catalogReady(w http.ResponseWriter) bool {
	if s.Catalog == nil {
		writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "模型目录服务未装配"))
		return false
	}
	return true
}

// configReady 配置就绪检查（Server 由 NewServer 构造，正常必非 nil）。
func (s *Server) configReady(w http.ResponseWriter) bool {
	if s.Cfg == nil {
		writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "配置未装配"))
		return false
	}
	return true
}

// ---------------------------------------------------------------- 对象级归属校验（IDOR 防护）

// loadOwnToken 读取令牌并校验归属：不存在 404；属于他人 403（不泄露对方信息）。
func (s *Server) loadOwnToken(ctx context.Context, p *auth.Principal, uuid string) (*model.Token, error) {
	uuid = strings.TrimSpace(uuid)
	if uuid == "" {
		return nil, model.BadRequest("令牌 ID 不能为空")
	}
	tok, err := s.Store.Tokens().GetByUUID(ctx, uuid)
	if err != nil {
		if isNotFound(err) {
			return nil, model.NotFound("令牌不存在")
		}
		return nil, model.Internal(err)
	}
	if tok == nil || tok.DeletedAt != nil {
		return nil, model.NotFound("令牌不存在")
	}
	if p == nil || p.User == nil {
		return nil, model.Unauthorized("会话无效")
	}
	if tok.UserID != p.User.ID {
		return nil, model.Forbidden("无权操作该令牌")
	}
	return tok, nil
}

// loadOwnOrder 读取订单并校验归属：不存在 404；属于他人 403。
func (s *Server) loadOwnOrder(ctx context.Context, p *auth.Principal, orderNo string) (*model.Order, error) {
	orderNo = strings.TrimSpace(orderNo)
	if orderNo == "" {
		return nil, model.BadRequest("订单号不能为空")
	}
	o, err := s.Store.Orders().GetByOrderNo(ctx, orderNo)
	if err != nil {
		if isNotFound(err) {
			return nil, model.NotFound("订单不存在")
		}
		return nil, model.Internal(err)
	}
	if o == nil {
		return nil, model.NotFound("订单不存在")
	}
	if p == nil || p.User == nil {
		return nil, model.Unauthorized("会话无效")
	}
	if o.UserID != p.User.ID {
		return nil, model.Forbidden("无权访问该订单")
	}
	return o, nil
}

// isNotFound 归一 store 层的「未找到」错误（契约用 model.ErrNoRows，兼容其它实现）。
func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, model.ErrNoRows) {
		return true
	}
	var ge *model.GatewayError
	if errors.As(err, &ge) {
		return ge.HTTPStatus == http.StatusNotFound || ge.Code == model.ErrNotFound
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no rows") || strings.Contains(msg, "not found") || strings.Contains(msg, "不存在")
}

// ---------------------------------------------------------------- pepper 单例

var (
	pepperMu    sync.Mutex
	pepperCache = map[*Server]string{}
)

// keyPepper 返回卡密哈希使用的 pepper。
// 来源与 auth.Service 一致：auth.key_pepper_file（32 字节，0600）优先，其次 auth.key_pepper_env。
// 两者都缺失时返回空串：HMAC 会退化为「无密钥哈希」，仍保证同一进程内生成与兑换一致；
// 生产环境必须配置 pepper（auth.NewService 亦要求 32 字节以上），否则卡密哈希可被离线爆破。
func (s *Server) keyPepper() string {
	pepperMu.Lock()
	defer pepperMu.Unlock()
	if v, ok := pepperCache[s]; ok {
		return v
	}
	p := ""
	if s.Cfg != nil {
		if b, err := security.LoadKeyFile(s.Cfg.Auth.KeyPepperFile); err == nil {
			p = string(b)
		} else if envName := strings.TrimSpace(s.Cfg.Auth.KeyPepperEnv); envName != "" {
			p = strings.TrimSpace(os.Getenv(envName))
		}
	}
	pepperCache[s] = p
	return p
}

// siteBaseURL 返回站点根地址（用于回调/跳转链接兜底）。
func (s *Server) siteBaseURL() string {
	if s.Cfg == nil {
		return ""
	}
	for _, v := range []string{s.Cfg.Site.Console, s.Cfg.Site.WWW, s.Cfg.Site.Domain} {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if u, err := url.Parse(v); err == nil && u.Scheme != "" {
			return strings.TrimRight(u.String(), "/")
		}
	}
	return "http://" + strings.TrimSpace(s.Cfg.Site.Domain)
}

// clampInt 把 v 限制在 [lo,hi]。
func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// urlParam 读取 chi 路径参数（无路由上下文时返回空串，便于单测直接调用 handler）。
func urlParam(r *http.Request, key string) string {
	if r == nil {
		return ""
	}
	return chi.URLParam(r, key)
}

// jsonUnmarshalText 解析 settings 等来源的 JSON 文本，
// 兼容「原始 JSON 对象」与「JSON 字符串里套 JSON」两种存储形态。
func jsonUnmarshalText(raw string, dst any) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("空 JSON")
	}
	if strings.HasPrefix(raw, `"`) {
		var s string
		if err := json.Unmarshal([]byte(raw), &s); err == nil {
			raw = strings.TrimSpace(s)
		}
	}
	return json.Unmarshal([]byte(raw), dst)
}

// jsonValid 判断文本是否为合法 JSON。
func jsonValid(raw string) bool { return json.Valid([]byte(raw)) }

// jsonMarshalString 把纯文本编码为 JSON 字符串（用于 settings.v 的 JSON 列）。
func jsonMarshalString(s string) (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// strconvFormatUint 数字格式化（审计 target 用）。
func strconvFormatUint(v uint64) string { return strconv.FormatUint(v, 10) }
