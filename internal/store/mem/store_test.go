package mem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/store"
)

// newTestStore 打开一个全新的内存 store（含种子数据）。
func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), config.Default())
	if err != nil {
		t.Fatalf("打开 mem store 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// newUser 构造一个最小可用用户。
func newUser(username, email, invite string) *model.User {
	u := &model.User{
		UUID:       fmt.Sprintf("uuid-%s", username),
		Username:   username,
		InviteCode: invite,
		Role:       model.RoleUser,
		Group:      "default",
		Status:     model.UserStatusActive,
	}
	if email != "" {
		u.Email = strPtr(email)
	}
	return u
}

// apiErrCode 取 *model.GatewayError 的错误码；非网关错误返回空串。
func apiErrCode(err error) model.ErrorCode {
	if err == nil {
		return ""
	}
	var ge *model.GatewayError
	if errors.As(err, &ge) {
		return ge.Code
	}
	return ""
}

// ---------------------------------------------------------------- 种子数据

func TestOpenSeedsBaseData(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	if v, err := st.SchemaVersion(ctx); err != nil || v != 1 {
		t.Fatalf("SchemaVersion = %d, %v；want 1", v, err)
	}
	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	// root 管理员
	root, err := st.Users().GetByUsername(ctx, rootUsername)
	if err != nil {
		t.Fatalf("root 用户应存在: %v", err)
	}
	if root.Role != model.RoleRoot {
		t.Fatalf("root 角色 = %q", root.Role)
	}
	if root.PasswordHash == nil || !security.VerifyPassword(*root.PasswordHash, rootPassword) {
		t.Fatalf("root 口令哈希校验失败")
	}
	if root.Email == nil || *root.Email != rootEmail {
		t.Fatalf("root 邮箱 = %v", root.Email)
	}
	if root.QuotaAvailable != rootSeedQuotaMicro {
		t.Fatalf("root 初始额度 = %d", root.QuotaAvailable)
	}

	// 分组
	raw, err := st.Settings().Get(ctx, "usergroup:free")
	if err != nil {
		t.Fatalf("free 分组未预置: %v", err)
	}
	var free model.UserGroup
	if err := json.Unmarshal([]byte(raw), &free); err != nil {
		t.Fatalf("free 分组 JSON 非法: %v", err)
	}
	if free.RPMLimit != 3 {
		t.Fatalf("free 分组 RPM = %d；want 3", free.RPMLimit)
	}
	raw, err = st.Settings().Get(ctx, "usergroup:vip")
	if err != nil {
		t.Fatalf("vip 分组未预置: %v", err)
	}
	var vip model.UserGroup
	_ = json.Unmarshal([]byte(raw), &vip)
	if vip.Ratio != 0.85 {
		t.Fatalf("vip 倍率 = %v；want 0.85", vip.Ratio)
	}

	// 模型与定价
	models, err := st.Models().List(ctx, true)
	if err != nil || len(models) == 0 {
		t.Fatalf("模型目录为空: %v", err)
	}
	p, err := st.Pricing().Get(ctx, "gpt-4o-mini", "default", time.Now().UTC())
	if err != nil {
		t.Fatalf("gpt-4o-mini/default 定价缺失: %v", err)
	}
	if p.PriceInput <= 0 || p.PriceOutput <= 0 {
		t.Fatalf("定价数值非法: %+v", p)
	}
	// vip 分组价格应低于 default
	vipPrice, err := st.Pricing().Get(ctx, "gpt-4o-mini", "vip", time.Now().UTC())
	if err != nil {
		t.Fatalf("vip 定价缺失: %v", err)
	}
	if vipPrice.PriceInput >= p.PriceInput {
		t.Fatalf("vip 输入价 %d 应低于 default %d", vipPrice.PriceInput, p.PriceInput)
	}
}

// ---------------------------------------------------------------- 用户

func TestUserCRUDAndUniqueness(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	u := newUser("alice", "alice@example.com", "invite-a")
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatalf("创建用户: %v", err)
	}
	if u.ID == 0 || u.CreatedAt.IsZero() {
		t.Fatalf("Create 未回填 ID/时间: %+v", u)
	}
	if u.CreatedAt.Location() != time.UTC {
		t.Fatalf("创建时间不是 UTC: %v", u.CreatedAt)
	}

	// 按四种唯一键读取
	byID, err := st.Users().GetByID(ctx, u.ID)
	if err != nil || byID.Username != "alice" {
		t.Fatalf("GetByID = %+v, %v", byID, err)
	}
	if _, err := st.Users().GetByUUID(ctx, u.UUID); err != nil {
		t.Fatalf("GetByUUID: %v", err)
	}
	if _, err := st.Users().GetByEmail(ctx, "alice@example.com"); err != nil {
		t.Fatalf("GetByEmail: %v", err)
	}
	if _, err := st.Users().GetByInviteCode(ctx, "invite-a"); err != nil {
		t.Fatalf("GetByInviteCode: %v", err)
	}

	// 查不到
	if _, err := st.Users().GetByID(ctx, 999999); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("GetByID 未找到应返回 ErrNoRows，得到 %v", err)
	}

	// 唯一冲突：用户名 / 邮箱 / 邀请码
	for name, dup := range map[string]*model.User{
		"用户名": newUser("alice", "other@example.com", "invite-b"),
		"邮箱":  newUser("alice2", "alice@example.com", "invite-c"),
		"邀请码": newUser("alice3", "alice3@example.com", "invite-a"),
	} {
		if err := st.Users().Create(ctx, dup); !errors.Is(err, model.ErrDuplicate) {
			t.Fatalf("%s重复创建应返回 ErrDuplicate，得到 %v", name, err)
		}
	}

	// 更新（改分组 + 密码哈希）
	hash, err := security.HashPassword("NewPassw0rd!")
	if err != nil {
		t.Fatalf("哈希口令: %v", err)
	}
	u.Group = "vip"
	u.PasswordHash = &hash
	if err := st.Users().Update(ctx, u); err != nil {
		t.Fatalf("更新用户: %v", err)
	}
	updated, err := st.Users().GetByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("更新后读取: %v", err)
	}
	if updated.Group != "vip" || updated.PasswordHash == nil {
		t.Fatalf("更新未生效: %+v", updated)
	}

	// List：关键词与状态过滤
	if _, total, err := st.Users().List(ctx, store.UserQuery{Keyword: "alic"}); err != nil || total != 1 {
		t.Fatalf("关键词查询 total = %d, %v", total, err)
	}
	active := model.UserStatusActive
	if _, total, err := st.Users().List(ctx, store.UserQuery{Status: &active}); err != nil || total < 2 {
		t.Fatalf("状态过滤 total = %d（应含 root + alice）, %v", total, err)
	}

	// 邀请关系统计
	child := newUser("bob", "bob@example.com", "invite-bob")
	child.InviterID = uint64Ptr(u.ID)
	child.AffCodeUsed = true
	if err := st.Users().Create(ctx, child); err != nil {
		t.Fatalf("创建下级: %v", err)
	}
	if n, err := st.Users().CountByInviter(ctx, u.ID); err != nil || n != 1 {
		t.Fatalf("CountByInviter = %d, %v", n, err)
	}

	// 软删：匿名化 + 不可再按原用户名查到
	if err := st.Users().SoftDelete(ctx, u.ID, time.Now()); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	deleted, err := st.Users().GetByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("软删后仍应可读到（保留财务记录）: %v", err)
	}
	if deleted.DeletedAt == nil || deleted.Status != model.UserStatusDeleted {
		t.Fatalf("软删未生效: %+v", deleted)
	}
	if deleted.Email != nil || deleted.PasswordHash != nil {
		t.Fatalf("软删应抹去邮箱与口令: %+v", deleted)
	}
	if deleted.Username == "alice" {
		t.Fatalf("软删应匿名化用户名")
	}
	if _, err := st.Users().GetByUsername(ctx, "alice"); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("软删后原用户名不应可查: %v", err)
	}
	if _, err := st.Users().GetByEmail(ctx, "alice@example.com"); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("软删后原邮箱不应可查: %v", err)
	}
}

// TestAddQuotaAtomic 并发累加不丢失，验证「锁内读改写」的原子性。
func TestAddQuotaAtomic(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	u := newUser("quota", "quota@example.com", "invite-q")
	u.QuotaAvailable = 1_000_000
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatalf("创建用户: %v", err)
	}

	const workers, per = 64, 100
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < per; j++ {
				if _, err := st.Users().AddQuota(ctx, u.ID, 1); err != nil {
					t.Errorf("AddQuota: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	got, err := st.Users().GetByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("读取用户: %v", err)
	}
	want := int64(1_000_000 + workers*per)
	if got.QuotaAvailable != want {
		t.Fatalf("并发加额度后余额 = %d；want %d", got.QuotaAvailable, want)
	}

	// 允许写负值（调用方负责校验），与 MySQL 的 `quota_available = quota_available + ?` 一致。
	if _, err := st.Users().AddQuota(ctx, u.ID, -want-5); err != nil {
		t.Fatalf("负数写入应成功: %v", err)
	}
	got, _ = st.Users().GetByID(ctx, u.ID)
	if got.QuotaAvailable != -5 {
		t.Fatalf("负额度写入 = %d；want -5", got.QuotaAvailable)
	}

	// 已消费额度只允许非负累加
	if err := st.Users().AddConsumed(ctx, u.ID, 10); err != nil {
		t.Fatalf("AddConsumed: %v", err)
	}
	if err := st.Users().AddConsumed(ctx, u.ID, -1); err == nil {
		t.Fatalf("负数 AddConsumed 应报错")
	}
}

// ---------------------------------------------------------------- 令牌

func TestTokenLifecycle(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	tok := &model.Token{
		UUID:       "tok-1",
		UserID:     1,
		Name:       "default",
		KeyPrefix:  "sk-abcdefgh",
		KeyHash:    "hash-1",
		QuotaLimit: 1000,
	}
	if err := st.Tokens().Create(ctx, tok); err != nil {
		t.Fatalf("创建令牌: %v", err)
	}
	if tok.ID == 0 {
		t.Fatalf("未回填令牌 ID")
	}
	if got, err := st.Tokens().GetByKeyHash(ctx, "hash-1"); err != nil || got.ID != tok.ID {
		t.Fatalf("GetByKeyHash = %+v, %v", got, err)
	}
	if _, err := st.Tokens().GetByKeyHash(ctx, "missing"); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("不存在的哈希应返回 ErrNoRows: %v", err)
	}

	// 唯一冲突
	dup := &model.Token{UUID: "tok-2", UserID: 1, Name: "dup", KeyHash: "hash-1"}
	if err := st.Tokens().Create(ctx, dup); !errors.Is(err, model.ErrDuplicate) {
		t.Fatalf("重复 key_hash 应返回 ErrDuplicate: %v", err)
	}

	// AddUsed：正常累加
	if err := st.Tokens().AddUsed(ctx, tok.ID, 600); err != nil {
		t.Fatalf("AddUsed: %v", err)
	}
	// 超限拒绝
	if err := st.Tokens().AddUsed(ctx, tok.ID, 500); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("超限应返回 ErrConflict，得到 %v", err)
	}
	got, _ := st.Tokens().GetByID(ctx, tok.ID)
	if got.QuotaUsed != 600 {
		t.Fatalf("超限写入不应生效，QuotaUsed = %d", got.QuotaUsed)
	}
	// 负增量（结算差额退回）不低于 0
	if err := st.Tokens().AddUsed(ctx, tok.ID, -900); err != nil {
		t.Fatalf("负增量: %v", err)
	}
	got, _ = st.Tokens().GetByID(ctx, tok.ID)
	if got.QuotaUsed != 0 {
		t.Fatalf("负增量结果 = %d；want 0", got.QuotaUsed)
	}

	// 列表 / 访问时间 / 软删
	if list, err := st.Tokens().ListByUser(ctx, 1); err != nil || len(list) != 1 {
		t.Fatalf("ListByUser = %d, %v", len(list), err)
	}
	now := time.Now()
	if err := st.Tokens().TouchAccessed(ctx, tok.ID, now); err != nil {
		t.Fatalf("TouchAccessed: %v", err)
	}
	got, _ = st.Tokens().GetByID(ctx, tok.ID)
	if got.AccessedAt == nil || !got.AccessedAt.Equal(now.UTC()) {
		t.Fatalf("AccessedAt = %v", got.AccessedAt)
	}
	if err := st.Tokens().SoftDelete(ctx, tok.ID, now); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if list, _ := st.Tokens().ListByUser(ctx, 1); len(list) != 0 {
		t.Fatalf("软删后列表应过滤: %d", len(list))
	}
}

// ---------------------------------------------------------------- 用量

func TestUsageBatchQuerySummary(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	base := time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	logs := []model.UsageLog{
		{RequestID: "r1", UserID: 1, TokenID: 10, ModelSlug: "gpt-4o-mini", Group: "default",
			PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150, CostMicro: 1000, StatusCode: 200, CreatedAt: base},
		{RequestID: "r2", UserID: 1, TokenID: 10, ModelSlug: "gpt-4o", Group: "default",
			PromptTokens: 200, CompletionTokens: 100, TotalTokens: 300, CostMicro: 5000, StatusCode: 500,
			ErrorCode: "upstream_error", CreatedAt: base.Add(10 * time.Minute)},
		{RequestID: "r3", UserID: 1, TokenID: 11, ModelSlug: "gpt-4o-mini", Group: "default",
			PromptTokens: 300, CompletionTokens: 20, TotalTokens: 320, CostMicro: 800, StatusCode: 200,
			CreatedAt: base.Add(90 * time.Minute)},
		{RequestID: "r4", UserID: 2, TokenID: 20, ModelSlug: "claude-3-5-sonnet", Group: "vip",
			PromptTokens: 400, CompletionTokens: 200, TotalTokens: 600, CostMicro: 9000, StatusCode: 200,
			CreatedAt: base.Add(2 * time.Hour)},
	}
	if err := st.Usage().BatchInsert(ctx, logs); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	if n, err := st.Usage().Count(ctx); err != nil || n != 4 {
		t.Fatalf("Count = %d, %v", n, err)
	}

	// 用户过滤
	uid := uint64(1)
	res, total, err := st.Usage().Query(ctx, model.UsageQuery{UserID: &uid})
	if err != nil || total != 3 || len(res) != 3 {
		t.Fatalf("按用户查询 total = %d, len = %d, %v", total, len(res), err)
	}
	// 时间倒序：最新的一条在前
	if res[0].RequestID != "r3" {
		t.Fatalf("排序应为 created_at DESC，首条是 %q", res[0].RequestID)
	}

	// 模型 + 时间范围（To 为开区间）
	slug := "gpt-4o-mini"
	from := base.Add(1 * time.Minute)
	to := base.Add(2 * time.Hour)
	res, total, err = st.Usage().Query(ctx, model.UsageQuery{ModelSlug: &slug, From: &from, To: &to})
	if err != nil || total != 1 || res[0].RequestID != "r3" {
		t.Fatalf("模型+时间查询 total = %d, %v", total, err)
	}

	// 仅错误
	res, total, err = st.Usage().Query(ctx, model.UsageQuery{OnlyError: true})
	if err != nil || total != 1 || res[0].RequestID != "r2" {
		t.Fatalf("仅错误查询 total = %d, %v", total, err)
	}

	// token 过滤 + 分页
	tid := uint64(10)
	res, total, err = st.Usage().Query(ctx, model.UsageQuery{TokenID: &tid, Limit: 1})
	if err != nil || total != 2 || len(res) != 1 {
		t.Fatalf("分页 total = %d, len = %d, %v", total, len(res), err)
	}

	// Summary 与过滤条件一致
	sum, err := st.Usage().Summary(ctx, model.UsageQuery{UserID: &uid})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if sum.Requests != 3 || sum.TotalTokens != 770 || sum.CostMicro != 6800 || sum.Errors != 1 {
		t.Fatalf("Summary = %+v", sum)
	}

	// 小时聚合：按 (bucket, user, model) 合并
	if err := st.Usage().HourlyUpsert(ctx, logs); err != nil {
		t.Fatalf("HourlyUpsert: %v", err)
	}
	// 重复合并一次，计数应翻倍（验证是「合并累加」而不是覆盖）
	if err := st.Usage().HourlyUpsert(ctx, logs[:1]); err != nil {
		t.Fatalf("HourlyUpsert 第二次: %v", err)
	}
	hourly, err := st.Usage().HourlyRange(ctx, 1, base.Add(-time.Hour), base.Add(4*time.Hour))
	if err != nil {
		t.Fatalf("HourlyRange: %v", err)
	}
	if len(hourly) != 2 {
		t.Fatalf("小时桶数 = %d；want 2（10 点与 11 点）", len(hourly))
	}
	// 10 点桶：r1 + r2 + r1（重复合并）= 3 次请求
	if hourly[0].Requests != 3 {
		t.Fatalf("10 点桶请求数 = %d；want 3", hourly[0].Requests)
	}
	if hourly[0].TotalTokens != 150+300+150 {
		t.Fatalf("10 点桶 token = %d", hourly[0].TotalTokens)
	}
	if hourly[0].Errors != 1 {
		t.Fatalf("10 点桶错误数 = %d；want 1", hourly[0].Errors)
	}
	// 范围外用户不返回
	if out, err := st.Usage().HourlyRange(ctx, 2, base, base.Add(4*time.Hour)); err != nil || len(out) != 1 {
		t.Fatalf("用户 2 小时聚合 = %d, %v", len(out), err)
	}
}

// ---------------------------------------------------------------- 预扣

func TestHoldExpiryAndState(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	h := &model.QuotaHold{
		HoldID:      "hold-1",
		UserID:      7,
		TokenID:     8,
		AmountMicro: 2500,
		ExpiresAt:   now.Add(-time.Minute), // 已过期
	}
	if err := st.Holds().Create(ctx, h); err != nil {
		t.Fatalf("创建预扣: %v", err)
	}
	// 未过期的一条
	h2 := &model.QuotaHold{
		HoldID:      "hold-2",
		UserID:      7,
		TokenID:     8,
		AmountMicro: 5000,
		ExpiresAt:   now.Add(time.Hour),
	}
	if err := st.Holds().Create(ctx, h2); err != nil {
		t.Fatalf("创建预扣 2: %v", err)
	}
	// hold_id 唯一
	if err := st.Holds().Create(ctx, &model.QuotaHold{
		HoldID: "hold-1", UserID: 7, TokenID: 8, AmountMicro: 1, ExpiresAt: now,
	}); !errors.Is(err, model.ErrDuplicate) {
		t.Fatalf("重复 hold_id 应返回 ErrDuplicate: %v", err)
	}

	expired, err := st.Holds().ListExpired(ctx, now, 10)
	if err != nil {
		t.Fatalf("ListExpired: %v", err)
	}
	if len(expired) != 1 || expired[0].HoldID != "hold-1" {
		t.Fatalf("过期预扣 = %+v", expired)
	}
	if sum, err := st.Holds().SumHeld(ctx); err != nil || sum != 7500 {
		t.Fatalf("SumHeld = %d, %v", sum, err)
	}

	// 状态流转：held → released；终态不可再改
	if err := st.Holds().UpdateState(ctx, "hold-1", model.HoldStateReleased, now); err != nil {
		t.Fatalf("UpdateState: %v", err)
	}
	if err := st.Holds().UpdateState(ctx, "hold-1", model.HoldStateSettled, now); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("终态再流转应返回 ErrConflict: %v", err)
	}
	if expired, _ = st.Holds().ListExpired(ctx, now, 10); len(expired) != 0 {
		t.Fatalf("已释放的预扣不应出现在过期列表: %+v", expired)
	}
	if sum, _ := st.Holds().SumHeld(ctx); sum != 5000 {
		t.Fatalf("SunHeld 释放后 = %d", sum)
	}
}

// ---------------------------------------------------------------- 订单状态机

func TestOrderStateMachine(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	o := &model.Order{
		OrderNo:     "GH202612150001",
		UserID:      1,
		Kind:        model.OrderKindRecharge,
		AmountMicro: 10_000_000,
		CreditMicro: 10_000_000,
		PayMethod:   "alipay",
		Provider:    model.PayProviderEpay,
	}
	if err := st.Orders().Create(ctx, o); err != nil {
		t.Fatalf("创建订单: %v", err)
	}
	if o.Status != model.OrderStatusCreated {
		t.Fatalf("默认状态 = %q", o.Status)
	}
	if err := st.Orders().Create(ctx, &model.Order{OrderNo: "GH202612150001", UserID: 1}); !errors.Is(err, model.ErrDuplicate) {
		t.Fatalf("重复 order_no 应返回 ErrDuplicate: %v", err)
	}

	tradeNo := "EPAY-TRADE-1"
	step := func(mutate func(*model.Order)) error {
		cur, err := st.Orders().GetByOrderNo(ctx, o.OrderNo)
		if err != nil {
			t.Fatalf("读取订单: %v", err)
		}
		mutate(cur)
		return st.Orders().Update(ctx, cur)
	}

	// created → pending
	if err := step(func(x *model.Order) { x.Status = model.OrderStatusPending }); err != nil {
		t.Fatalf("created→pending: %v", err)
	}
	// 非法：pending → refunded
	if err := step(func(x *model.Order) { x.Status = model.OrderStatusRefunded }); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("pending→refunded 应返回 ErrConflict: %v", err)
	}
	// pending → paid，并绑定渠道流水号（自动补 paid_at）
	if err := step(func(x *model.Order) {
		x.Status = model.OrderStatusPaid
		x.ProviderTradeNo = &tradeNo
	}); err != nil {
		t.Fatalf("pending→paid: %v", err)
	}
	cur, err := st.Orders().GetByOrderNo(ctx, o.OrderNo)
	if err != nil {
		t.Fatalf("读取订单: %v", err)
	}
	if cur.PaidAt == nil {
		t.Fatalf("paid 状态未补 paid_at")
	}
	if _, err := st.Orders().GetByProviderTradeNo(ctx, model.PayProviderEpay, tradeNo); err != nil {
		t.Fatalf("按渠道流水号查询失败: %v", err)
	}

	// paid → closed 非法
	if err := step(func(x *model.Order) { x.Status = model.OrderStatusClosed }); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("paid→closed 应返回 ErrConflict: %v", err)
	}
	// paid → refunded 合法
	if err := step(func(x *model.Order) { x.Status = model.OrderStatusRefunded }); err != nil {
		t.Fatalf("paid→refunded: %v", err)
	}
	// refunded 为终态
	if err := step(func(x *model.Order) { x.Status = model.OrderStatusPaid }); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("refunded→paid 应返回 ErrConflict: %v", err)
	}

	// 渠道流水号唯一冲突：另一订单绑定同一流水号
	other := &model.Order{OrderNo: "GH202612150002", UserID: 1, Provider: model.PayProviderEpay}
	if err := st.Orders().Create(ctx, other); err != nil {
		t.Fatalf("创建另一订单: %v", err)
	}
	other.ProviderTradeNo = &tradeNo
	if err := st.Orders().Update(ctx, other); !errors.Is(err, model.ErrDuplicate) {
		t.Fatalf("重复渠道流水号应返回 ErrDuplicate: %v", err)
	}

	// 列表与关单扫描
	if _, total, err := st.Orders().List(ctx, nil, model.OrderStatusRefunded, 10, 0); err != nil || total != 1 {
		t.Fatalf("按状态查询 total = %d, %v", total, err)
	}
	pending, err := st.Orders().ListPendingBefore(ctx, time.Now().UTC().Add(time.Hour), 10)
	if err != nil {
		t.Fatalf("ListPendingBefore: %v", err)
	}
	if len(pending) != 1 || pending[0].OrderNo != "GH202612150002" {
		t.Fatalf("待关单列表 = %+v", pending)
	}
}

// ---------------------------------------------------------------- 其他仓储

func TestRedemptionCommissionWithdrawalInvoice(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	// 卡密批量生成：批内重复整批失败
	batch := []model.Redemption{
		{CodeHash: "h1", CodePrefix: "GH-1", BatchNo: "B1", CreditMicro: 1000},
		{CodeHash: "h2", CodePrefix: "GH-2", BatchNo: "B1", CreditMicro: 1000},
	}
	if err := st.Redemptions().CreateBatch(ctx, batch); err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	if batch[0].ID == 0 || batch[0].Status != model.RedemptionUnused {
		t.Fatalf("CreateBatch 未回填: %+v", batch[0])
	}
	if _, err := st.Redemptions().GetByCodeHash(ctx, "h1"); err != nil {
		t.Fatalf("GetByCodeHash: %v", err)
	}
	// 与库中已有哈希冲突（整批不写入）
	if err := st.Redemptions().CreateBatch(ctx, []model.Redemption{
		{CodeHash: "h3", BatchNo: "B2"}, {CodeHash: "h1", BatchNo: "B2"},
	}); !errors.Is(err, model.ErrDuplicate) {
		t.Fatalf("重复 code_hash 应返回 ErrDuplicate: %v", err)
	}
	if _, err := st.Redemptions().GetByCodeHash(ctx, "h3"); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("整批失败不应写入 h3: %v", err)
	}
	// 兑换：unused → used，used 不可回退
	rd, _ := st.Redemptions().GetByCodeHash(ctx, "h1")
	usedBy := uint64(5)
	now := time.Now()
	rd.Status = model.RedemptionUsed
	rd.UsedBy = &usedBy
	rd.UsedAt = &now
	if err := st.Redemptions().Update(ctx, rd); err != nil {
		t.Fatalf("兑换更新: %v", err)
	}
	rd.Status = model.RedemptionUnused
	if err := st.Redemptions().Update(ctx, rd); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("used→unused 应返回 ErrConflict: %v", err)
	}

	// 过期卡密扫描
	expiredAt := time.Now().Add(-time.Hour)
	if err := st.Redemptions().CreateBatch(ctx, []model.Redemption{
		{CodeHash: "h4", BatchNo: "B3", ExpiresAt: &expiredAt},
	}); err != nil {
		t.Fatalf("创建过期卡密: %v", err)
	}
	exp, err := st.Redemptions().ListExpired(ctx, time.Now(), 10)
	if err != nil || len(exp) != 1 || exp[0].CodeHash != "h4" {
		t.Fatalf("ListExpired = %+v, %v", exp, err)
	}

	// 佣金：唯一 + 状态机 + 汇总
	c := &model.Commission{UserID: 1, FromUserID: 2, OrderID: 100, Level: 1, AmountMicro: 800}
	if err := st.Commissions().Create(ctx, c); err != nil {
		t.Fatalf("创建佣金: %v", err)
	}
	if err := st.Commissions().Create(ctx, &model.Commission{
		UserID: 1, FromUserID: 2, OrderID: 100, Level: 1, AmountMicro: 800,
	}); !errors.Is(err, model.ErrDuplicate) {
		t.Fatalf("重复佣金应返回 ErrDuplicate: %v", err)
	}
	settled, pending, err := st.Commissions().SumByUser(ctx, 1)
	if err != nil || settled != 0 || pending != 800 {
		t.Fatalf("SumByUser = (%d,%d), %v", settled, pending, err)
	}
	if err := st.Commissions().UpdateState(ctx, c.ID, model.CommissionSettled, time.Now()); err != nil {
		t.Fatalf("佣金结算: %v", err)
	}
	if err := st.Commissions().UpdateState(ctx, c.ID, model.CommissionPending, time.Now()); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("settled→pending 应返回 ErrConflict: %v", err)
	}
	settled, pending, _ = st.Commissions().SumByUser(ctx, 1)
	if settled != 800 || pending != 0 {
		t.Fatalf("结算后 SumByUser = (%d,%d)", settled, pending)
	}
	if list, total, err := st.Commissions().ListByUser(ctx, 1, 10, 0); err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("ListByUser = %d, %v", total, err)
	}

	// 提现状态机
	w := &model.Withdrawal{UserID: 1, AmountMicro: 5000, Method: "alipay", AccountInfo: `{"acct":"x"}`}
	if err := st.Withdrawals().Create(ctx, w); err != nil {
		t.Fatalf("创建提现: %v", err)
	}
	w.Status = model.WithdrawalPaid // applied → paid 非法（需先 approved）
	if err := st.Withdrawals().Update(ctx, w); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("applied→paid 应返回 ErrConflict: %v", err)
	}
	w.Status = model.WithdrawalApproved
	if err := st.Withdrawals().Update(ctx, w); err != nil {
		t.Fatalf("applied→approved: %v", err)
	}
	w.Status = model.WithdrawalPaid
	if err := st.Withdrawals().Update(ctx, w); err != nil {
		t.Fatalf("approved→paid: %v", err)
	}

	// 发票状态机
	inv := &model.Invoice{UserID: 1, OrderIDs: []string{"GH202612150001"}, TitleType: "personal",
		Title: "张三", AmountMicro: 10_000_000, Email: "a@example.com"}
	if err := st.Invoices().Create(ctx, inv); err != nil {
		t.Fatalf("创建发票: %v", err)
	}
	inv.Status = model.InvoiceIssued // applied → issued 非法（需先 issuing）
	if err := st.Invoices().Update(ctx, inv); apiErrCode(err) != model.ErrConflict {
		t.Fatalf("applied→issued 应返回 ErrConflict: %v", err)
	}
	inv.Status = model.InvoiceIssuing
	if err := st.Invoices().Update(ctx, inv); err != nil {
		t.Fatalf("applied→issuing: %v", err)
	}
	inv.Status = model.InvoiceIssued
	if err := st.Invoices().Update(ctx, inv); err != nil {
		t.Fatalf("issuing→issued: %v", err)
	}
	if list, total, err := st.Invoices().List(ctx, nil, "", 10, 0); err != nil || total != 1 || len(list[0].OrderIDs) != 1 {
		t.Fatalf("发票列表 = %d, %v", total, err)
	}
}

func TestSettingsAndAudits(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	if _, err := st.Settings().Get(ctx, "no-such-key"); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("不存在的键应返回 ErrNoRows: %v", err)
	}
	if err := st.Settings().Set(ctx, "custom:key", "v1"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if v, err := st.Settings().Get(ctx, "custom:key"); err != nil || v != "v1" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	all, err := st.Settings().All(ctx)
	if err != nil || all["custom:key"] != "v1" || len(all) < 10 {
		t.Fatalf("All 返回 %d 项, %v", len(all), err)
	}

	// 与 MySQL 语义对齐：JSON 字符串读出来是「内层文本」，不是带引号的 JSON 文本。
	// 控制面 PATCH /admin/settings 就是这么写的（settings.v 是 JSON 列）。
	if err := st.Settings().Set(ctx, "site:title", `"Acme · {page}"`); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if v, err := st.Settings().Get(ctx, "site:title"); err != nil || v != "Acme · {page}" {
		t.Fatalf("JSON 字符串应展开为内层文本，实际 %q, %v", v, err)
	}
	if all, _ := st.Settings().All(ctx); all["site:title"] != "Acme · {page}" {
		t.Fatalf("All 也应展开 JSON 字符串，实际 %q", all["site:title"])
	}
	// 非字符串 JSON（对象/数组）保持紧凑文本，交给调用方自行解析。
	if err := st.Settings().Set(ctx, "usergroup:x", `{"ratio":1.5,"rpm_limit":600}`); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if v, err := st.Settings().Get(ctx, "usergroup:x"); err != nil || v != `{"ratio":1.5,"rpm_limit":600}` {
		t.Fatalf("JSON 对象不应被改写，实际 %q, %v", v, err)
	}

	// 审计只追加，按时间倒序
	for i := 0; i < 3; i++ {
		if err := st.Audits().Append(ctx, &model.AuditLog{Action: fmt.Sprintf("act-%d", i), Target: "t"}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	list, total, err := st.Audits().List(ctx, 10, 0)
	if err != nil || total != 3 {
		t.Fatalf("审计列表 total = %d, %v", total, err)
	}
	if list[0].Action != "act-2" {
		t.Fatalf("审计应按时间倒序，首条 = %q", list[0].Action)
	}
	if err := st.Audits().Append(ctx, &model.AuditLog{}); err == nil {
		t.Fatalf("缺少 action 的审计应被拒绝")
	}
}

// TestReturnedEntitiesAreCopies 验证返回深拷贝：修改返回值不影响库内状态。
func TestReturnedEntitiesAreCopies(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	u := newUser("copytest", "copy@example.com", "invite-copy")
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatalf("创建用户: %v", err)
	}
	got, err := st.Users().GetByUsername(ctx, "copytest")
	if err != nil {
		t.Fatalf("读取用户: %v", err)
	}
	*got.Email = "hacked@example.com"
	got.QuotaAvailable = -1
	again, _ := st.Users().GetByID(ctx, u.ID)
	if *again.Email != "copy@example.com" || again.QuotaAvailable == -1 {
		t.Fatalf("返回值修改污染了库内状态: %+v", again)
	}

	// 令牌白名单切片同理
	tok := &model.Token{UUID: "tok-copy", UserID: u.ID, Name: "n", KeyHash: "h-copy",
		AllowedModels: []string{"gpt-4o-mini"}}
	if err := st.Tokens().Create(ctx, tok); err != nil {
		t.Fatalf("创建令牌: %v", err)
	}
	tok.AllowedModels[0] = "mutated"
	readTok, _ := st.Tokens().GetByKeyHash(ctx, "h-copy")
	if readTok.AllowedModels[0] != "gpt-4o-mini" {
		t.Fatalf("切片未被深拷贝: %v", readTok.AllowedModels)
	}

	// 定价阶梯切片同理
	p := &model.ModelPricing{ModelSlug: "gpt-4o-mini", Group: "test-group", EffectiveFrom: time.Now().UTC(),
		PriceInput: 1, Tiers: []model.Tier{{FromTokens: 0, PriceInput: 1}}}
	if err := st.Pricing().Upsert(ctx, p); err != nil {
		t.Fatalf("Upsert 定价: %v", err)
	}
	readP, _ := st.Pricing().Get(ctx, "gpt-4o-mini", "test-group", time.Now().UTC())
	readP.Tiers[0].PriceInput = 999
	againP, _ := st.Pricing().Get(ctx, "gpt-4o-mini", "test-group", time.Now().UTC())
	if againP.Tiers[0].PriceInput != 1 {
		t.Fatalf("阶梯未被深拷贝: %+v", againP.Tiers)
	}
}

// TestChannelsRouting 验证渠道列表与能力过滤。
func TestChannelsRouting(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	ch := &model.Channel{
		Name: "mock-openai", Type: model.ChannelTypeOpenAI, BaseURL: "https://api.example.com",
		GroupNames: []string{"default", "vip"}, Priority: 10, Weight: 100,
	}
	if err := st.Channels().Create(ctx, ch); err != nil {
		t.Fatalf("创建渠道: %v", err)
	}
	if err := st.Channels().SetAbilities(ctx, ch.ID, []string{"gpt-4o", "gpt-4o", "gpt-4o-mini"}); err != nil {
		t.Fatalf("SetAbilities: %v", err)
	}
	abilities, err := st.Channels().ListAbilities(ctx, ch.ID)
	if err != nil || len(abilities) != 2 {
		t.Fatalf("能力去重后 = %d, %v", len(abilities), err)
	}
	if list, err := st.Channels().ListByModel(ctx, "gpt-4o", "default"); err != nil || len(list) != 1 {
		t.Fatalf("按模型路由 = %d, %v", len(list), err)
	}
	if list, err := st.Channels().ListByModel(ctx, "gpt-4o", "svip"); err != nil || len(list) != 0 {
		t.Fatalf("分组不匹配应返回 0，得到 %d, %v", len(list), err)
	}
	if err := st.Channels().SetStatus(ctx, ch.ID, model.ChannelStatusCircuited, "boom"); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if list, _ := st.Channels().List(ctx, false); len(list) != 0 {
		t.Fatalf("熔断渠道不应出现在可用列表: %d", len(list))
	}
	got, _ := st.Channels().GetByID(ctx, ch.ID)
	if got.Status != model.ChannelStatusCircuited || got.LastError == nil || *got.LastError != "boom" {
		t.Fatalf("状态未更新: %+v", got)
	}
	if err := st.Channels().SoftDelete(ctx, ch.ID, time.Now()); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if list, _ := st.Channels().List(ctx, true); len(list) != 0 {
		t.Fatalf("软删渠道仍出现在列表: %d", len(list))
	}
}
