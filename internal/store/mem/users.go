package mem

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/store"
)

// userRepo 用户仓储的内存实现。
//
// 与 MySQL 实现对齐的要点：
//   - Create 自动补齐 uuid / invite_code，UpdatedAt 与 CreatedAt 同值；
//   - GetByUUID / GetByUsername / GetByEmail / GetByInviteCode 过滤已注销账号，
//     GetByID 不过滤（对账需要看到注销账户的余额）；
//   - Update 不写额度字段（额度只能走 AddQuota/AddConsumed），已注销账号返回 ErrNoRows；
//   - List 过滤已注销账号，排序 id DESC，默认 20 条 / 上限 200 条。
type userRepo struct {
	s *Store
}

// 编译期断言。
var _ store.UserRepo = (*userRepo)(nil)

// Create 插入用户（ID 由存储分配，与 AUTO_INCREMENT 一致）。
// 唯一冲突返回 model.ErrDuplicate，调用方用 errors.Is 判定。
func (r *userRepo) Create(ctx context.Context, u *model.User) error {
	if u == nil {
		return fmt.Errorf("store/mem: 用户不能为空")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.TrimSpace(u.Username) == "" {
		return fmt.Errorf("store/mem: 用户名不能为空")
	}
	stored := cloneUser(u)
	if stored.UUID == "" {
		stored.UUID = uuid.NewString()
	}
	if stored.InviteCode == "" {
		code, err := security.InviteCode()
		if err != nil {
			return fmt.Errorf("store/mem: 生成邀请码失败: %w", err)
		}
		stored.InviteCode = code
	}
	if err := s.checkUserUnique(stored, 0); err != nil {
		return err
	}

	s.seqUser++
	stored.ID = s.seqUser
	stored.CreatedAt = s.stamp(stored.CreatedAt)
	stored.UpdatedAt = stored.CreatedAt
	if stored.Role == "" {
		stored.Role = model.RoleUser
	}
	if stored.Group == "" {
		stored.Group = "default"
	}
	if stored.Status == 0 {
		stored.Status = model.UserStatusActive
	}
	stored.LastLoginAt = s.stampPtr(stored.LastLoginAt)
	s.users[stored.ID] = stored
	s.indexUser(stored)
	*u = *cloneUser(stored) // 回填 ID/UUID/邀请码/时间，调用方后续可直接使用
	return nil
}

// GetByID 按主键读取（包含已注销账号：对账需要看到其余额与流水归属）。
func (r *userRepo) GetByID(ctx context.Context, id uint64) (*model.User, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneUser(u), nil
}

// GetByUUID 按对外 UUID 读取（不含已注销账号）。
func (r *userRepo) GetByUUID(ctx context.Context, uuid string) (*model.User, error) {
	return r.getActive(func(s *Store) (map[string]uint64, string) { return s.userByUUID, uuid })
}

// GetByUsername 按登录名读取（不含已注销账号）。
func (r *userRepo) GetByUsername(ctx context.Context, username string) (*model.User, error) {
	return r.getActive(func(s *Store) (map[string]uint64, string) { return s.userByName, username })
}

// GetByEmail 按邮箱读取（不含已注销账号；邮箱为空视为查不到）。
func (r *userRepo) GetByEmail(ctx context.Context, email string) (*model.User, error) {
	if email == "" {
		return nil, model.ErrNoRows
	}
	return r.getActive(func(s *Store) (map[string]uint64, string) { return s.userByEmail, email })
}

// GetByInviteCode 按邀请码读取（不含已注销账号）。
func (r *userRepo) GetByInviteCode(ctx context.Context, code string) (*model.User, error) {
	if code == "" {
		return nil, model.ErrNoRows
	}
	return r.getActive(func(s *Store) (map[string]uint64, string) { return s.userByInvite, code })
}

// getActive 按唯一索引查找未注销的用户（模拟 `... AND deleted_at IS NULL`）。
func (r *userRepo) getActive(pick func(*Store) (map[string]uint64, string)) (*model.User, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	idx, key := pick(s)
	id, ok := idx[key]
	if !ok {
		return nil, model.ErrNoRows
	}
	u, ok := s.users[id]
	if !ok || u.DeletedAt != nil {
		return nil, model.ErrNoRows
	}
	return cloneUser(u), nil
}

// Update 更新用户资料与状态。
//
// 与 MySQL 实现一致：只更新 username/email/password_hash/role/user_group/status/
// aff_ratio/aff_code_used/last_login_*；uuid、invite_code、inviter_id、额度字段与
// created_at 一律不被本方法改写（额度只能经 AddQuota/AddConsumed）。
// 已注销账号返回 model.ErrNoRows。
func (r *userRepo) Update(ctx context.Context, u *model.User) error {
	if u == nil || u.ID == 0 {
		return fmt.Errorf("store/mem: 更新用户需要 ID")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.users[u.ID]
	if !ok || cur.DeletedAt != nil {
		return model.ErrNoRows
	}
	if err := s.checkUserUnique(u, u.ID); err != nil {
		return err
	}

	stored := cloneUser(cur) // 先复制现状，再只覆盖允许更新的字段
	stored.Username = u.Username
	stored.Email = cloneStringPtr(u.Email)
	stored.PasswordHash = cloneStringPtr(u.PasswordHash)
	stored.Role = u.Role
	if stored.Role == "" {
		stored.Role = model.RoleUser
	}
	stored.Group = u.Group
	if stored.Group == "" {
		stored.Group = "default"
	}
	stored.Status = u.Status
	stored.AffRatioBps = u.AffRatioBps
	stored.AffCodeUsed = u.AffCodeUsed
	stored.LastLoginAt = s.stampPtr(u.LastLoginAt)
	stored.LastLoginIP = u.LastLoginIP
	stored.UpdatedAt = s.clock()

	s.dropUserIndex(cur)
	s.users[stored.ID] = stored
	s.indexUser(stored)
	return nil
}

// List 后台用户列表：关键词模糊匹配用户名/邮箱（uuid 精确匹配），其余条件精确匹配。
// 已注销账号不出现；排序 id DESC；默认 20 条、上限 200 条。
func (r *userRepo) List(ctx context.Context, q store.UserQuery) ([]model.User, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	keyword := strings.TrimSpace(q.Keyword)
	matched := make([]*model.User, 0, len(s.users))
	for _, u := range s.users {
		if u.DeletedAt != nil {
			continue
		}
		if q.Role != "" && string(u.Role) != q.Role {
			continue
		}
		if q.Group != "" && u.Group != q.Group {
			continue
		}
		if q.Status != nil && u.Status != *q.Status {
			continue
		}
		if keyword != "" {
			hit := containsFold(u.Username, keyword) || u.UUID == keyword
			if !hit && u.Email != nil {
				hit = containsFold(*u.Email, keyword)
			}
			if !hit {
				continue
			}
		}
		matched = append(matched, u)
	}
	sortByIDDesc(matched, func(u *model.User) uint64 { return u.ID })

	total := int64(len(matched))
	limit, offset := normPage(q.Limit, q.Offset)
	page := paginate(matched, limit, offset)
	out := make([]model.User, len(page))
	for i, u := range page {
		out[i] = *cloneUser(u)
	}
	return out, total, nil
}

// AddQuota 原子增减可用额度，返回变动后余额。
//
// 允许写入负值：本方法只做原子加减，不做余额校验 —— 与 MySQL 的
// `UPDATE users SET quota_available = quota_available + ?` 完全一致。
// 「是否允许透支」的判断属于调用方（quota.Reserve 先查余额再预扣），
// 这里拒绝负值会导致并发下的预扣与结算差额无法记账（plan 第 5 节不变量 1）。
// delta 为 0 时只读返回（避免调用方把「值未变化」误判为无此用户）。
func (r *userRepo) AddQuota(ctx context.Context, userID uint64, deltaMicro int64) (int64, error) {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[userID]
	if !ok {
		return 0, model.ErrNoRows
	}
	if deltaMicro != 0 {
		u.QuotaAvailable += deltaMicro
		u.UpdatedAt = s.clock()
	}
	return u.QuotaAvailable, nil
}

// AddConsumed 原子累加已消费额度。delta 为 0 直接返回 nil（与 MySQL 实现一致）。
// 负数属于编程错误（退款走 AddQuota），直接拒绝。
func (r *userRepo) AddConsumed(ctx context.Context, userID uint64, deltaMicro int64) error {
	if deltaMicro == 0 {
		return nil
	}
	if deltaMicro < 0 {
		return fmt.Errorf("store/mem: 已消费额度不允许减少: %d", deltaMicro)
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[userID]
	if !ok {
		return model.ErrNoRows
	}
	u.QuotaConsumed += deltaMicro
	u.UpdatedAt = s.clock()
	return nil
}

// CountByInviter 统计直接下级数量（不含已注销账号）。
func (r *userRepo) CountByInviter(ctx context.Context, inviterID uint64) (int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n int64
	for _, u := range s.users {
		if u.InviterID != nil && *u.InviterID == inviterID && u.DeletedAt == nil {
			n++
		}
	}
	return n, nil
}

// SoftDelete 匿名化注销：保留订单等财务记录，抹去身份字段，吊销全部令牌。
// 用户名改写为 deleted_<id>（与 MySQL 实现一致）；已注销账号再次调用返回 ErrNoRows。
func (r *userRepo) SoftDelete(ctx context.Context, userID uint64, at time.Time) error {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	u, ok := s.users[userID]
	if !ok || u.DeletedAt != nil {
		return model.ErrNoRows
	}
	when := s.stamp(at)
	s.dropUserIndex(u)

	// 用 id 生成不可枚举的占位用户名，保证用户名唯一性不被旧值占用。
	u.Username = fmt.Sprintf("deleted_%d", u.ID)
	u.Email = nil
	u.PasswordHash = nil
	u.Status = model.UserStatusDeleted
	u.DeletedAt = &when
	u.UpdatedAt = when
	s.indexUser(u)

	// 吊销该用户全部令牌（软删 + 禁用）。
	for _, tok := range s.tokens {
		if tok.UserID == userID && tok.DeletedAt == nil {
			t := when
			tok.DeletedAt = &t
			tok.Status = model.TokenStatusDisabled
		}
	}
	return nil
}

// checkUserUnique 校验 username/email/invite_code/uuid 唯一性。
// selfID 非 0 时跳过「与自己冲突」的情况（Update 场景）。
func (s *Store) checkUserUnique(u *model.User, selfID uint64) error {
	if id, ok := s.userByName[u.Username]; ok && id != selfID {
		return fmt.Errorf("用户名 %q: %w", u.Username, model.ErrDuplicate)
	}
	if u.Email != nil && *u.Email != "" {
		if id, ok := s.userByEmail[*u.Email]; ok && id != selfID {
			return fmt.Errorf("邮箱 %q: %w", *u.Email, model.ErrDuplicate)
		}
	}
	if u.InviteCode != "" {
		if id, ok := s.userByInvite[u.InviteCode]; ok && id != selfID {
			return fmt.Errorf("邀请码 %q: %w", u.InviteCode, model.ErrDuplicate)
		}
	}
	// MySQL 侧 users.uuid 建了唯一索引（uk_users_uuid），这里保持一致。
	if u.UUID != "" {
		if id, ok := s.userByUUID[u.UUID]; ok && id != selfID {
			return fmt.Errorf("用户 UUID %q: %w", u.UUID, model.ErrDuplicate)
		}
	}
	return nil
}

// indexUser 写入唯一索引。
func (s *Store) indexUser(u *model.User) {
	s.userByName[u.Username] = u.ID
	if u.Email != nil && *u.Email != "" {
		s.userByEmail[*u.Email] = u.ID
	}
	if u.InviteCode != "" {
		s.userByInvite[u.InviteCode] = u.ID
	}
	if u.UUID != "" {
		s.userByUUID[u.UUID] = u.ID
	}
}

// dropUserIndex 移除唯一索引（只删指向自己的条目，避免误删别人的索引）。
func (s *Store) dropUserIndex(u *model.User) {
	if id, ok := s.userByName[u.Username]; ok && id == u.ID {
		delete(s.userByName, u.Username)
	}
	if u.Email != nil && *u.Email != "" {
		if id, ok := s.userByEmail[*u.Email]; ok && id == u.ID {
			delete(s.userByEmail, *u.Email)
		}
	}
	if u.InviteCode != "" {
		if id, ok := s.userByInvite[u.InviteCode]; ok && id == u.ID {
			delete(s.userByInvite, u.InviteCode)
		}
	}
	if u.UUID != "" {
		if id, ok := s.userByUUID[u.UUID]; ok && id == u.ID {
			delete(s.userByUUID, u.UUID)
		}
	}
}
