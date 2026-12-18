package mem

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// settingRepo 键值配置仓储。
//
// 值统一存字符串：调用方自己决定是否 JSON（auth 的 usergroup:/refresh: 键就是 JSON 文本）。
// MySQL 侧把值存 JSON 列并用 jsonValueIn/jsonValueOut 往返，对调用方同样表现为可读字符串，
// 因此两端对外语义一致。
type settingRepo struct {
	s *Store
}

var _ store.SettingRepo = (*settingRepo)(nil)

// Get 读取配置；键不存在返回 model.ErrNoRows（不是空串，调用方需区分「未配置」）。
func (r *settingRepo) Get(ctx context.Context, key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("store/mem: 配置键不能为空")
	}
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.settings[key]
	if !ok {
		return "", model.ErrNoRows
	}
	return settingValueOut(v), nil
}

// settingValueOut 与 MySQL 侧 jsonValueOut 对齐：JSON 字符串取内层文本，其余保留 JSON 文本。
//
// 为什么要对齐：控制面 PATCH /admin/settings 会把纯文本按 JSON 字符串存储
// （settings.v 在各后端都是 JSON 语义）。若内存实现原样返回 `"Acme"`（带引号），
// 而 MySQL 返回 `Acme`，同一份代码在两种后端上就会看到不同的值——品牌名带引号这类
// 问题只会在 lite 模式复现。这里统一成「调用方看到的是值本身」。
func settingValueOut(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var s string
	if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
		return s
	}
	return raw
}

// Set 写入/覆盖配置。
func (r *settingRepo) Set(ctx context.Context, key, value string) error {
	if key == "" {
		return fmt.Errorf("store/mem: 配置键不能为空")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[key] = value
	return nil
}

// All 返回全部配置的快照（深拷贝，调用方可随意修改）。
func (r *settingRepo) All(ctx context.Context) (map[string]string, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]string, len(s.settings))
	for k, v := range s.settings {
		out[k] = settingValueOut(v)
	}
	return out, nil
}

// auditRepo 审计日志仓储：只追加，没有 Update/Delete 方法（与 plan 14.7 一致）。
type auditRepo struct {
	s *Store
}

var _ store.AuditRepo = (*auditRepo)(nil)

// Append 追加一条审计日志，CreatedAt 由存储写入（零值取当前 UTC 时间），ID 回填。
func (r *auditRepo) Append(ctx context.Context, a *model.AuditLog) error {
	if a == nil || strings.TrimSpace(a.Action) == "" {
		return fmt.Errorf("store/mem: 审计日志缺少 action")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seqAudit++
	stored := cloneAudit(a)
	stored.ID = s.seqAudit
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	s.audits = append(s.audits, stored)
	*a = *cloneAudit(stored)
	return nil
}

// List 按 id 倒序分页读取审计日志（默认 50 / 上限 500，与 mysql 实现一致）。
func (r *auditRepo) List(ctx context.Context, limit, offset int) ([]model.AuditLog, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.AuditLog, len(s.audits))
	copy(matched, s.audits)
	sortByIDDesc(matched, func(a *model.AuditLog) uint64 { return a.ID })

	total := int64(len(matched))
	limit, offset = page(limit, offset, 50, 500)
	rows := paginate(matched, limit, offset)
	out := make([]model.AuditLog, len(rows))
	for i, a := range rows {
		out[i] = *cloneAudit(a)
	}
	return out, total, nil
}

// ListFiltered 按动作与操作者过滤后分页（可选能力，接口未冻结该方法）。
// action 为空表示不过滤；actorID 为 nil 表示不过滤（含系统任务 NULL）。
func (r *auditRepo) ListFiltered(ctx context.Context, action string, actorID *uint64, limit, offset int) ([]model.AuditLog, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	action = strings.TrimSpace(action)
	matched := make([]*model.AuditLog, 0, len(s.audits))
	for _, a := range s.audits {
		if action != "" && a.Action != action {
			continue
		}
		if actorID != nil && (a.ActorID == nil || *a.ActorID != *actorID) {
			continue
		}
		matched = append(matched, a)
	}
	sortByIDDesc(matched, func(a *model.AuditLog) uint64 { return a.ID })

	total := int64(len(matched))
	limit, offset = page(limit, offset, 50, 500)
	rows := paginate(matched, limit, offset)
	out := make([]model.AuditLog, len(rows))
	for i, a := range rows {
		out[i] = *cloneAudit(a)
	}
	return out, total, nil
}
