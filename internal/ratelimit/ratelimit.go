// Package ratelimit 提供限流抽象。多机语义（ADR-002）：权威计数一律在共享存储（Redis），
// 本地实现只作为 Redis 抖动时的降级层，降级期间阈值放宽 FallbackFactor 倍并标记 Degraded。
package ratelimit

import (
	"context"
	"sync"
	"time"
)

// Decision 一次限流判定结果。
type Decision struct {
	Allowed   bool
	Limit     int
	Remaining int
	ResetAt   time.Time
	Degraded  bool
}

// Limiter 限流器接口。
type Limiter interface {
	// Allow 在 window 窗口内对 key 计数 +1，超过 limit 则拒绝。
	Allow(ctx context.Context, key string, limit int, window time.Duration) (Decision, error)
	Ping(ctx context.Context) error
	Close() error
}

type bucket struct {
	windowStart time.Time
	count       int
}

// MemoryLimiter 进程内固定窗口限流器。
type MemoryLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	now     func() time.Time
	stop    chan struct{}
}

// NewMemory 创建内存限流器。
func NewMemory() *MemoryLimiter {
	m := &MemoryLimiter{buckets: make(map[string]*bucket), now: time.Now, stop: make(chan struct{})}
	go m.janitor(60 * time.Second)
	return m
}

func (m *MemoryLimiter) janitor(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			cutoff := m.now().Add(-5 * time.Minute)
			m.mu.Lock()
			for k, b := range m.buckets {
				if b.windowStart.Before(cutoff) {
					delete(m.buckets, k)
				}
			}
			m.mu.Unlock()
		}
	}
}

// Allow 固定窗口计数。
func (m *MemoryLimiter) Allow(_ context.Context, key string, limit int, window time.Duration) (Decision, error) {
	if limit <= 0 {
		return Decision{Allowed: true, Limit: 0, Remaining: 0, ResetAt: m.now().Add(window)}, nil
	}
	if window <= 0 {
		window = time.Second
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	b, ok := m.buckets[key]
	if !ok || now.Sub(b.windowStart) >= window {
		b = &bucket{windowStart: now}
		m.buckets[key] = b
	}
	b.count++
	d := Decision{
		Limit:     limit,
		ResetAt:   b.windowStart.Add(window),
		Remaining: limit - b.count,
	}
	if b.count > limit {
		d.Allowed = false
		d.Remaining = 0
		return d, nil
	}
	d.Allowed = true
	return d, nil
}

// Ping 健康检查。
func (m *MemoryLimiter) Ping(context.Context) error { return nil }

// Close 关闭。
func (m *MemoryLimiter) Close() error {
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	return nil
}
