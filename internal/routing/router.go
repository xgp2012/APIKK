// Package routing 实现渠道选择、分组排序、熔断与并发保护（数据面热路径，plan 7.4）。
//
// 设计约束：
//  1. Pick 的常规路径不读 MySQL：候选渠道由 store.Channels().ListByModel 提供（S1/S2 实现内部带缓存），
//     熔断状态与并发计数走 cache（Redis），只有「精确匹配失败需要查别名」这种罕见路径才会读 models 表，
//     且结果在 cache 里缓存 60s。
//  2. 熔断的滑动窗口放在进程内（每渠道最近 50 次结果），状态变更写 cache 供其他实例共享；
//     多实例下最终一致，允许最多一个窗口的偏差（plan 16.6「本地缓存只做加速」）。
//  3. 加权轮询用进程内原子/互斥状态实现平滑加权轮询（SWRR）。多实例时每个实例的轮询相位独立，
//     整体效果近似「按 weight 加权随机」，误差随请求数收敛；若要严格全局均衡需把权重放在 Redis
//     原子脚本里（M1 再做，见 plan 7.4）。
package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/store"
)

const (
	// windowSize 滑动窗口长度（最近 50 次结果）。
	windowSize = 50
	// consecFailOpen 连续失败阈值。
	consecFailOpen = 5
	// concTTL 渠道并发计数的 TTL（每次请求都会刷新；流式长连接超时后计数自然归零）。
	concTTL = 30 * time.Second
	// circuitKeyPrefix 熔断状态键（plan 7.4）。
	circuitKeyPrefix = "gh:circuit:"
	// concKeyPrefix 渠道并发计数键。
	concKeyPrefix = "gh:conc:"
	// modelsCacheKey 别名/通配用的模型目录缓存键。
	modelsCacheKey = "gh:route:models"
	// modelsCacheTTL 模型目录缓存时间（热路径只在精确匹配失败时用到）。
	modelsCacheTTL = 60 * time.Second
	// circuitRecheck 跨实例熔断状态的本地读取间隔（限制 Redis 往返，1 次/渠道/5s）。
	circuitRecheck = 5 * time.Second
)

// 熔断状态缓存体。
type circuitState struct {
	Open      bool  `json:"open"`
	UntilMS   int64 `json:"until_ms"`
	OpenTimes int   `json:"open_times"`
	AtMS      int64 `json:"at_ms"`
}

// channelHealth 单渠道进程内健康状态。
type channelHealth struct {
	// fails 滑动窗口环形缓冲（true = 失败）。
	fails     [windowSize]bool
	idx       int
	filled    int
	consec    int       // 连续失败次数
	openUntil time.Time // 熔断截止时间（now < openUntil 视为 open）
	openTimes int       // 已打开次数，用于指数退避
	lastCheck time.Time // 上次向 cache 校验跨实例状态的时间
}

// failureRate 当前窗口错误率；窗口为空返回 0。
func (h *channelHealth) failureRate() float64 {
	if h.filled == 0 {
		return 0
	}
	n := 0
	for i := 0; i < h.filled; i++ {
		if h.fails[i] {
			n++
		}
	}
	return float64(n) / float64(h.filled)
}

// record 记录一次结果。
func (h *channelHealth) record(fail bool) {
	h.fails[h.idx] = fail
	h.idx = (h.idx + 1) % windowSize
	if h.filled < windowSize {
		h.filled++
	}
}

// swrr 平滑加权轮询状态（单个 model+group+priority 组合一份）。
type swrr struct {
	ids     []uint64 // 已排序，保证指纹稳定
	weights map[uint64]int
	cw      map[uint64]int
}

// next 返回本轮选中的渠道 ID（标准 SWRR：先各自加权重，取最大者再减去总权重）。
func (s *swrr) next() uint64 {
	var best uint64
	var bestCW int
	total := 0
	for _, id := range s.ids {
		w := s.weights[id]
		s.cw[id] += w
		total += w
		if s.cw[id] > bestCW || best == 0 {
			best, bestCW = id, s.cw[id]
		}
	}
	s.cw[best] -= total
	return best
}

// Router 渠道路由器。并发安全。
type Router struct {
	cfg *config.Config
	st  store.Store
	ch  cache.Cache
	log *slog.Logger
	now func() time.Time

	mu     sync.Mutex
	health map[uint64]*channelHealth
	rr     map[string]*swrr
}

// NewRouter 构造路由器。
func NewRouter(cfg *config.Config, st store.Store, ch cache.Cache, log *slog.Logger) *Router {
	if log == nil {
		log = slog.Default()
	}
	if cfg == nil {
		cfg = config.Default()
	}
	return &Router{
		cfg:    cfg,
		st:     st,
		ch:     ch,
		log:    log,
		now:    time.Now,
		health: make(map[uint64]*channelHealth),
		rr:     make(map[string]*swrr),
	}
}

// Pick 选择一个可用渠道。
//
// 过滤顺序：候选查询 → status=1 → 排除列表 → 熔断 → 并发上限 → 排序（priority DESC + SWRR）。
// 选中后会对该渠道的并发计数 +1，调用方必须在请求结束后调用 Release。
func (r *Router) Pick(ctx context.Context, modelSlug, group string, exclude []uint64) (*model.Channel, error) {
	if r.st == nil {
		return nil, model.NewError(503, model.ErrNoAvailableChannel, "路由未初始化")
	}
	cands, err := r.candidates(ctx, modelSlug, group)
	if err != nil {
		return nil, model.Internal(fmt.Errorf("routing: 查询候选渠道: %w", err))
	}
	if len(cands) == 0 {
		return nil, model.NewError(503, model.ErrNoAvailableChannel,
			fmt.Sprintf("模型 %s 在当前分组 %s 无可用渠道", modelSlug, group))
	}

	ex := make(map[uint64]bool, len(exclude))
	for _, id := range exclude {
		ex[id] = true
	}

	now := r.now()
	usable := make([]model.Channel, 0, len(cands))
	for _, c := range cands {
		if c.Status != model.ChannelStatusEnabled {
			continue
		}
		if ex[c.ID] {
			continue
		}
		if r.circuitOpen(ctx, c.ID, now) {
			continue
		}
		usable = append(usable, c)
	}
	if len(usable) == 0 {
		return nil, model.NewError(503, model.ErrNoAvailableChannel,
			fmt.Sprintf("模型 %s 的渠道全部不可用（禁用/熔断）", modelSlug))
	}

	// 按偏好顺序逐个尝试：先按 priority + SWRR 选出最优渠道，若其并发已满则换下一个
	// （plan 12「超限请求选择下一渠道而非排队」）。并发计数只在真正选中时占用。
	remaining := usable
	for len(remaining) > 0 {
		picked := r.choose(modelSlug, group, remaining)
		if picked == nil {
			break
		}
		if r.acquireSlot(ctx, picked) {
			observability.ChannelConcurrency.WithLabelValues(strconv.FormatUint(picked.ID, 10)).Inc()
			return picked, nil
		}
		remaining = removeChannel(remaining, picked.ID)
	}
	return nil, model.NewError(503, model.ErrNoAvailableChannel,
		fmt.Sprintf("模型 %s 的渠道并发已满", modelSlug))
}

// removeChannel 从候选列表里剔除指定渠道（并发已满时换下一个用）。
func removeChannel(list []model.Channel, id uint64) []model.Channel {
	out := list[:0]
	for _, c := range list {
		if c.ID != id {
			out = append(out, c)
		}
	}
	return out
}

// Release 释放 Pick 占用的渠道并发额度（必须在请求结束后调用，defer 最合适）。
// 与 Pick 成对出现，保证 max_conns 信号量不漏。
func (r *Router) Release(channelID uint64) {
	if r.ch == nil || channelID == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := r.ch.Incr(ctx, concKeyPrefix+strconv.FormatUint(channelID, 10), -1, concTTL); err != nil {
		r.log.Debug("释放渠道并发计数失败", "channel", channelID, "err", err.Error())
	}
	observability.ChannelConcurrency.WithLabelValues(strconv.FormatUint(channelID, 10)).Dec()
}

// ReportSuccess 上报一次成功：清零连续失败，若处于半开则恢复。
func (r *Router) ReportSuccess(channelID uint64) {
	if channelID == 0 {
		return
	}
	r.mu.Lock()
	h := r.healthFor(channelID)
	wasOpen := !h.openUntil.IsZero()
	h.record(false)
	h.consec = 0
	if wasOpen {
		// 半开探测成功 → 关闭熔断并重置退避。
		h.openUntil = time.Time{}
		h.openTimes = 0
	}
	snapshot := *h
	r.mu.Unlock()

	if wasOpen {
		r.syncCircuit(context.Background(), channelID, &snapshot)
	}
	observability.ChannelCircuitState.WithLabelValues(strconv.FormatUint(channelID, 10)).Set(0)
}

// ReportFailure 上报一次失败，并按错误码决定是否计入渠道故障。
//
// 只统计「渠道侧」故障：429 / 5xx / 超时 / 鉴权失败 / 连接错误。
// 客户端侧错误（400/404/422/额度不足等）不算渠道问题，否则正常业务会把健康渠道熔断掉。
func (r *Router) ReportFailure(channelID uint64, code model.ErrorCode) {
	if channelID == 0 {
		return
	}
	r.mu.Lock()
	h := r.healthFor(channelID)
	now := r.now()

	if !channelFault(code) {
		// 不算故障：只清掉连续失败计数，避免“用户发错参数”把渠道拖入熔断。
		h.consec = 0
		r.mu.Unlock()
		return
	}

	h.record(true)
	h.consec++

	if now.Before(h.openUntil) {
		// 已经打开，保持原退避节奏，不重复放大。
		r.mu.Unlock()
		return
	}

	open := h.consec >= consecFailOpen
	if !open {
		minSamples := r.cfg.Routing.CircuitMinSamples
		if minSamples <= 0 {
			minSamples = 20
		}
		thr := r.cfg.Routing.CircuitErrorRate
		if thr <= 0 {
			thr = 0.5
		}
		if h.filled >= minSamples && h.failureRate() > thr {
			open = true
		}
	}
	if open {
		h.openUntil = now.Add(r.backoff(h.openTimes))
		h.openTimes++
	}
	snapshot := *h
	r.mu.Unlock()

	if open {
		r.log.Warn("渠道熔断",
			"channel", channelID,
			"code", string(code),
			"open_times", snapshot.openTimes,
			"until", snapshot.openUntil.Format(time.RFC3339))
		observability.ChannelCircuitState.WithLabelValues(strconv.FormatUint(channelID, 10)).Set(1)
		r.syncCircuit(context.Background(), channelID, &snapshot)
	}
}

// backoff 熔断时长指数退避：基础 60s，逐次翻倍，上限 600s。
func (r *Router) backoff(openTimes int) time.Duration {
	base := r.cfg.Routing.CircuitOpenSec
	if base <= 0 {
		base = 60 * time.Second
	}
	maxOpen := r.cfg.Routing.CircuitMaxOpen
	if maxOpen <= 0 {
		maxOpen = 600 * time.Second
	}
	if openTimes <= 0 {
		return base
	}
	d := float64(base) * math.Pow(2, float64(openTimes))
	if d > float64(maxOpen) {
		return maxOpen
	}
	return time.Duration(d)
}

// channelFault 错误码是否属于渠道侧故障。
func channelFault(code model.ErrorCode) bool {
	switch code {
	case model.ErrUpstreamRateLimit, model.ErrUpstreamError, model.ErrUpstreamTimeout,
		model.ErrUpstreamAuth, model.ErrInternal, model.ErrServiceUnavailable:
		return true
	}
	return false
}

// candidates 查询候选渠道：精确 → 别名 → 通配。
func (r *Router) candidates(ctx context.Context, slug, group string) ([]model.Channel, error) {
	if slug == "" {
		return nil, fmt.Errorf("routing: 空模型名")
	}
	chs, err := r.st.Channels().ListByModel(ctx, slug, group)
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	if len(chs) > 0 {
		return chs, nil
	}

	// 别名：models 表里的权威 slug（大小写/连字符差异）再查一次。
	if alias := r.aliasOf(ctx, slug); alias != "" && alias != slug {
		chs, err = r.st.Channels().ListByModel(ctx, alias, group)
		if err != nil && !isNotFound(err) {
			return nil, err
		}
		if len(chs) > 0 {
			r.log.Debug("模型别名命中", "requested", slug, "alias", alias)
			return chs, nil
		}
	}

	// 通配：渠道能力表的 model_name 允许写成 "gpt-4o-*" 这类前缀模式。
	for _, pattern := range wildcardPatterns(slug) {
		chs, err = r.st.Channels().ListByModel(ctx, pattern, group)
		if err != nil && !isNotFound(err) {
			return nil, err
		}
		if len(chs) > 0 {
			r.log.Debug("模型通配命中", "requested", slug, "pattern", pattern)
			return chs, nil
		}
	}
	return nil, nil
}

// aliasOf 在模型目录里查找 slug 的权威写法（忽略大小写与 '-'/'_' 差异）。
func (r *Router) aliasOf(ctx context.Context, slug string) string {
	slugs := r.modelSlugs(ctx)
	target := normalizeSlug(slug)
	for _, s := range slugs {
		if normalizeSlug(s) == target {
			return s
		}
	}
	return ""
}

// modelSlugs 读取模型目录 slug 列表，优先走 cache（60s），避免热路径打 MySQL。
func (r *Router) modelSlugs(ctx context.Context) []string {
	if r.ch != nil {
		if b, ok := r.ch.Get(ctx, modelsCacheKey); ok {
			var out []string
			if err := json.Unmarshal(b, &out); err == nil {
				return out
			}
		}
	}
	models, err := r.st.Models().List(ctx, false)
	if err != nil {
		r.log.Debug("读取模型目录失败", "err", err.Error())
		return nil
	}
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.Slug)
	}
	if r.ch != nil {
		if b, err := json.Marshal(out); err == nil {
			r.ch.Set(ctx, modelsCacheKey, b, modelsCacheTTL)
		}
	}
	return out
}

// wildcardPatterns 生成前缀通配候选（由长到短），例如
// "gpt-4o-mini-2024-07-18" → ["gpt-4o-mini-*", "gpt-4o-*", "gpt-*"]，最后补 "gpt-4o-mini-2024-07-18-*"。
func wildcardPatterns(slug string) []string {
	var out []string
	for i := len(slug) - 1; i > 0; i-- {
		if slug[i] == '-' || slug[i] == '_' || slug[i] == '.' || slug[i] == ':' {
			out = append(out, slug[:i]+"-*")
		}
	}
	out = append(out, slug+"-*")
	return out
}

// normalizeSlug 归一 slug 便于别名比较。
func normalizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "_", "-")
	return s
}

// acquireSlot 渠道并发保护：max_conns 用 cache 计数近似（TTL 30s），超限直接返回 false（换渠道而非排队）。
func (r *Router) acquireSlot(ctx context.Context, c *model.Channel) bool {
	max := c.MaxConns
	if max <= 0 || r.ch == nil {
		return true
	}
	key := concKeyPrefix + strconv.FormatUint(c.ID, 10)
	n, err := r.ch.Incr(ctx, key, 1, concTTL)
	if err != nil {
		// 计数不可用时放行（Redis 抖动不能让数据面整体不可用，plan 16.6 降级策略）。
		r.log.Debug("渠道并发计数失败，放行", "channel", c.ID, "err", err.Error())
		return true
	}
	if n > int64(max) {
		// 立刻归还，避免计数泄漏。
		if _, err := r.ch.Incr(ctx, key, -1, concTTL); err != nil {
			r.log.Debug("归还渠道并发计数失败", "channel", c.ID, "err", err.Error())
		}
		return false
	}
	return true
}

// circuitOpen 判断渠道是否处于熔断打开态；进程内状态优先，定期对齐 cache 里的跨实例状态。
func (r *Router) circuitOpen(ctx context.Context, channelID uint64, now time.Time) bool {
	r.mu.Lock()
	h := r.healthFor(channelID)
	open := now.Before(h.openUntil)
	needCheck := r.ch != nil && now.Sub(h.lastCheck) >= circuitRecheck
	if needCheck {
		h.lastCheck = now
	}
	var cached circuitState
	var hasCached bool
	if needCheck {
		if b, ok := r.ch.Get(ctx, circuitKeyPrefix+strconv.FormatUint(channelID, 10)); ok {
			if err := json.Unmarshal(b, &cached); err == nil {
				hasCached = true
			}
		}
	}
	r.mu.Unlock()

	if needCheck && hasCached {
		// 其他实例已熔断 → 本实例跟随；其他实例已恢复（半开）→ 本实例也放行探测。
		remoteOpen := cached.Open && now.UnixMilli() < cached.UntilMS
		r.mu.Lock()
		h = r.healthFor(channelID)
		if remoteOpen && !now.Before(h.openUntil) {
			h.openUntil = time.UnixMilli(cached.UntilMS)
			h.openTimes = cached.OpenTimes
		} else if !remoteOpen && !h.openUntil.IsZero() && !now.Before(h.openUntil) {
			h.openUntil = time.Time{}
		}
		open = now.Before(h.openUntil)
		r.mu.Unlock()
		if remoteOpen {
			observability.ChannelCircuitState.WithLabelValues(strconv.FormatUint(channelID, 10)).Set(1)
		}
	}
	return open
}

// syncCircuit 把本地熔断状态写入 cache（失败只记 debug：本地状态仍然生效）。
func (r *Router) syncCircuit(ctx context.Context, channelID uint64, h *channelHealth) {
	if r.ch == nil {
		return
	}
	now := r.now()
	st := circuitState{
		Open:      now.Before(h.openUntil),
		UntilMS:   h.openUntil.UnixMilli(),
		OpenTimes: h.openTimes,
		AtMS:      now.UnixMilli(),
	}
	if !st.Open {
		st.UntilMS = 0
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	ttl := time.Until(h.openUntil) + time.Minute
	if ttl < 2*time.Minute {
		ttl = 2 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	r.ch.Set(cctx, circuitKeyPrefix+strconv.FormatUint(channelID, 10), b, ttl)
}

// healthFor 取（或创建）渠道健康状态；调用方必须持 r.mu。
func (r *Router) healthFor(channelID uint64) *channelHealth {
	h, ok := r.health[channelID]
	if !ok {
		h = &channelHealth{}
		r.health[channelID] = h
	}
	return h
}

// choose 排序并选出渠道：priority DESC，同级平滑加权轮询。
func (r *Router) choose(modelSlug, group string, cands []model.Channel) *model.Channel {
	// 先按 priority 降序分组，只保留最高的一档：低优先级渠道仅作为高优先级不可用时的兜底，
	// 这里候选已过滤完可用性，所以直接取最高档即可。
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Priority != cands[j].Priority {
			return cands[i].Priority > cands[j].Priority
		}
		return cands[i].ID < cands[j].ID
	})
	top := cands[0].Priority
	var tier []model.Channel
	for _, c := range cands {
		if c.Priority == top {
			tier = append(tier, c)
		}
	}
	if len(tier) == 1 {
		return &tier[0]
	}

	ids := make([]uint64, 0, len(tier))
	byID := make(map[uint64]*model.Channel, len(tier))
	for i := range tier {
		ids = append(ids, tier[i].ID)
		byID[tier[i].ID] = &tier[i]
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	key := fmt.Sprintf("%s|%s|%d", normalizeSlug(modelSlug), group, top)
	r.mu.Lock()
	s, ok := r.rr[key]
	if !ok || !sameIDs(s.ids, ids) {
		s = &swrr{ids: ids, weights: make(map[uint64]int, len(ids)), cw: make(map[uint64]int, len(ids))}
		for i := range tier {
			w := tier[i].Weight
			if w <= 0 {
				w = 1
			}
			s.weights[tier[i].ID] = w
		}
		r.rr[key] = s
	}
	pickedID := s.next()
	r.mu.Unlock()

	if c, ok := byID[pickedID]; ok {
		cp := *c
		return &cp
	}
	return &tier[0]
}

// sameIDs 判断两份 ID 列表是否一致（用于轮询状态指纹）。
func sameIDs(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// isNotFound 仓储「没有记录」的判定（store 实现可能返回 model.ErrNoRows 或 nil）。
func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	if e, ok := err.(*model.GatewayError); ok {
		return e.HTTPStatus == 404 || e.Code == model.ErrNotFound
	}
	return strings.Contains(strings.ToLower(err.Error()), "no rows")
}

// OrderedCandidates 仅供控制面/排障展示：返回某模型在某分组下按优先级排序的候选渠道。
func (r *Router) OrderedCandidates(ctx context.Context, modelSlug, group string) ([]model.Channel, error) {
	chs, err := r.candidates(ctx, modelSlug, group)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(chs, func(i, j int) bool {
		if chs[i].Priority != chs[j].Priority {
			return chs[i].Priority > chs[j].Priority
		}
		return chs[i].ID < chs[j].ID
	})
	return chs, nil
}
