//go:build integration

package mysql

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// 集成测试（需要真实 MySQL 8.0+/MariaDB 10.11+，且已执行 migrations/0001_init.up.sql）：
//
//	GATEHUB_TEST_DSN='gatehub:pass@tcp(127.0.0.1:3306)/gatehub_test?multiStatements=true' \
//	  go test -tags=integration ./internal/store/mysql/
//
// 未提供 GATEHUB_TEST_DSN 时全部用例 Skip，因此 `go vet -tags=integration` 在无库环境也能通过。

// openTestStore 建立测试用 Store；每个用例独立清理自己写入的数据。
func openTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("GATEHUB_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 GATEHUB_TEST_DSN，跳过集成测试")
	}
	cfg := config.Default()
	cfg.Store.Driver = "mysql"
	cfg.DB.DSN = dsn
	cfg.DB.MaxOpen = 8
	cfg.DB.MaxIdle = 4

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := Open(ctx, cfg)
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// uniqueSuffix 生成用例级唯一后缀，避免并行执行时撞唯一键。
func uniqueSuffix() string {
	return fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000_000)
}

func TestIntegrationSchemaVersion(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("读取迁移版本失败: %v", err)
	}
	if version < 0 {
		t.Fatalf("迁移版本不应为负: %d", version)
	}
	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Ping 失败: %v", err)
	}
}

func TestIntegrationUserLifecycle(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	suffix := uniqueSuffix()
	username := "it_user_" + suffix
	email := "it_" + suffix + "@example.com"

	u := &model.User{
		Username: username,
		Email:    &email,
		Role:     model.RoleUser,
		Group:    "default",
		Status:   model.UserStatusActive,
	}
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM quota_changes WHERE user_id = ?", u.ID)
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", u.ID)
	})
	if u.ID == 0 || u.InviteCode == "" || u.UUID == "" {
		t.Fatalf("创建后应回填 id/uuid/invite_code: %+v", u)
	}

	got, err := st.Users().GetByUsername(ctx, username)
	if err != nil {
		t.Fatalf("按用户名查询失败: %v", err)
	}
	if got.ID != u.ID {
		t.Fatalf("主键不一致: %d != %d", got.ID, u.ID)
	}

	// 额度原子增减：只允许 AddQuota，且必须回读余额。
	balance, err := st.Users().AddQuota(ctx, u.ID, 100_000)
	if err != nil {
		t.Fatalf("增加额度失败: %v", err)
	}
	if balance != 100_000 {
		t.Fatalf("余额应为 100000，实际 %d", balance)
	}
	balance, err = st.Users().AddQuota(ctx, u.ID, -40_000)
	if err != nil {
		t.Fatalf("扣减额度失败: %v", err)
	}
	if balance != 60_000 {
		t.Fatalf("余额应为 60000，实际 %d", balance)
	}
	if err := st.Users().AddConsumed(ctx, u.ID, 5_000); err != nil {
		t.Fatalf("累加已消费失败: %v", err)
	}
	if _, err := st.Users().AddQuota(ctx, u.ID+9_999_999, 1); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("不存在的用户应返回 ErrNoRows，实际 %v", err)
	}

	// 列表分页 + total
	list, total, err := st.Users().List(ctx, store.UserQuery{Keyword: username, Limit: 10})
	if err != nil {
		t.Fatalf("用户列表查询失败: %v", err)
	}
	if total != 1 || len(list) != 1 {
		t.Fatalf("应按关键词命中 1 条，实际 total=%d len=%d", total, len(list))
	}

	if err := st.Users().SoftDelete(ctx, u.ID, time.Now()); err != nil {
		t.Fatalf("注销失败: %v", err)
	}
	if _, err := st.Users().GetByUsername(ctx, username); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("注销后应查不到，实际 %v", err)
	}
}

func TestIntegrationTokenAddUsed(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	suffix := uniqueSuffix()

	u := &model.User{Username: "it_tok_" + suffix, Role: model.RoleUser, Status: model.UserStatusActive}
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	tk := &model.Token{
		UserID: u.ID,
		Name:   "it-token",
		// key_prefix 列是 VARCHAR(12)：真实前缀是 sk- + 8 位（11 字符），
		// 这里同样限长，避免 fixture 本身违反 schema。
		KeyPrefix:  fmt.Sprintf("sk-it%04d", time.Now().UnixNano()%10000),
		KeyHash:    fmt.Sprintf("%064x", time.Now().UnixNano()),
		Status:     model.TokenStatusActive,
		QuotaLimit: 10_000,
	}
	if err := st.Tokens().Create(ctx, tk); err != nil {
		t.Fatalf("创建令牌失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM tokens WHERE user_id = ?", u.ID)
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", u.ID)
	})

	if err := st.Tokens().AddUsed(ctx, tk.ID, 6_000); err != nil {
		t.Fatalf("首次累加应成功: %v", err)
	}
	if err := st.Tokens().AddUsed(ctx, tk.ID, 5_000); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("超限应返回 ErrQuotaExceeded，实际 %v", err)
	}
	if err := st.Tokens().AddUsed(ctx, tk.ID, 4_000); err != nil {
		t.Fatalf("恰好用满应成功: %v", err)
	}
	updated, err := st.Tokens().GetByID(ctx, tk.ID)
	if err != nil {
		t.Fatalf("回读令牌失败: %v", err)
	}
	if updated.QuotaUsed != 10_000 {
		t.Fatalf("已用额度应为 10000，实际 %d", updated.QuotaUsed)
	}
}

func TestIntegrationUsageBatchAndSummary(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	suffix := uniqueSuffix()
	requestID := "it_req_" + suffix
	now := time.Now().UTC().Truncate(time.Millisecond)

	log := model.UsageLog{
		RequestID:        requestID,
		UserID:           424242,
		TokenID:          434343,
		ModelSlug:        "gpt-4o-mini",
		Group:            "default",
		IsStream:         true,
		PromptTokens:     100,
		CompletionTokens: 40,
		TotalTokens:      140,
		CostMicro:        1_200,
		RatioApplied:     1,
		StatusCode:       200,
		LatencyMS:        320,
		TTFTMS:           90,
		UpstreamMS:       300,
		ClientIP:         "1.2.3.4",
		CreatedAt:        now,
	}
	if err := st.Usage().BatchInsert(ctx, []model.UsageLog{log, log}); err != nil {
		t.Fatalf("批量写入明细失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM usage_logs WHERE request_id = ?", requestID)
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM usage_hourly WHERE user_id = ?", 424242)
	})

	userID := uint64(424242)
	from := now.Add(-time.Hour)
	to := now.Add(time.Hour)
	q := model.UsageQuery{UserID: &userID, From: &from, To: &to, Limit: 10}
	list, total, err := st.Usage().Query(ctx, q)
	if err != nil {
		t.Fatalf("查询明细失败: %v", err)
	}
	if total < 2 || len(list) < 2 {
		t.Fatalf("应至少命中 2 条，实际 total=%d len=%d", total, len(list))
	}
	if list[0].ClientIP != "1.2.3.4" {
		t.Fatalf("client_ip 往返失败: %q", list[0].ClientIP)
	}

	summary, err := st.Usage().Summary(ctx, q)
	if err != nil {
		t.Fatalf("汇总失败: %v", err)
	}
	if summary.Requests < 2 || summary.TotalTokens < 280 {
		t.Fatalf("汇总结果异常: %+v", summary)
	}

	if err := st.Usage().HourlyUpsert(ctx, []model.UsageLog{log}); err != nil {
		t.Fatalf("写入小时聚合失败: %v", err)
	}
	hourly, err := st.Usage().HourlyRange(ctx, userID, from, to)
	if err != nil {
		t.Fatalf("查询小时聚合失败: %v", err)
	}
	if len(hourly) == 0 {
		t.Fatal("小时聚合应至少一行")
	}

	count, err := st.Usage().Count(ctx)
	if err != nil {
		t.Fatalf("统计明细行数失败: %v", err)
	}
	if count < 2 {
		t.Fatalf("明细行数应 ≥ 2，实际 %d", count)
	}
}

func TestIntegrationSettingsRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	key := "it.test.key." + uniqueSuffix()

	if _, err := st.Settings().Get(ctx, key); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("缺失键应返回 ErrNoRows，实际 %v", err)
	}
	if err := st.Settings().Set(ctx, key, "hello"); err != nil {
		t.Fatalf("写入配置失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM settings WHERE k = ?", key)
	})
	got, err := st.Settings().Get(ctx, key)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	if got != "hello" {
		t.Fatalf("配置往返失败: %q", got)
	}
	all, err := st.Settings().All(ctx)
	if err != nil {
		t.Fatalf("读取全部配置失败: %v", err)
	}
	if all[key] != "hello" {
		t.Fatalf("All 中缺少刚写入的键")
	}
}
