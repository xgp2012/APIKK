package mem

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// channelRepo 渠道仓储的内存实现。
//
// 与 MySQL 实现对齐的要点：
//   - Create 校验 name/type/base_url/api_key_enc，KeyVersion 默认 1、Weight 默认 100、
//     TimeoutMS 默认 60000；
//   - ListByModel 的 group 为空表示「不限分组」（MySQL 用 `? = ” OR FIND_IN_SET`）；
//   - Update 对已软删渠道返回 ErrNoRows；
//   - SoftDelete 同时置禁用并禁用全部能力绑定（避免路由继续命中）。
type channelRepo struct {
	s *Store
}

var _ store.ChannelRepo = (*channelRepo)(nil)

// Create 插入渠道（名称不做唯一约束，与 MySQL DDL 一致）。
func (r *channelRepo) Create(ctx context.Context, c *model.Channel) error {
	if c == nil {
		return fmt.Errorf("store/mem: 渠道不能为空")
	}
	if c.Name == "" || c.Type == "" || c.BaseURL == "" {
		return fmt.Errorf("store/mem: 渠道缺少 name/type/base_url")
	}
	// 上游密钥允许为空：本地/内网渠道（如 vLLM、Ollama、自建反代）通常无鉴权。
	// 需要鉴权的渠道由控制面 handler 强制要求 api_key 非空，并在落库前加密。
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seqChannel++
	stored := cloneChannel(c)
	stored.ID = s.seqChannel
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	if stored.Status == 0 {
		stored.Status = model.ChannelStatusEnabled
	}
	if stored.KeyVersion == 0 {
		stored.KeyVersion = 1
	}
	if stored.Weight <= 0 {
		stored.Weight = 100
	}
	if stored.TimeoutMS <= 0 {
		stored.TimeoutMS = 60000
	}
	s.channels[stored.ID] = stored
	*c = *cloneChannel(stored)
	return nil
}

// GetByID 按主键读取（包含已软删渠道，供后台展示）。
func (r *channelRepo) GetByID(ctx context.Context, id uint64) (*model.Channel, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.channels[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneChannel(c), nil
}

// List 渠道列表：includeDisabled=false 时只返回 status=1（路由可用集合）。
// 排序与路由一致：priority DESC, weight DESC, id ASC。
func (r *channelRepo) List(ctx context.Context, includeDisabled bool) ([]model.Channel, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Channel, 0, len(s.channels))
	for _, c := range s.channels {
		if c.DeletedAt != nil {
			continue
		}
		if !includeDisabled && c.Status != model.ChannelStatusEnabled {
			continue
		}
		matched = append(matched, c)
	}
	sortChannels(matched)
	out := make([]model.Channel, len(matched))
	for i, c := range matched {
		out[i] = *cloneChannel(c)
	}
	return out, nil
}

// ListByModel 按「模型 + 分组」列出候选渠道（路由核心查询）。
// group 为空表示不限分组；空 GroupNames 同样表示全部分组。
func (r *channelRepo) ListByModel(ctx context.Context, modelSlug, group string) ([]model.Channel, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.Channel, 0, 8)
	for _, c := range s.channels {
		if c.DeletedAt != nil || c.Status != model.ChannelStatusEnabled {
			continue
		}
		if group != "" && !groupMatches(c.GroupNames, group) {
			continue
		}
		if !s.abilityEnabled(c.ID, modelSlug) {
			continue
		}
		matched = append(matched, c)
	}
	sortChannels(matched)
	out := make([]model.Channel, len(matched))
	for i, c := range matched {
		out[i] = *cloneChannel(c)
	}
	return out, nil
}

// Update 更新渠道可配置项（含密钥密文与 key_version，用于主密钥轮换）。
func (r *channelRepo) Update(ctx context.Context, c *model.Channel) error {
	if c == nil || c.ID == 0 {
		return fmt.Errorf("store/mem: 更新渠道需要 ID")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.channels[c.ID]
	if !ok || cur.DeletedAt != nil {
		return model.ErrNoRows
	}
	stored := cloneChannel(c)
	stored.CreatedAt = cur.CreatedAt
	stored.DeletedAt = nil
	s.channels[stored.ID] = stored
	return nil
}

// SoftDelete 软删渠道：同时置为禁用并禁用全部能力绑定（幂等保护见 ErrNoRows 语义）。
func (r *channelRepo) SoftDelete(ctx context.Context, id uint64, at time.Time) error {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.channels[id]
	if !ok || c.DeletedAt != nil {
		return model.ErrNoRows
	}
	ts := s.stamp(at)
	c.DeletedAt = &ts
	c.Status = model.ChannelStatusDisabled
	if abilities, ok := s.abilities[id]; ok {
		for i := range abilities {
			abilities[i].Enabled = false
		}
	}
	return nil
}

// SetAbilities 整体替换渠道能力（对应 MySQL 的 DELETE + 多值 INSERT）。
// 名称去空白、去重，不产生 uk_ability 冲突；渠道不存在返回 ErrNoRows。
func (r *channelRepo) SetAbilities(ctx context.Context, channelID uint64, models []string) error {
	if channelID == 0 {
		return fmt.Errorf("store/mem: SetAbilities 渠道 ID 为空")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.channels[channelID]; !ok {
		return model.ErrNoRows
	}
	seen := make(map[string]struct{}, len(models))
	out := make([]model.ChannelAbility, 0, len(models))
	for _, name := range models {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		s.seqAbility++
		out = append(out, model.ChannelAbility{
			ID:        s.seqAbility,
			ChannelID: channelID,
			ModelName: name,
			Enabled:   true,
		})
	}
	if len(out) == 0 {
		delete(s.abilities, channelID)
		return nil
	}
	s.abilities[channelID] = out
	return nil
}

// ListAbilities 列出渠道能力（按模型名升序）。
func (r *channelRepo) ListAbilities(ctx context.Context, channelID uint64) ([]model.ChannelAbility, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.channels[channelID]; !ok {
		return nil, model.ErrNoRows
	}
	stored := s.abilities[channelID]
	out := make([]model.ChannelAbility, len(stored))
	for i, a := range stored {
		out[i] = cloneAbility(a)
	}
	slices.SortStableFunc(out, func(a, b model.ChannelAbility) int {
		switch {
		case a.ModelName < b.ModelName:
			return -1
		case a.ModelName > b.ModelName:
			return 1
		}
		return 0
	})
	return out, nil
}

// SetStatus 更新渠道状态与最近错误（熔断/恢复/手动禁用均走这里）。
// last_tested_at 与 MySQL 实现一致置为当前时间。
func (r *channelRepo) SetStatus(ctx context.Context, id uint64, status int8, lastError string) error {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.channels[id]
	if !ok {
		return model.ErrNoRows
	}
	c.Status = status
	if lastError == "" {
		c.LastError = nil
	} else {
		e := lastError
		c.LastError = &e
	}
	now := s.clock()
	c.LastTestedAt = &now
	return nil
}

// sortChannels 路由排序：priority DESC，weight DESC，id ASC（确定性兜底）。
func sortChannels(list []*model.Channel) {
	slices.SortStableFunc(list, func(a, b *model.Channel) int {
		switch {
		case a.Priority != b.Priority:
			if a.Priority > b.Priority {
				return -1
			}
			return 1
		case a.Weight != b.Weight:
			if a.Weight > b.Weight {
				return -1
			}
			return 1
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
}

// groupMatches 渠道分组匹配：空名单表示对全部分组可用。
func groupMatches(groups []string, group string) bool {
	if len(groups) == 0 {
		return true
	}
	for _, g := range groups {
		if g == group {
			return true
		}
	}
	return false
}

// abilityEnabled 判断渠道是否绑定了某模型且启用。必须在持有读锁时调用。
func (s *Store) abilityEnabled(channelID uint64, modelSlug string) bool {
	for _, a := range s.abilities[channelID] {
		if a.ModelName == modelSlug && a.Enabled {
			return true
		}
	}
	return false
}
