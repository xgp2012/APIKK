package cache

import (
	"context"
	"testing"
	"time"
)

// TestMemoryCacheContract 覆盖 Cache 接口的全部语义（Memory 实现即接口基准）：
// 未命中、TTL 过期、删除、原子自增与 TTL 保持。
func TestMemoryCacheContract(t *testing.T) {
	ctx := context.Background()
	c := NewMemory()
	t.Cleanup(func() { _ = c.Close() })

	if err := c.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	// 未命中
	if v, ok := c.Get(ctx, "missing"); ok || v != nil {
		t.Fatalf("未命中应以 (nil,false) 返回，得到 %v,%t", v, ok)
	}

	// 写入后可读，且返回的是副本（改返回值不污染缓存）
	c.Set(ctx, "k1", []byte("v1"), time.Minute)
	got, ok := c.Get(ctx, "k1")
	if !ok || string(got) != "v1" {
		t.Fatalf("Get = %q,%t", got, ok)
	}
	got[0] = 'X'
	again, _ := c.Get(ctx, "k1")
	if string(again) != "v1" {
		t.Fatalf("缓存值被外部修改污染: %q", again)
	}

	// ttl<=0 表示不过期
	c.Set(ctx, "forever", []byte("v"), 0)
	if _, ok := c.Get(ctx, "forever"); !ok {
		t.Fatalf("ttl=0 的键不应过期")
	}

	// 删除（批量）
	c.Set(ctx, "k2", []byte("v2"), time.Minute)
	c.Del(ctx, "k1", "k2")
	if _, ok := c.Get(ctx, "k1"); ok {
		t.Fatalf("k1 应已删除")
	}
	if _, ok := c.Get(ctx, "k2"); ok {
		t.Fatalf("k2 应已删除")
	}

	// 自增并确保 TTL
	n, err := c.Incr(ctx, "cnt", 5, time.Minute)
	if err != nil || n != 5 {
		t.Fatalf("Incr = %d, %v", n, err)
	}
	if n, err = c.Incr(ctx, "cnt", -2, time.Minute); err != nil || n != 3 {
		t.Fatalf("Incr 负增量 = %d, %v", n, err)
	}
	// 值不是数字时按 0 处理（Memory 契约）
	c.Set(ctx, "bad", []byte("not-a-number"), time.Minute)
	if n, err = c.Incr(ctx, "bad", 1, time.Minute); err != nil || n != 1 {
		t.Fatalf("非数字键 Incr = %d, %v", n, err)
	}

	// Close 幂等
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("重复 Close: %v", err)
	}
}

// TestMemoryCacheTTLExpiry 验证 TTL 到期后读不到（注入时钟，避免真实 sleep）。
func TestMemoryCacheTTLExpiry(t *testing.T) {
	ctx := context.Background()
	c := NewMemory()
	t.Cleanup(func() { _ = c.Close() })

	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	now := base
	c.now = func() time.Time { return now }

	c.Set(ctx, "short", []byte("v"), 10*time.Second)
	if _, ok := c.Get(ctx, "short"); !ok {
		t.Fatalf("写入后应立即命中")
	}

	now = base.Add(9 * time.Second)
	if _, ok := c.Get(ctx, "short"); !ok {
		t.Fatalf("未到期不应失效")
	}
	now = base.Add(11 * time.Second)
	if _, ok := c.Get(ctx, "short"); ok {
		t.Fatalf("到期后应失效")
	}

	// Incr 的 TTL 语义：已存在的键保留原过期时间，不因后续写而延长
	now = base
	c.Set(ctx, "window", []byte("0"), time.Minute)
	now = base.Add(30 * time.Second)
	if _, err := c.Incr(ctx, "window", 1, time.Minute); err != nil {
		t.Fatalf("Incr: %v", err)
	}
	now = base.Add(61 * time.Second)
	if _, ok := c.Get(ctx, "window"); ok {
		t.Fatalf("Incr 不应刷新已有 TTL")
	}
}
