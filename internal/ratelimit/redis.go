package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gatehub/gatehub/internal/config"
)

// 限流器的连接与超时参数。限流在鉴权之后、转发之前的热路径上，任何 Redis
// 抖动都必须快速失败，由调用方切换到本地桶降级（阈值放宽 FallbackFactor 倍）。
const (
	rlDialTimeout  = 2 * time.Second
	rlReadTimeout  = 300 * time.Millisecond
	rlWriteTimeout = 300 * time.Millisecond
	rlPoolTimeout  = 300 * time.Millisecond
	rlPingTimeout  = 3 * time.Second
	rlDefaultPool  = 128
	// rlKeyPrefix 全局限流键前缀（与 cache 的 gh: 前缀保持一致）。
	rlKeyPrefix = "gh:rl:"
	// rlDefaultWindow 窗口非法时的兜底窗口（与 MemoryLimiter 一致）。
	rlDefaultWindow = time.Second
)

// counterScript 固定窗口原子计数：
//
//	INCR key                    -- 计数 +1（原子，跨实例无竞争）
//	PEXPIRE key window_ms       -- 仅首次计数时设置窗口长度，后续不再刷新
//	PTTL key                    -- 返回剩余窗口，用于回填 ResetAt
//
// 返回 {count, pttl_ms}。用 EVALSHA 缓存脚本，go-redis 的 Script.Run 在
// NOSCRIPT（实例重启 / SCRIPT FLUSH）时自动回退 EVAL 并重新缓存，
// 因此不需要额外的脚本预热逻辑（plan 12 节「EVALSHA 缓存，失败回退 EVAL」）。
var counterScript = goredis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
local pttl = redis.call('PTTL', KEYS[1])
return {n, pttl}
`)

// RedisLimiter 是 Limiter 接口的 Redis 实现：跨实例共享的固定窗口计数。
//
// 与 MemoryLimiter 的语义一致性：
//   - 窗口从「本窗口第一次计数」开始，到期后自然归零（不是滚动窗口）；
//   - limit <= 0 视为不限流，直接放行且不写 Redis；
//   - 计数超过 limit 后依然自增（ATTEMPT 计数），仅返回 Allowed=false，
//     这样 Retry-After 与超发统计都能反映真实压力。
type RedisLimiter struct {
	cli *goredis.Client
	// now 可注入时钟（测试用），生产为 time.Now。
	now func() time.Time
}

// 编译期断言：*RedisLimiter 必须满足 Limiter 契约。
var _ Limiter = (*RedisLimiter)(nil)

// NewRedisLimiter 建立 Redis 连接并校验连通性。连接失败直接返回错误，
// 由装配层决定是否降级为 MemoryLimiter（cmd/gateway 当前固定用内存实现）。
func NewRedisLimiter(ctx context.Context, cfg *config.Config) (*RedisLimiter, error) {
	if cfg == nil {
		return nil, errors.New("ratelimit/redis: 配置不能为空")
	}
	addr := strings.TrimSpace(cfg.Redis.Addr)
	if addr == "" {
		return nil, errors.New("ratelimit/redis: redis.addr 不能为空")
	}
	poolSize := cfg.Redis.PoolSize
	if poolSize <= 0 {
		poolSize = rlDefaultPool
	}
	cli := goredis.NewClient(&goredis.Options{
		Addr:         addr,
		Password:     cfg.Redis.Password,
		DB:           cfg.Redis.DB,
		PoolSize:     poolSize,
		DialTimeout:  rlDialTimeout,
		ReadTimeout:  rlReadTimeout,
		WriteTimeout: rlWriteTimeout,
		PoolTimeout:  rlPoolTimeout,
	})
	pingCtx, cancel := context.WithTimeout(ctx, rlPingTimeout)
	defer cancel()
	if err := cli.Ping(pingCtx).Err(); err != nil {
		_ = cli.Close()
		return nil, fmt.Errorf("ratelimit/redis: 连接 %s 失败: %w", addr, err)
	}
	return &RedisLimiter{cli: cli, now: time.Now}, nil
}

// Allow 在 window 窗口内对 key 计数 +1，超过 limit 则拒绝。
// 返回的 Decision 与 MemoryLimiter 保持字段语义一致（Degraded 恒为 false：
// 一旦 Redis 不可用，本方法返回 error，由上层决定降级策略）。
func (l *RedisLimiter) Allow(ctx context.Context, key string, limit int, window time.Duration) (Decision, error) {
	if l == nil || l.cli == nil {
		return Decision{}, errors.New("ratelimit/redis: 客户端未初始化")
	}
	if limit <= 0 {
		// 不限流：不写 Redis，返回与 MemoryLimiter 相同的形状。
		if window <= 0 {
			window = rlDefaultWindow
		}
		return Decision{Allowed: true, Limit: 0, Remaining: 0, ResetAt: l.now().Add(window)}, nil
	}
	if strings.TrimSpace(key) == "" {
		return Decision{}, errors.New("ratelimit/redis: 限流键不能为空")
	}
	if window <= 0 {
		window = rlDefaultWindow
	}
	windowMS := window.Milliseconds()
	if windowMS <= 0 {
		windowMS = 1
	}

	res, err := counterScript.Run(ctx, l.cli, []string{rlKeyPrefix + key}, windowMS).Int64Slice()
	if err != nil {
		return Decision{}, fmt.Errorf("ratelimit/redis: 计数 %q: %w", key, err)
	}
	if len(res) < 2 {
		return Decision{}, fmt.Errorf("ratelimit/redis: 脚本返回异常: %v", res)
	}
	count, pttlMS := res[0], res[1]
	if pttlMS < 0 {
		// 极端情况（键被外部清掉 TTL）：按完整窗口回报，避免 ResetAt 落在过去。
		pttlMS = windowMS
	}

	d := Decision{
		Limit:   limit,
		ResetAt: l.now().Add(time.Duration(pttlMS) * time.Millisecond),
	}
	if count > int64(limit) {
		d.Allowed = false
		d.Remaining = 0
		return d, nil
	}
	d.Allowed = true
	d.Remaining = limit - int(count)
	return d, nil
}

// Ping 健康检查。
func (l *RedisLimiter) Ping(ctx context.Context) error {
	if l == nil || l.cli == nil {
		return errors.New("ratelimit/redis: 客户端未初始化")
	}
	if err := l.cli.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("ratelimit/redis: ping 失败: %w", err)
	}
	return nil
}

// Close 关闭连接池。
func (l *RedisLimiter) Close() error {
	if l == nil || l.cli == nil {
		return nil
	}
	return l.cli.Close()
}
