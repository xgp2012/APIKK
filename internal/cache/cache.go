// Package cache 提供键值缓存抽象。约定：
//   - 本地实现（memory）只做加速，TTL 必须 ≤ config.Cache.LocalTTL；
//   - 涉及资金的操作（结算、扣费、兑换）不得依赖缓存结果做权威判定。
package cache

import (
	"context"
	"sync"
	"time"
)

// Cache 缓存接口。
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool)
	Set(ctx context.Context, key string, val []byte, ttl time.Duration)
	Del(ctx context.Context, key ...string)
	// Incr 原子自增（计数器），并确保 key 有 TTL。返回自增后的值。
	Incr(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
	Ping(ctx context.Context) error
	Close() error
}

// entry 内存缓存条目。
type entry struct {
	val     []byte
	expires time.Time
}

// Memory 进程内缓存实现（本地开发、单测、Redis 不可用时的降级层）。
type Memory struct {
	mu   sync.RWMutex
	data map[string]entry
	now  func() time.Time
	stop chan struct{}
}

// NewMemory 创建内存缓存，后台每 30s 清理一次过期键。
func NewMemory() *Memory {
	m := &Memory{data: make(map[string]entry), now: time.Now, stop: make(chan struct{})}
	go m.janitor(30 * time.Second)
	return m
}

func (m *Memory) janitor(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			now := m.now()
			m.mu.Lock()
			for k, v := range m.data {
				if !v.expires.IsZero() && v.expires.Before(now) {
					delete(m.data, k)
				}
			}
			m.mu.Unlock()
		}
	}
}

// Get 读取缓存。
func (m *Memory) Get(_ context.Context, key string) ([]byte, bool) {
	m.mu.RLock()
	e, ok := m.data[key]
	m.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if !e.expires.IsZero() && e.expires.Before(m.now()) {
		m.mu.Lock()
		delete(m.data, key)
		m.mu.Unlock()
		return nil, false
	}
	out := make([]byte, len(e.val))
	copy(out, e.val)
	return out, true
}

// Set 写入缓存，ttl<=0 表示不过期。
func (m *Memory) Set(_ context.Context, key string, val []byte, ttl time.Duration) {
	e := entry{val: append([]byte(nil), val...)}
	if ttl > 0 {
		e.expires = m.now().Add(ttl)
	}
	m.mu.Lock()
	m.data[key] = e
	m.mu.Unlock()
}

// Del 删除键。
func (m *Memory) Del(_ context.Context, keys ...string) {
	m.mu.Lock()
	for _, k := range keys {
		delete(m.data, k)
	}
	m.mu.Unlock()
}

// Incr 原子自增。值非数字时按 0 处理。
func (m *Memory) Incr(_ context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.data[key]
	var cur int64
	if ok {
		cur = parseInt(e.val)
		if !e.expires.IsZero() && e.expires.Before(m.now()) {
			cur = 0
			ok = false
		}
	}
	cur += delta
	ne := entry{val: []byte(formatInt(cur))}
	if ttl > 0 {
		if ok && !e.expires.IsZero() {
			ne.expires = e.expires
		} else {
			ne.expires = m.now().Add(ttl)
		}
	}
	m.data[key] = ne
	return cur, nil
}

// Ping 健康检查。
func (m *Memory) Ping(context.Context) error { return nil }

// Close 停止后台清理。
func (m *Memory) Close() error {
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	return nil
}
