package usage

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// fakeUsage 只实现 BatchInsert/HourlyUpsert，其余方法由嵌入的 nil 接口兜底（不会被调用）。
type fakeUsage struct {
	store.UsageRepo
	mu      sync.Mutex
	batches [][]model.UsageLog
	hourly  int
	fail    error
}

func (f *fakeUsage) BatchInsert(_ context.Context, logs []model.UsageLog) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	cp := make([]model.UsageLog, len(logs))
	copy(cp, logs)
	f.batches = append(f.batches, cp)
	return nil
}

func (f *fakeUsage) HourlyUpsert(context.Context, []model.UsageLog) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hourly++
	return nil
}

func (f *fakeUsage) inserted() []model.UsageLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.UsageLog
	for _, b := range f.batches {
		out = append(out, b...)
	}
	return out
}

func (f *fakeUsage) batchSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int, 0, len(f.batches))
	for _, b := range f.batches {
		out = append(out, len(b))
	}
	return out
}

func (f *fakeUsage) hourlyCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hourly
}

// fakeStore 用「嵌入接口 + 覆盖单个方法」的方式满足 store.Store，避免为 14 个仓储写样板。
type fakeStore struct {
	store.Store
	usage *fakeUsage
}

func (f *fakeStore) Usage() store.UsageRepo { return f.usage }

func newTestSink(batchSize int, interval time.Duration) (*Sink, *fakeStore) {
	cfg := config.Default()
	cfg.Usage.BatchSize = batchSize
	cfg.Usage.FlushInterval = interval
	fs := &fakeStore{usage: &fakeUsage{}}
	return NewSink(cfg, fs, slog.New(slog.DiscardHandler)), fs
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func ev(i int) model.UsageEvent {
	return model.UsageEvent{
		RequestID:        "req-" + string(rune('a'+i%26)),
		UserID:           1,
		TokenID:          2,
		ChannelID:        3,
		ModelSlug:        "gpt-4o-mini",
		Group:            "default",
		PromptTokens:     10,
		CompletionTokens: 20,
		TotalTokens:      30,
		CostMicro:        1000,
		StatusCode:       200,
		LatencyMS:        12,
	}
}

// TestSinkBatchFlush 验证：批量条数不超过 batch_size，且全部事件最终落库。
func TestSinkBatchFlush(t *testing.T) {
	sink, fs := newTestSink(500, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = sink.Run(ctx) }()

	const total = 1200
	for i := 0; i < total; i++ {
		sink.Enqueue(ev(i))
	}
	waitFor(t, "全部落库", func() bool { return sink.Flushed() == total })

	if got := len(fs.usage.inserted()); got != total {
		t.Fatalf("落库条数应为 %d，得到 %d", total, got)
	}
	sizes := fs.usage.batchSizes()
	var sum int
	maxSize := 0
	for _, n := range sizes {
		sum += n
		if n > maxSize {
			maxSize = n
		}
	}
	if sum != total {
		t.Fatalf("批量合计应为 %d，得到 %d (%v)", total, sum, sizes)
	}
	if maxSize > 500 {
		t.Fatalf("单批不应超过 batch_size=500，得到 %d (%v)", maxSize, sizes)
	}
	if len(sizes) < 2 {
		t.Fatalf("1200 条按 500 分批应至少 2 批，得到 %v", sizes)
	}
	if sink.Lag() != 0 {
		t.Fatalf("落库完成后 Lag 应为 0，得到 %d", sink.Lag())
	}
	if fs.usage.hourlyCalls() == 0 {
		t.Fatalf("应至少调用一次 HourlyUpsert")
	}
}

// TestSinkDropWhenFull 验证：缓冲满后丢弃并计数，绝不阻塞调用方。
func TestSinkDropWhenFull(t *testing.T) {
	sink, _ := newTestSink(500, time.Hour) // 不启动 Run，缓冲必然被填满
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < EventBuffer+100; i++ {
			sink.Enqueue(ev(i))
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("Enqueue 阻塞了调用方（必须非阻塞）")
	}
	if got := sink.Lag(); got != EventBuffer {
		t.Fatalf("缓冲应恰好装满 %d 条，得到 %d", EventBuffer, got)
	}
	if got := sink.Dropped(); got != 100 {
		t.Fatalf("丢弃条数应为 100，得到 %d", got)
	}
}

// TestSinkDrainOnCancel 验证：ctx 取消时排空剩余事件再返回。
func TestSinkDrainOnCancel(t *testing.T) {
	sink, fs := newTestSink(1000, time.Hour) // 间隔很长，只能靠取消触发的排空落库
	ctx, cancel := context.WithCancel(context.Background())

	runDone := make(chan error, 1)
	go func() { runDone <- sink.Run(ctx) }()

	for i := 0; i < 10; i++ {
		sink.Enqueue(ev(i))
	}
	cancel()

	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run 返回错误: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run 未在取消后返回")
	}
	if got := len(fs.usage.inserted()); got != 10 {
		t.Fatalf("取消前应排空 10 条，得到 %d", got)
	}
	if sink.Lag() != 0 {
		t.Fatalf("排空后 Lag 应为 0，得到 %d", sink.Lag())
	}
}

// TestSinkCloseDrains 验证：Close 在 Run 运行时也能等排空。
func TestSinkCloseDrains(t *testing.T) {
	sink, fs := newTestSink(1000, time.Hour)
	ctx := context.Background()
	go func() { _ = sink.Run(ctx) }()

	for i := 0; i < 5; i++ {
		sink.Enqueue(ev(i))
	}
	sink.Close()
	if got := len(fs.usage.inserted()); got != 5 {
		t.Fatalf("Close 应排空 5 条，得到 %d", got)
	}
	// 关闭后再入队：直接计为丢弃，不再阻塞。
	sink.Enqueue(ev(9))
	if sink.Dropped() != 1 {
		t.Fatalf("关闭后入队应计入丢弃，得到 %d", sink.Dropped())
	}
	sink.Close() // 幂等
}

func TestToLog(t *testing.T) {
	e := ev(1)
	e.CreatedAt = time.Time{}
	got := toLog(&e, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	if got.ChannelID == nil || *got.ChannelID != 3 {
		t.Fatalf("channel_id 应映射到指针字段")
	}
	if got.CreatedAt.IsZero() {
		t.Fatalf("CreatedAt 为空时应回填")
	}
	if got.CostMicro != e.CostMicro || got.TotalTokens != e.TotalTokens {
		t.Fatalf("字段映射不一致: %+v", got)
	}
	// channel_id=0 → nil（无渠道的成功请求）
	zero := ev(2)
	zero.ChannelID = 0
	if toLog(&zero, time.Now()).ChannelID != nil {
		t.Fatalf("channel_id=0 时应为 nil")
	}
}
