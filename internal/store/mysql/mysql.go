// Package mysql 是 store 契约的生产实现（MySQL 8.0 / MariaDB 10.11 交集特性）。
//
// 设计要点：
//  1. 只用 database/sql + go-sql-driver/mysql，不引入 ORM；全部查询参数化。
//  2. 额度类写入一律走原子 SQL（UPDATE ... SET x = x + ?），禁止读改写。
//  3. 唯一键冲突翻译为 model.ErrDuplicate，无行翻译为 model.ErrNoRows，
//     由调用方用 errors.Is 判定，不泄漏驱动内部错误类型。
//  4. usage_logs 的批量写入使用多值 INSERT，单条语句最多 500 行（受 max_allowed_packet 与
//     单事务时长约束），既保证吞吐又不至于一次占用过多 undo。
//  5. 热路径不在这里 —— 令牌/价格/渠道读全部命中 Redis 或本地 LRU，本包只承担写入与
//     后台查询，因此索引按后台筛选场景设计（见 migrations/0001_init.up.sql）。
package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// 连接池默认值，与 plan 第 6.3 节一致；cfg.DB 为 0 时回退到这些值。
const (
	defaultMaxOpen         = 64
	defaultMaxIdle         = 32
	defaultConnMaxLifetime = 30 * time.Minute
	pingTimeout            = 5 * time.Second
	// maxBatchRows 是单条多值 INSERT 允许的最大行数（usage_logs 批量落库）。
	maxBatchRows = 500
)

// Store 是 store.Store 的 MySQL 实现。
// 所有 Repo 共享同一个 *sql.DB（连接池），worker 如需独立池请另建实例。
type Store struct {
	cfg *config.Config
	db  *sql.DB

	users       *userRepo
	tokens      *tokenRepo
	channels    *channelRepo
	models      *modelRepo
	pricing     *pricingRepo
	usage       *usageRepo
	holds       *holdRepo
	orders      *orderRepo
	redemptions *redemptionRepo
	commissions *commissionRepo
	withdrawals *withdrawalRepo
	invoices    *invoiceRepo
	settings    *settingRepo
	audits      *auditRepo
}

// 编译期断言：*Store 必须满足冻结的 store.Store 契约。
var _ store.Store = (*Store)(nil)

// Open 建立 MySQL 连接池并校验服务端版本。
// 版本不符（MySQL < 8.0 / MariaDB < 10.11）直接拒绝启动，而不是静默降级
// （plan 3.4 的「存储兼容」要求）。
func Open(ctx context.Context, cfg *config.Config) (*Store, error) {
	if cfg == nil {
		return nil, errors.New("store/mysql: 配置不能为空")
	}
	dsn, err := BuildDSN(cfg.DB.DSN)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 打开连接池: %w", err)
	}

	maxOpen := cfg.DB.MaxOpen
	if maxOpen <= 0 {
		maxOpen = defaultMaxOpen
	}
	maxIdle := cfg.DB.MaxIdle
	if maxIdle <= 0 {
		maxIdle = defaultMaxIdle
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	lifetime := cfg.DB.ConnMaxLifetime
	if lifetime <= 0 {
		lifetime = defaultConnMaxLifetime
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(lifetime)
	db.SetConnMaxIdleTime(lifetime / 2)

	s := &Store{
		cfg:         cfg,
		db:          db,
		users:       &userRepo{db: db},
		tokens:      &tokenRepo{db: db},
		channels:    &channelRepo{db: db},
		models:      &modelRepo{db: db},
		pricing:     &pricingRepo{db: db},
		usage:       &usageRepo{db: db},
		holds:       &holdRepo{db: db},
		orders:      &orderRepo{db: db},
		redemptions: &redemptionRepo{db: db},
		commissions: &commissionRepo{db: db},
		withdrawals: &withdrawalRepo{db: db},
		invoices:    &invoiceRepo{db: db},
		settings:    &settingRepo{db: db},
		audits:      &auditRepo{db: db},
	}

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store/mysql: 连接数据库失败: %w", translateError(err))
	}
	var version string
	if err := db.QueryRowContext(pingCtx, "SELECT VERSION()").Scan(&version); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store/mysql: 读取服务端版本失败: %w", translateError(err))
	}
	if err := verifyServerVersion(version); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// BuildDSN 在原始 DSN 上补齐 GateHub 必需参数：
// parseTime=true（DATETIME 直接扫进 time.Time）、loc=UTC（全库 UTC 语义）、
// interpolateParams=true（避免每条热路径 SQL 的额外 prepare 往返）、charset=utf8mb4。
// 已显式出现在 DSN 里的参数保留原值，不覆盖调用者意图（loc 与 parseTime 除外，
// 它们属于全局正确性约束，不能被放宽）。
func BuildDSN(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("store/mysql: db.dsn 不能为空")
	}
	parsed, err := drv.ParseDSN(raw)
	if err != nil {
		return "", fmt.Errorf("store/mysql: 解析 db.dsn 失败: %w", err)
	}
	parsed.ParseTime = true
	parsed.InterpolateParams = true
	parsed.Loc = time.UTC
	parsed.MultiStatements = false
	// 驱动把显式 charset= 收进私有字段，Params 里看不到；先用 FormatDSN 回读判断，
	// 避免同时出现 charset=latin1&charset=utf8mb4 这种互相覆盖的 DSN。
	if !strings.Contains(parsed.FormatDSN(), "charset=") {
		if parsed.Params == nil {
			parsed.Params = make(map[string]string, 1)
		}
		parsed.Params["charset"] = "utf8mb4"
	}
	return parsed.FormatDSN(), nil
}

// verifyServerVersion 校验服务端版本：MySQL ≥ 8.0，MariaDB ≥ 10.11。
// 抽成纯函数以便单测（无需真实数据库）。
func verifyServerVersion(version string) error {
	v := strings.TrimSpace(version)
	if v == "" {
		return errors.New("store/mysql: 服务端版本为空")
	}
	major, minor, err := parseVersionParts(v)
	if err != nil {
		return err
	}
	if strings.Contains(strings.ToLower(v), "mariadb") {
		if major > 10 || (major == 10 && minor >= 11) {
			return nil
		}
		return fmt.Errorf("store/mysql: 需要 MariaDB 10.11+，当前 %q", v)
	}
	if major > 8 || (major == 8 && minor >= 0) {
		return nil
	}
	return fmt.Errorf("store/mysql: 需要 MySQL 8.0+，当前 %q", v)
}

// parseVersionParts 从 "8.0.36" / "10.11.6-MariaDB-1:10.11.6+maria~ubu2204" /
// "5.7.44-log" 这类版本串里取主次版本号。
func parseVersionParts(version string) (int, int, error) {
	parts := strings.FieldsFunc(version, func(r rune) bool {
		return r == '.' || r == '-' || r == '+' || r == '~' || r == ' ' || r == ':'
	})
	if len(parts) < 2 {
		return 0, 0, fmt.Errorf("store/mysql: 无法解析服务端版本 %q", version)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("store/mysql: 无法解析服务端主版本 %q", version)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("store/mysql: 无法解析服务端次版本 %q", version)
	}
	return major, minor, nil
}

// translateError 把驱动错误归一为 store 契约里的哨兵错误。
// 其余错误原样返回，由上层用 %w 包装并记录。
func translateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return model.ErrNoRows
	}
	var me *drv.MySQLError
	if errors.As(err, &me) {
		switch me.Number {
		case 1062: // ER_DUP_ENTRY
			return model.ErrDuplicate
		case 1213: // ER_LOCK_DEADLOCK
			return fmt.Errorf("store/mysql: 死锁，可重试: %w", err)
		case 1205: // ER_LOCK_WAIT_TIMEOUT
			return fmt.Errorf("store/mysql: 锁等待超时，可重试: %w", err)
		}
	}
	return err
}

// isMissingTable 判断错误是否为「表不存在」（1146），SchemaVersion 依赖它。
func isMissingTable(err error) bool {
	var me *drv.MySQLError
	return errors.As(err, &me) && me.Number == 1146
}

// isDuplicate 判断错误是否为唯一键冲突（1062）。
func isDuplicate(err error) bool {
	return errors.Is(translateError(err), model.ErrDuplicate)
}

// placeholders 生成 n 个逗号分隔的问号占位符。
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	if n == 1 {
		return "?"
	}
	var b strings.Builder
	b.Grow(n*2 - 1)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
	}
	return b.String()
}

// page 归一化分页参数：limit 落在 [1, max]，offset 不小于 0。
func page(limit, offset, def, max int) (int, int) {
	if max <= 0 {
		max = 200
	}
	if limit <= 0 {
		limit = def
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > max {
		limit = max
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// Users 返回用户仓储。
func (s *Store) Users() store.UserRepo { return s.users }

// Tokens 返回令牌仓储。
func (s *Store) Tokens() store.TokenRepo { return s.tokens }

// Channels 返回渠道仓储。
func (s *Store) Channels() store.ChannelRepo { return s.channels }

// Models 返回模型目录仓储。
func (s *Store) Models() store.ModelRepo { return s.models }

// Pricing 返回定价仓储。
func (s *Store) Pricing() store.PricingRepo { return s.pricing }

// Usage 返回用量仓储。
func (s *Store) Usage() store.UsageRepo { return s.usage }

// Holds 返回预扣仓储。
func (s *Store) Holds() store.HoldRepo { return s.holds }

// Orders 返回订单仓储。
func (s *Store) Orders() store.OrderRepo { return s.orders }

// Redemptions 返回卡密仓储。
func (s *Store) Redemptions() store.RedemptionRepo { return s.redemptions }

// Commissions 返回佣金仓储。
func (s *Store) Commissions() store.CommissionRepo { return s.commissions }

// Withdrawals 返回提现仓储。
func (s *Store) Withdrawals() store.WithdrawalRepo { return s.withdrawals }

// Invoices 返回发票仓储。
func (s *Store) Invoices() store.InvoiceRepo { return s.invoices }

// Settings 返回配置仓储。
func (s *Store) Settings() store.SettingRepo { return s.settings }

// Audits 返回审计仓储。
func (s *Store) Audits() store.AuditRepo { return s.audits }

// DB 暴露底层连接池，供 healthz/readyz 探测与运维脚本使用。
func (s *Store) DB() *sql.DB { return s.db }

// Ping 健康检查。
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("store/mysql: ping 失败: %w", translateError(err))
	}
	return nil
}

// SchemaVersion 读取 golang-migrate 的 schema_migrations.version。
// 表不存在（尚未迁移）或表为空时返回 0 且不报错 —— /readyz 依赖此语义判断「未初始化」。
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, "SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1").Scan(&v)
	switch {
	case err == nil:
		if v < 0 {
			return 0, nil
		}
		return int(v), nil
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case isMissingTable(err):
		return 0, nil
	default:
		return 0, fmt.Errorf("store/mysql: 读取迁移版本失败: %w", translateError(err))
	}
}

// Close 释放连接池。
func (s *Store) Close() error { return s.db.Close() }
