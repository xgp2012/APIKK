package cache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gatehub/gatehub/internal/config"
)

// keyPrefix 是所有 Redis 缓存键的统一前缀。
// 单实例下多个应用（gateway/worker/asynq）可能共用同一个 Redis DB，
// 统一前缀是隔离手段；auth 等调用方自带 "gh:" 前缀的键不会再被重复加前缀。
const keyPrefix = "gh:"

// Redis 的超时参数：缓存属于「加速层」，任何一次调用变慢都必须快速失败并
// 回落到调用方的本地缓存/降级路径，不允许拖住热路径（plan 12 节）。
const (
	redisDialTimeout        = 2 * time.Second
	redisReadTimeout        = 300 * time.Millisecond
	redisWriteTimeout       = 300 * time.Millisecond
	redisPoolTimeout        = 300 * time.Millisecond
	redisPingTimeout        = 3 * time.Second
	redisDefaultPoolSize    = 128
	redisDefaultConnMaxIdle = 5 * time.Minute
)

// Redis 是 Cache 接口的 Redis 实现（多实例共享缓存，ADR-002）。
//
// 失败语义：缓存不可用时读按 miss 处理、写与删除静默失败 —— 这与「缓存只做加速、
// 不做权威判定」的约定一致（plan 16.6）；涉及资金的操作不读缓存。
type Redis struct {
	cli *goredis.Client
}

// 编译期断言：*Redis 必须满足 Cache 契约。
var _ Cache = (*Redis)(nil)

// incrScript 原子自增并保证键有 TTL。
//
// 语义与 Memory.Incr 对齐：
//   - 键已存在且已有 TTL 时保留原 TTL（固定窗口不会被后续写延长）；
//   - 键不存在或没有 TTL 时按参数设置 TTL；
//   - ttl <= 0 时不设置过期（也对应 Memory 的「不过期」语义）。
//
// 用 EVALSHA 缓存脚本，go-redis 的 Script.Run 在 NOSCRIPT 时自动回退 EVAL
// 并重新缓存，因此实例重启/脚本被 FLUSH 后不需要人工干预。
var incrScript = goredis.NewScript(`
local v = redis.call('INCRBY', KEYS[1], ARGV[1])
if redis.call('TTL', KEYS[1]) < 0 and tonumber(ARGV[2]) > 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return v
`)

// NewRedis 建立 Redis 连接池并校验连通性。
// 连接失败直接返回错误，由调用方决定是否降级为 Memory（cmd/gateway 会降级并告警）。
func NewRedis(ctx context.Context, cfg *config.Config) (*Redis, error) {
	if cfg == nil {
		return nil, errors.New("cache/redis: 配置不能为空")
	}
	addr := strings.TrimSpace(cfg.Redis.Addr)
	if addr == "" {
		return nil, errors.New("cache/redis: redis.addr 不能为空")
	}
	poolSize := cfg.Redis.PoolSize
	if poolSize <= 0 {
		poolSize = redisDefaultPoolSize
	}
	cli := goredis.NewClient(&goredis.Options{
		Addr:            addr,
		Password:        cfg.Redis.Password,
		DB:              cfg.Redis.DB,
		PoolSize:        poolSize,
		DialTimeout:     redisDialTimeout,
		ReadTimeout:     redisReadTimeout,
		WriteTimeout:    redisWriteTimeout,
		PoolTimeout:     redisPoolTimeout,
		ConnMaxIdleTime: redisDefaultConnMaxIdle,
	})

	pingCtx, cancel := context.WithTimeout(ctx, redisPingTimeout)
	defer cancel()
	if err := cli.Ping(pingCtx).Err(); err != nil {
		_ = cli.Close()
		return nil, fmt.Errorf("cache/redis: 连接 %s 失败: %w", addr, err)
	}
	return &Redis{cli: cli}, nil
}

// Client 暴露底层客户端（供 pub/sub 失效广播等扩展使用；调用方不应借此绕过 Cache 接口）。
func (r *Redis) Client() *goredis.Client { return r.cli }

// Get 读取缓存。未命中、键类型错误、连接失败统一返回 (nil,false)，缓存层不向调用方
// 抛错（Get 的契约本来就没有 error 返回值）。
func (r *Redis) Get(ctx context.Context, key string) ([]byte, bool) {
	if r == nil || r.cli == nil || key == "" {
		return nil, false
	}
	b, err := r.cli.Get(ctx, redisKey(key)).Bytes()
	if err != nil {
		return nil, false
	}
	return b, true
}

// Set 写入缓存。ttl<=0 表示不过期（与 Memory 实现一致）。
// 失败静默：调用方随后可能读到旧值或 miss，都不会影响正确性。
func (r *Redis) Set(ctx context.Context, key string, val []byte, ttl time.Duration) {
	if r == nil || r.cli == nil || key == "" {
		return
	}
	if ttl < 0 {
		ttl = 0
	}
	_ = r.cli.Set(ctx, redisKey(key), val, ttl).Err()
}

// Del 删除键（批量）。
func (r *Redis) Del(ctx context.Context, keys ...string) {
	if r == nil || r.cli == nil || len(keys) == 0 {
		return
	}
	prefixed := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == "" {
			continue
		}
		prefixed = append(prefixed, redisKey(k))
	}
	if len(prefixed) == 0 {
		return
	}
	_ = r.cli.Del(ctx, prefixed...).Err()
}

// Incr 原子自增并确保键有 TTL，返回自增后的值。
// 与 Memory.Incr 的一致性：已存在的 TTL 不会被刷新；值非数字时 Redis 直接报错，
// 这里把错误上抛（调用方据此判断「键被污染」并自行清理）。
func (r *Redis) Incr(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if r == nil || r.cli == nil {
		return 0, errors.New("cache/redis: 客户端未初始化")
	}
	if key == "" {
		return 0, errors.New("cache/redis: 键不能为空")
	}
	ttlMS := int64(0)
	if ttl > 0 {
		ttlMS = ttl.Milliseconds()
		if ttlMS <= 0 {
			ttlMS = 1
		}
	}
	v, err := incrScript.Run(ctx, r.cli, []string{redisKey(key)}, delta, ttlMS).Int64()
	if err != nil {
		return 0, fmt.Errorf("cache/redis: incr %q: %w", key, err)
	}
	return v, nil
}

// Ping 健康检查（/readyz 使用）。
func (r *Redis) Ping(ctx context.Context) error {
	if r == nil || r.cli == nil {
		return errors.New("cache/redis: 客户端未初始化")
	}
	if err := r.cli.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("cache/redis: ping 失败: %w", err)
	}
	return nil
}

// Close 关闭连接池。
func (r *Redis) Close() error {
	if r == nil || r.cli == nil {
		return nil
	}
	return r.cli.Close()
}

// redisKey 给键加上统一前缀；已经以 gh: 开头的键原样返回，避免出现 gh:gh: 双层前缀
// （auth 等包在键里已经写了 gh: 前缀）。
func redisKey(key string) string {
	if strings.HasPrefix(key, keyPrefix) {
		return key
	}
	return keyPrefix + key
}
