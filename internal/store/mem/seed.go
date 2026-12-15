package mem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
)

// 种子常量。
const (
	// rootUsername / rootPassword 本地开发管理员（生产由 gatehubctl 创建并立即改密）。
	rootUsername = "root"
	rootPassword = "Admin@12345"
	rootEmail    = "admin@localhost"
	// rootSeedQuotaMicro root 预置 10 元额度，便于本地立刻跑通「建令牌 → 调用 → 扣费」。
	rootSeedQuotaMicro = 10 * 1_000_000
)

// rootHashOnce 缓存 root 口令的 Argon2id 哈希。
// 理由：Argon2id(m=64MiB,t=3,p=4) 单次约 50–150ms，而密码是固定常量；
// 每次 Open 重新计算只会拖慢测试与冷启动，缓存一份不影响安全性。
var rootHashOnce struct {
	once sync.Once
	hash string
	err  error
}

// rootPasswordHash 返回 root 口令哈希（懒计算 + 缓存）。
func rootPasswordHash() (string, error) {
	rootHashOnce.once.Do(func() {
		rootHashOnce.hash, rootHashOnce.err = security.HashPassword(rootPassword)
	})
	return rootHashOnce.hash, rootHashOnce.err
}

// seed 预置基础数据：分组、模型目录与定价、root 管理员、站点配置键。
// 通过 store 自身的 API 写入，保证与运行期写入路径完全一致（唯一的写入口）。
func seed(ctx context.Context, s *Store) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("store/mem: 种子写入被取消: %w", err)
	}
	if err := seedGroups(ctx, s); err != nil {
		return err
	}
	if err := seedCatalog(ctx, s); err != nil {
		return err
	}
	if err := seedRoot(ctx, s); err != nil {
		return err
	}
	if err := seedSettings(ctx, s); err != nil {
		return err
	}
	return nil
}

// seedGroups 写入内置分组（plan D-03：default 1.00 / vip 0.85 / svip 0.75 / free 1.00 + RPM 3）。
// 键名 `usergroup:<name>` 与 auth.LoadUserGroup 读取的键一致。
func seedGroups(ctx context.Context, s *Store) error {
	for _, g := range builtinGroups() {
		raw, err := json.Marshal(g)
		if err != nil {
			return fmt.Errorf("store/mem: 序列化分组 %s: %w", g.Name, err)
		}
		if err := s.Settings().Set(ctx, "usergroup:"+g.Name, string(raw)); err != nil {
			return fmt.Errorf("store/mem: 写入分组 %s: %w", g.Name, err)
		}
	}
	return nil
}

// builtinGroups 内置分组定义（与 auth 包的内置兜底表保持一致的倍率）。
func builtinGroups() []model.UserGroup {
	return []model.UserGroup{
		{Name: "default", DisplayName: "默认分组", Ratio: 1.0, RPMLimit: 600, TPMLimit: 200000, Concurrency: 50, IsDefault: true, Description: "标准计费倍率 1.0"},
		{Name: "vip", DisplayName: "VIP 分组", Ratio: 0.85, RPMLimit: 900, TPMLimit: 400000, Concurrency: 100, Description: "计费倍率 0.85"},
		{Name: "svip", DisplayName: "SVIP 分组", Ratio: 0.75, RPMLimit: 1800, TPMLimit: 800000, Concurrency: 200, Description: "计费倍率 0.75"},
		{Name: "free", DisplayName: "免费试用", Ratio: 1.0, RPMLimit: 3, TPMLimit: 20000, Concurrency: 5, Description: "首日限额试用，RPM 3"},
	}
}

// seedModels 模型目录与定价占位值（微元 / 1K tokens，与 migrations 与 openstore 的种子一致）。
func seedModels() ([]model.ModelInfo, []model.ModelPricing) {
	models := []model.ModelInfo{
		{Slug: "gpt-4o-mini", DisplayName: "GPT-4o mini", Provider: "openai", Modality: "multimodal",
			ContextLen: intPtr(128000), MaxOutput: intPtr(16384),
			Description: strPtr("OpenAI 轻量多模态模型，适合高并发对话、分类与抽取任务。"),
			Features:    []string{"vision", "tools", "json_mode", "streaming"}, IsPublic: true, SortOrder: 100},
		{Slug: "gpt-4o", DisplayName: "GPT-4o", Provider: "openai", Modality: "multimodal",
			ContextLen: intPtr(128000), MaxOutput: intPtr(16384),
			Description: strPtr("OpenAI 旗舰多模态模型，兼顾推理质量与响应速度。"),
			Features:    []string{"vision", "tools", "json_mode", "streaming"}, IsPublic: true, SortOrder: 90},
		{Slug: "claude-3-5-sonnet", DisplayName: "Claude 3.5 Sonnet", Provider: "anthropic", Modality: "multimodal",
			ContextLen: intPtr(200000), MaxOutput: intPtr(8192),
			Description: strPtr("Anthropic 主力模型，长上下文与代码能力突出。"),
			Features:    []string{"vision", "tools", "streaming"}, IsPublic: true, SortOrder: 80},
		{Slug: "gemini-2.0-flash", DisplayName: "Gemini 2.0 Flash", Provider: "gemini", Modality: "multimodal",
			ContextLen: intPtr(1048576), MaxOutput: intPtr(8192),
			Description: strPtr("Google 高速多模态模型，百万级上下文。"),
			Features:    []string{"vision", "audio", "tools", "streaming"}, IsPublic: true, SortOrder: 70},
		{Slug: "deepseek-chat", DisplayName: "DeepSeek Chat", Provider: "openai_compatible", Modality: "text",
			ContextLen: intPtr(65536), MaxOutput: intPtr(8192),
			Description: strPtr("DeepSeek 通用对话模型，中英双语与代码表现均衡。"),
			Features:    []string{"tools", "json_mode", "streaming"}, IsPublic: true, SortOrder: 60},
		{Slug: "text-embedding-3-small", DisplayName: "Text Embedding 3 Small", Provider: "openai", Modality: "embedding",
			ContextLen:  intPtr(8191),
			Description: strPtr("OpenAI 轻量向量模型，用于检索、聚类与语义搜索。"),
			Features:    []string{"embedding"}, IsPublic: true, SortOrder: 50},
	}

	// 价格以「微元 / 1K tokens」表示；default 档为基准，其余分组按倍率折算。
	price := map[string][2]int64{
		"gpt-4o-mini":            {1000, 4000},
		"gpt-4o":                 {18000, 72000},
		"claude-3-5-sonnet":      {21000, 105000},
		"gemini-2.0-flash":       {700, 2800},
		"deepseek-chat":          {1400, 5600},
		"text-embedding-3-small": {140, 0},
	}
	groups := builtinGroups()
	effective := time.Now().UTC().Add(-24 * time.Hour)

	pricing := make([]model.ModelPricing, 0, len(models)*len(groups))
	for _, g := range groups {
		for _, m := range models {
			in, out := applyRatio(price[m.Slug][0], g.Ratio), applyRatio(price[m.Slug][1], g.Ratio)
			pricing = append(pricing, model.ModelPricing{
				ModelSlug:       m.Slug,
				Group:           g.Name,
				Mode:            model.PricingModePerToken,
				PriceInput:      in,
				PriceOutput:     out,
				PriceCacheRead:  in / 2, // 缓存读按输入价 50%
				PriceCacheWrite: in,     // 缓存写按输入价
				PriceReasoning:  out,    // 推理 token 按输出价
				EffectiveFrom:   effective,
			})
		}
	}
	return models, pricing
}

// applyRatio 按分组倍率折算价格（向下取整到 1 微元；价格为 0 的项保持 0）。
func applyRatio(price int64, ratio float64) int64 {
	if price <= 0 {
		return 0
	}
	if ratio <= 0 {
		ratio = 1.0
	}
	return int64(float64(price)*ratio + 0.5)
}

// seedCatalog 写入模型目录与定价。
func seedCatalog(ctx context.Context, s *Store) error {
	models, pricing := seedModels()
	for i := range models {
		if err := s.Models().Upsert(ctx, &models[i]); err != nil {
			return fmt.Errorf("store/mem: 写入模型 %s: %w", models[i].Slug, err)
		}
	}
	for i := range pricing {
		if err := s.Pricing().Upsert(ctx, &pricing[i]); err != nil {
			return fmt.Errorf("store/mem: 写入定价 %s/%s: %w", pricing[i].ModelSlug, pricing[i].Group, err)
		}
	}
	return nil
}

// seedRoot 写入 root 管理员（用户名 root / 口令 Admin@12345 / 邮箱 admin@localhost）。
func seedRoot(ctx context.Context, s *Store) error {
	hash, err := rootPasswordHash()
	if err != nil {
		return fmt.Errorf("store/mem: 生成 root 口令哈希: %w", err)
	}
	invite, err := security.InviteCode()
	if err != nil {
		return fmt.Errorf("store/mem: 生成 root 邀请码: %w", err)
	}
	email := rootEmail
	u := &model.User{
		UUID:           uuid.NewString(),
		Username:       rootUsername,
		Email:          &email,
		PasswordHash:   &hash,
		Role:           model.RoleRoot,
		Group:          "default",
		Status:         model.UserStatusActive,
		InviteCode:     invite,
		QuotaAvailable: rootSeedQuotaMicro,
		AffRatioBps:    0,
	}
	if err := s.Users().Create(ctx, u); err != nil {
		// 种子重复（同一次启动不会发生）时保持幂等：已存在则跳过。
		if errors.Is(err, model.ErrDuplicate) {
			return nil
		}
		return fmt.Errorf("store/mem: 写入 root 管理员: %w", err)
	}
	return nil
}

// seedSettings 写入站点级配置默认值（后台 /api/v1/admin/settings 可改）。
// 键名与 cmd/cli、auth、控制面读取的键保持一致（冒号分隔）。
func seedSettings(ctx context.Context, s *Store) error {
	defaults := map[string]string{
		"site:name":                     "GateHub",
		"site:domain":                   "localhost",
		"site:announcement":             "",
		"register:enabled":              "true",
		"register:need_email_verify":    "false",
		"recharge:bonus":                `{"first_charge_bps":1000,"tiers":[{"min_micro":100000000,"bonus_micro":15000000},{"min_micro":500000000,"bonus_micro":100000000}]}`,
		"billing:currency":              "CNY",
		"billing:micro_per_yuan":        "1000000",
		"affiliate:level1_ratio_bps":    "800",
		"affiliate:level2_ratio_bps":    "200",
		"affiliate:settle_cooling_days": "7",
		"affiliate:min_withdraw_micro":  "10000000",
		"ratelimit:default_token_qps":   "20",
		"ratelimit:default_user_qps":    "50",
		"pay:epay_enabled":              "false",
		"usage:retention_days":          "90",
		"audit:retention_days":          "365",
	}
	for k, v := range defaults {
		if err := s.Settings().Set(ctx, k, v); err != nil {
			return fmt.Errorf("store/mem: 写入配置 %s: %w", k, err)
		}
	}
	return nil
}
