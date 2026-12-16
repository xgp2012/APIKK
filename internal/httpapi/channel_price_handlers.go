package httpapi

// 渠道模型显式价（channel_prices）管理端接口。
//
// 语义（product 决策：完全替代倍率）：
//   - 一条价格 = (渠道, 模型, 分组) 三元组上的显式单价；
//   - 命中时最终扣费 = 该单价，**不乘** group_ratio / model_ratio / time_ratio；
//   - 未命中回落到 model_pricing（全局价 × 倍率），行为不变。
//
// 绑定约束（写入时校验，避免「配了但永远不生效」的死数据）：
//   - 分组必须存在（usergroup:* 设置）；
//   - 该分组必须已经在该渠道的 group_names 里，否则请求路由不到这个渠道，
//     价格配了也不会命中 → 直接 400 要求先给渠道加分组。

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/model"
)

// channelPrices 渠道定价仓储（可选能力；未装配时相关接口返回 503）。
var channelPrices cpricing.Repo

// SetChannelPrices 装配渠道定价仓储（由 internal/app 在启动时调用）。
func SetChannelPrices(r cpricing.Repo) { channelPrices = r }

// channelPriceReady 未装配仓储时返回 503（fail-closed，不静默当作「没有渠道价」）。
func (s *Server) channelPriceReady(w http.ResponseWriter) bool {
	if channelPrices == nil {
		writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "渠道定价能力未装配"))
		return false
	}
	return true
}

// channelPriceRequest 渠道定价写入入参。
type channelPriceRequest struct {
	ChannelID       uint64       `json:"channel_id"`
	ChannelName     string       `json:"channel_name"` // 与 channel_id 二选一（后台列表拿不到数字 ID）
	ModelSlug       string       `json:"model_slug"`
	Group           string       `json:"group"`
	Mode            string       `json:"mode"`
	PriceInput      int64        `json:"price_input"`
	PriceOutput     int64        `json:"price_output"`
	PriceCacheRead  int64        `json:"price_cache_read"`
	PriceCacheWrite int64        `json:"price_cache_write"`
	PriceReasoning  int64        `json:"price_reasoning"`
	PricePerCall    int64        `json:"price_per_call"`
	Tiers           []model.Tier `json:"tiers"`
	EffectiveFrom   *string      `json:"effective_from"`
}

// handleAdminListChannelPrices GET /api/v1/admin/channel-prices?channel_id=&model_slug=&group=
func (s *Server) handleAdminListChannelPrices(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) || !s.channelPriceReady(w) {
		return
	}
	var (
		list []cpricing.Price
		err  error
	)
	if raw := queryString(r, "channel_id"); raw != "" {
		id, parseErr := parseUintSafe(raw)
		if parseErr != nil {
			writeError(w, model.BadRequest("channel_id 非法").WithParam("channel_id"))
			return
		}
		list, err = channelPrices.ListByChannel(r.Context(), id)
	} else {
		list, err = channelPrices.ListAll(r.Context())
	}
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	// 内存过滤（列表通常不大；MySQL 侧也只按 channel 索引查询）。
	slug := strings.TrimSpace(queryString(r, "model_slug"))
	group := strings.TrimSpace(queryString(r, "group"))
	if slug != "" || group != "" {
		filtered := make([]cpricing.Price, 0, len(list))
		for _, p := range list {
			if slug != "" && p.ModelSlug != slug {
				continue
			}
			if group != "" && p.Group != group {
				continue
			}
			filtered = append(filtered, p)
		}
		list = filtered
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].ModelSlug != list[j].ModelSlug {
			return list[i].ModelSlug < list[j].ModelSlug
		}
		if list[i].Group != list[j].Group {
			return list[i].Group < list[j].Group
		}
		return list[i].EffectiveFrom.After(list[j].EffectiveFrom)
	})
	writeList(w, s.decorateChannelPrices(r.Context(), list), int64(len(list)))
}

// adminChannelPrice 列表用的视图：补上渠道名称（前端列表只能拿到名称，拿不到数字 ID）。
type adminChannelPrice struct {
	cpricing.Price
	ChannelName string `json:"channel_name"`
}

// decorateChannelPrices 给渠道价补上渠道名称（渠道数通常是个位数，一次列表即可）。
func (s *Server) decorateChannelPrices(ctx context.Context, list []cpricing.Price) []adminChannelPrice {
	out := make([]adminChannelPrice, 0, len(list))
	names := map[uint64]string{}
	if channels, err := s.Store.Channels().List(ctx, true); err == nil {
		for i := range channels {
			names[channels[i].ID] = channels[i].Name
		}
	}
	for _, p := range list {
		out = append(out, adminChannelPrice{Price: p, ChannelName: names[p.ChannelID]})
	}
	return out
}

// handleAdminListChannelPricesOfChannel GET /api/v1/admin/channels/{id}/prices
func (s *Server) handleAdminListChannelPricesOfChannel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) || !s.channelPriceReady(w) {
		return
	}
	ch, err := s.loadChannel(r)
	if err != nil {
		writeError(w, err)
		return
	}
	list, err := channelPrices.ListByChannel(r.Context(), ch.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, s.decorateChannelPrices(r.Context(), list), int64(len(list)))
}

// handleAdminUpsertChannelPrice POST|PATCH /api/v1/admin/channel-prices
func (s *Server) handleAdminUpsertChannelPrice(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) || !s.channelPriceReady(w) {
		return
	}
	var req channelPriceRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.ChannelID == 0 && strings.TrimSpace(req.ChannelName) == "" {
		writeError(w, model.BadRequest("channel_id 或 channel_name 必须提供一个").WithParam("channel_id"))
		return
	}
	slug := strings.TrimSpace(req.ModelSlug)
	if slug == "" {
		writeError(w, model.BadRequest("model_slug 不能为空").WithParam("model_slug"))
		return
	}
	group := strings.TrimSpace(req.Group)
	if group == "" {
		group = "default"
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "":
		mode = model.PricingModePerToken
	case model.PricingModePerToken, model.PricingModePerCall, model.PricingModePerSecond, model.PricingModeTiered:
	default:
		writeError(w, model.BadRequest("mode 取值非法").WithParam("mode"))
		return
	}
	for _, v := range []int64{req.PriceInput, req.PriceOutput, req.PriceCacheRead, req.PriceCacheWrite, req.PriceReasoning, req.PricePerCall} {
		if v < 0 {
			writeError(w, model.BadRequest("价格不能为负").WithParam("price"))
			return
		}
	}

	// [1] 渠道必须存在且未删除（支持数字 ID 或精确名称）。
	ch, err := s.resolveChannelRef(r.Context(), req.ChannelID, req.ChannelName)
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.BadRequest("渠道不存在").WithParam("channel_id"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	req.ChannelID = ch.ID
	// [2] 模型必须在目录里。
	if _, err := s.Store.Models().GetBySlug(r.Context(), slug); err != nil {
		if isNotFound(err) {
			writeError(w, model.BadRequest("模型不存在: "+slug).WithParam("model_slug"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	// [3] 分组必须存在。
	if _, err := s.Store.Settings().Get(r.Context(), "usergroup:"+group); err != nil {
		if isNotFound(err) {
			writeError(w, model.BadRequest("分组不存在: "+group).WithParam("group"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	// [4] 绑定校验：分组必须已在该渠道的 group_names 里，否则这条价格永远不会命中。
	if !channelHasGroup(ch.GroupNames, group) {
		writeError(w, model.BadRequest(
			"该渠道未包含分组 "+group+"：请先在渠道上添加该分组，否则这个价格不会被任何请求命中",
		).WithParam("group"))
		return
	}

	effective := time.Now().UTC()
	if req.EffectiveFrom != nil && strings.TrimSpace(*req.EffectiveFrom) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.EffectiveFrom))
		if err != nil {
			writeError(w, model.BadRequest("effective_from 需为 RFC3339").WithParam("effective_from"))
			return
		}
		effective = t.UTC()
	}
	price := &cpricing.Price{
		ChannelID:       req.ChannelID,
		ModelSlug:       slug,
		Group:           group,
		Mode:            mode,
		PriceInput:      req.PriceInput,
		PriceOutput:     req.PriceOutput,
		PriceCacheRead:  req.PriceCacheRead,
		PriceCacheWrite: req.PriceCacheWrite,
		PriceReasoning:  req.PriceReasoning,
		PricePerCall:    req.PricePerCall,
		Tiers:           req.Tiers,
		EffectiveFrom:   effective,
	}
	// 改价属资金动作：审计先行（fail-closed）。
	if !s.mustAudit(w, r, "admin.channel_price_update", "channel_price:"+slug+"/"+group, map[string]any{
		"channel_id":     req.ChannelID,
		"mode":           mode,
		"price_input":    req.PriceInput,
		"price_output":   req.PriceOutput,
		"ratio_applied":  false, // 渠道价不乘倍率，审计里显式记下来
		"effective_from": effective,
	}) {
		return
	}
	if err := channelPrices.Upsert(r.Context(), price); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, adminChannelPrice{Price: *price, ChannelName: ch.Name})
}

// handleAdminDeleteChannelPrice DELETE /api/v1/admin/channel-prices/{id}
func (s *Server) handleAdminDeleteChannelPrice(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) || !s.channelPriceReady(w) {
		return
	}
	id, err := parseUintSafe(strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		writeError(w, model.BadRequest("渠道定价 ID 非法").WithParam("id"))
		return
	}
	if !s.mustAudit(w, r, "admin.channel_price_delete", "channel_price:"+urlParam(r, "id"), nil) {
		return
	}
	if err := channelPrices.Delete(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("渠道定价不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resolveChannelRef 按数字 ID 或精确名称定位渠道。
func (s *Server) resolveChannelRef(ctx context.Context, id uint64, name string) (*model.Channel, error) {
	if id != 0 {
		ch, err := s.Store.Channels().GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		return ch, nil
	}
	name = strings.TrimSpace(name)
	list, err := s.Store.Channels().List(ctx, true)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, model.ErrNoRows
}

// channelHasGroup 判断渠道的 group_names 是否包含指定分组（空列表视为 default）。
func channelHasGroup(groups []string, group string) bool {
	if len(groups) == 0 {
		return group == "default"
	}
	for _, g := range groups {
		if strings.EqualFold(strings.TrimSpace(g), group) {
			return true
		}
	}
	return false
}
