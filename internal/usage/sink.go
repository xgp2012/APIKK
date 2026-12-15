// Package usage 实现计量事件的异步批量落库（plan 7.3 的 M0 简化形态）。
//
// 数据面只调用非阻塞的 Enqueue：永远是 O(1)、永不阻塞请求、永不因为 MySQL 抖动拖慢热路径。
// 缓冲满则丢弃并计数（M0 允许丢明细，对账/聚合兜底）；真正的生产形态是 Redis Streams。
//
// TODO(S6→M1): 把本 sink 的输入从进程内 channel 换成 Redis Stream `stream:usage:{shard}` 的
// 消费者组（gatehub / {instance_id}-{n}），保持 Enqueue/Run/Lag/Close 四个 API 不变：
// Enqueue 变成 XADD（失败落本地 spill），Run 变成 XREADGROUP + 批量写库后 XACK，
// Lag 变成 XINFO GROUPS 的 lag。调用方（internal/proxy）不需要改动。
package usage

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/store"
)

const (
	// EventBuffer 进程内缓冲条数（plan 7.3：写入不阻塞数据面）。
	EventBuffer = 8192
	// defaultBatchSize 单批上限（config usage.batch_size 缺省值）。
	defaultBatchSize = 500
	// defaultFlushInterval 定时刷盘间隔（config usage.flush_interval 缺省值）。
	defaultFlushInterval = 200 * time.Millisecond
	// closeDrainTimeout Close 等待排空的最长时间。
	closeDrainTimeout = 5 * time.Second
	// lagMetricName StreamLag 指标里的逻辑队列名（M0 没有 Stream，用同一指标暴露进程内积压）。
	lagMetricName = "usage"
)

// Sink 计量事件 sink。
type Sink struct {
	cfg *config.Config
	st  store.Store
	log *slog.Logger

	ch        chan model.UsageEvent
	batchSize int
	flushEach time.Duration

	// wake 用于「攒满一批立即刷」的通知（容量 1，合并重复通知）。
	wake chan struct{}
	quit chan struct{}

	pending atomic.Int64 // 已入队但未落库条数（= Lag）
	dropped atomic.Int64 // 因缓冲满丢弃条数
	flushed atomic.Int64 // 成功落库条数
	failed  atomic.Int64 // 落库失败条数

	closed  atomic.Bool
	running atomic.Bool
	started atomic.Bool

	quitOnce sync.Once
	doneOnce sync.Once
	done     chan struct{} // Run 退出（已排空）时关闭
}

// NewSink 构造 sink。st 为 nil 时所有写入降级为丢弃（便于 lite 模式/单测）。
func NewSink(cfg *config.Config, st store.Store, log *slog.Logger) *Sink {
	if log == nil {
		log = slog.Default()
	}
	batch := defaultBatchSize
	interval := defaultFlushInterval
	if cfg != nil {
		if cfg.Usage.BatchSize > 0 {
			batch = cfg.Usage.BatchSize
		}
		if cfg.Usage.FlushInterval > 0 {
			interval = cfg.Usage.FlushInterval
		}
	}
	return &Sink{
		cfg:       cfg,
		st:        st,
		log:       log,
		ch:        make(chan model.UsageEvent, EventBuffer),
		batchSize: batch,
		flushEach: interval,
		wake:      make(chan struct{}, 1),
		quit:      make(chan struct{}),
		done:      make(chan struct{}),
	}
}

// Enqueue 非阻塞入队。缓冲满直接丢弃并计数——绝不阻塞数据面。
func (s *Sink) Enqueue(ev model.UsageEvent) {
	if s.closed.Load() {
		s.dropped.Add(1)
		return
	}
	select {
	case s.ch <- ev:
		n := s.pending.Add(1)
		observability.StreamLag.WithLabelValues(lagMetricName).Set(float64(n))
		if int(n) >= s.batchSize {
			// 攒满一批，立刻叫醒 Run（非阻塞，容量 1 时通知会合并）。
			select {
			case s.wake <- struct{}{}:
			default:
			}
		}
	default:
		s.dropped.Add(1)
		observability.Degraded.WithLabelValues(lagMetricName).Set(1)
	}
}

// Lag 返回当前积压条数（已入队未落库）。
func (s *Sink) Lag() int64 { return s.pending.Load() }

// Dropped 返回因缓冲满丢弃的条数（观测/告警用）。
func (s *Sink) Dropped() int64 { return s.dropped.Load() }

// Flushed 返回成功落库条数（测试与运维自查用）。
func (s *Sink) Flushed() int64 { return s.flushed.Load() }

// Failed 返回落库失败条数。
func (s *Sink) Failed() int64 { return s.failed.Load() }

// Run 消费循环：每 flush_interval 或攒满 batch_size 条批量写库；ctx 取消时排空剩余再返回。
// 同一 Sink 只允许一个 Run 协程（重复调用返回 nil）。
func (s *Sink) Run(ctx context.Context) error {
	if !s.running.CompareAndSwap(false, true) {
		return nil
	}
	s.started.Store(true)
	defer s.running.Store(false)
	defer s.doneOnce.Do(func() { close(s.done) })

	ticker := time.NewTicker(s.flushEach)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// 优雅退出：先把缓冲全部排空再返回（plan 7.3「worker 优雅退出」）。
			s.drain()
			return nil
		case <-s.quit:
			s.drain()
			return nil
		case <-ticker.C:
			s.flushAvailable(ctx)
		case <-s.wake:
			s.flushAvailable(ctx)
		}
	}
}

// flushAvailable 把缓冲里现有的批次尽量写完（单批不超过 batch_size）。
func (s *Sink) flushAvailable(ctx context.Context) {
	for {
		batch := s.pull(s.batchSize)
		if len(batch) == 0 {
			return
		}
		s.write(ctx, batch)
		if len(batch) < s.batchSize {
			return
		}
	}
}

// drain 排空：把缓冲里剩余事件全部写掉（忽略 ctx，用独立超时保证能落库）。
func (s *Sink) drain() {
	ctx, cancel := context.WithTimeout(context.Background(), closeDrainTimeout)
	defer cancel()
	for {
		batch := s.pull(s.batchSize)
		if len(batch) == 0 {
			return
		}
		s.write(ctx, batch)
	}
}

// pull 从缓冲里非阻塞取最多 n 条。
func (s *Sink) pull(n int) []model.UsageEvent {
	if n <= 0 {
		n = s.batchSize
	}
	out := make([]model.UsageEvent, 0, n)
	for i := 0; i < n; i++ {
		select {
		case ev := <-s.ch:
			out = append(out, ev)
		default:
			return out
		}
	}
	return out
}

// write 一批落库：明细 BatchInsert + 小时聚合 HourlyUpsert。
// 顺序上先写明细：聚合失败不影响明细记账（聚合可由离线任务重建）。
func (s *Sink) write(ctx context.Context, batch []model.UsageEvent) {
	defer func() {
		n := int64(len(batch))
		left := s.pending.Add(-n)
		observability.StreamLag.WithLabelValues(lagMetricName).Set(float64(left))
		if s.dropped.Load() == 0 {
			observability.Degraded.WithLabelValues(lagMetricName).Set(0)
		}
	}()
	if s.st == nil {
		s.failed.Add(int64(len(batch)))
		return
	}

	now := time.Now().UTC()
	logs := make([]model.UsageLog, 0, len(batch))
	for i := range batch {
		logs = append(logs, toLog(&batch[i], now))
	}

	start := time.Now()
	err := s.st.Usage().BatchInsert(ctx, logs)
	took := time.Since(start)
	observability.FlushBatchSize.Observe(float64(len(logs)))
	observability.FlushDuration.Observe(took.Seconds())

	if err != nil {
		s.failed.Add(int64(len(batch)))
		// M0 策略：写失败即丢弃（明细可丢、聚合与失败请求由对账/告警兜底）。
		// TODO(M1): 改为本地磁盘 spill（plan 7.3），恢复后回灌。
		s.log.Warn("计量批量写库失败，本批丢弃",
			"batch", len(batch), "took_ms", took.Milliseconds(), "err", err.Error())
		return
	}
	s.flushed.Add(int64(len(batch)))

	if err := s.st.Usage().HourlyUpsert(ctx, logs); err != nil {
		// 聚合失败只记 debug：小时聚合可由离线任务从明细重建。
		s.log.Debug("小时聚合写入失败", "batch", len(batch), "err", err.Error())
	}
}

// Close 停止接收并等待排空（幂等，最多等 closeDrainTimeout）。
func (s *Sink) Close() {
	s.closed.Store(true)
	s.quitOnce.Do(func() { close(s.quit) })

	if !s.started.Load() {
		// Run 从未启动：直接就地排空，保证不丢已入队事件。
		s.drain()
		return
	}
	select {
	case <-s.done:
	case <-time.After(closeDrainTimeout):
		s.log.Warn("计量 sink 关闭超时，可能有未落库事件", "lag", s.Lag(), "dropped", s.dropped.Load())
	}
}

// toLog UsageEvent → UsageLog（两者字段一一对应，channel_id 0 表示无渠道）。
func toLog(ev *model.UsageEvent, fallback time.Time) model.UsageLog {
	out := model.UsageLog{
		RequestID:         ev.RequestID,
		UserID:            ev.UserID,
		TokenID:           ev.TokenID,
		ModelSlug:         ev.ModelSlug,
		Group:             ev.Group,
		IsStream:          ev.IsStream,
		PromptTokens:      ev.PromptTokens,
		CompletionTokens:  ev.CompletionTokens,
		CacheReadTokens:   ev.CacheReadTokens,
		TotalTokens:       ev.TotalTokens,
		CostMicro:         ev.CostMicro,
		UpstreamCostMicro: ev.UpstreamCostMicro,
		RatioApplied:      ev.RatioApplied,
		UsageEstimated:    ev.UsageEstimated,
		StatusCode:        ev.StatusCode,
		ErrorCode:         ev.ErrorCode,
		LatencyMS:         ev.LatencyMS,
		TTFTMS:            ev.TTFTMS,
		UpstreamMS:        ev.UpstreamMS,
		ClientIP:          ev.ClientIP,
		CreatedAt:         ev.CreatedAt,
	}
	if ev.ChannelID != 0 {
		id := ev.ChannelID
		out.ChannelID = &id
	}
	if out.CreatedAt.IsZero() {
		out.CreatedAt = fallback
	}
	return out
}
