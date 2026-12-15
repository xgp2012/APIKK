//go:build redis

// 本文件只在显式开启 redis 构建标签时编译，避免默认 CI 依赖真实 Redis：
//
//	go test -tags=redis ./internal/cache/ -run TestRedisCache -v
//
// 连接地址取 GH_TEST_REDIS_ADDR（默认 127.0.0.1:6379）；连不上直接 Skip，
// 保证在没有 Redis 的机器上也不会误报失败（本机验证环境即无 Redis）。
package cache

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
)

// redisTestConfig 读取环境变量构造配置。
func redisTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	if addr := os.Getenv("GH_TEST_REDIS_ADDR"); addr != "" {
		cfg.Redis.Addr = addr
	}
	if pw := os.Getenv("GH_TEST_REDIS_PASSWORD"); pw != "" {
		cfg.Redis.Password = pw
	}
	if db := os.Getenv("GH_TEST_REDIS_DB"); db != "" {
		if v, err := strconv.Atoi(db); err == nil {
			cfg.Redis.DB = v
		}
	}
	return cfg
}

// TestRedisCacheContract 用真实 Redis 验证 Cache 接口契约（含统一前缀与 TTL 语义）。
func TestRedisCacheContract(t *testing.T) {
	cfg := redisTestConfig(t)
	ctx := context.Background()

	c, err := NewRedis(ctx, cfg)
	if err != nil {
		t.Skipf("Redis 不可用，跳过集成测试: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	if err := c.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	// 使用独立命名空间，避免污染开发库。
	ns := "test:" + strconv.FormatInt(time.Now().UnixNano(), 36) + ":"
	key := ns + "k1"
	t.Cleanup(func() { c.Del(context.Background(), key, ns+"cnt", ns+"ttl", ns+"forever") })

	// 未命中
	if _, ok := c.Get(ctx, key); ok {
		t.Fatalf("未命中应返回 false")
	}

	// 写读
	c.Set(ctx, key, []byte("v1"), time.Minute)
	got, ok := c.Get(ctx, key)
	if !ok || string(got) != "v1" {
		t.Fatalf("Get = %q,%t", got, ok)
	}

	// 前缀：键必须以 gh: 开头（ns 已经以 "test:" 开头，不含 gh:）
	if raw := c.Client().Get(ctx, keyPrefix+key).Val(); raw == "" {
		t.Fatalf("键未带组织前缀，实际存储键不符")
	}
	// 已带 gh: 前缀的键不会被重复加前缀
	ghKey := "gh:direct:test"
	c.Set(ctx, ghKey, []byte("v"), time.Minute)
	if raw := c.Client().Get(ctx, ghKey).Val(); raw != "v" {
		t.Fatalf("gh: 前缀键被错误改写")
	}
	c.Del(ctx, ghKey)

	// 删除
	c.Del(ctx, key)
	if _, ok := c.Get(ctx, key); ok {
		t.Fatalf("键应已删除")
	}

	// Incr + TTL 保持：先在已存在键上自增不刷新 TTL
	cntKey := ns + "cnt"
	n, err := c.Incr(ctx, cntKey, 3, 50*time.Millisecond)
	if err != nil || n != 3 {
		t.Fatalf("Incr = %d, %v", n, err)
	}
	if n, err = c.Incr(ctx, cntKey, -1, time.Minute); err != nil || n != 2 {
		t.Fatalf("Incr 负增量 = %d, %v", n, err)
	}
	ttl, err := c.Client().PTTL(ctx, keyPrefix+cntKey).Result()
	if err != nil {
		t.Fatalf("读取 PTTL: %v", err)
	}
	if ttl <= 0 || ttl > 50*time.Millisecond {
		t.Fatalf("Incr 刷新了已有 TTL: %v", ttl)
	}
	time.Sleep(80 * time.Millisecond)
	if _, ok := c.Get(ctx, cntKey); ok {
		t.Fatalf("TTL 到期后键应失效")
	}

	// ttl=0 不过期
	c.Set(ctx, ns+"forever", []byte("v"), 0)
	ttl, err = c.Client().PTTL(ctx, keyPrefix+ns+"forever").Result()
	if err != nil || ttl > 0 {
		t.Fatalf("ttl=0 应无过期时间，得到 %v,%v", ttl, err)
	}
}
