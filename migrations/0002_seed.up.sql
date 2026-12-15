-- ===========================================================================
-- GateHub 种子数据（幂等：全部使用 INSERT IGNORE，重复执行不会覆盖管理员改动）
-- 内容：默认分组 4 个、模型目录 6 条、对应分组占位定价、站点配置键若干。
-- 注意：本文件**不**插入管理员账号与口令哈希 —— 管理员一律由 CLI（gatehubctl）
--       创建，避免把口令哈希写进版本库，也保证初始化时口令只打印一次。
-- 计价单位：微元 / 1K token（1 CNY = 1,000,000 微元）。
-- ===========================================================================

SET NAMES utf8mb4;

-- ---------------------------------------------------------------------------
-- 1. 用户分组（四组）：默认 / VIP / SVIP / 企业
--    ratio 为计费倍率；rpm/tpm/concurrency 为 0 表示不限制。
-- ---------------------------------------------------------------------------
INSERT IGNORE INTO user_groups (name, display_name, ratio, rpm_limit, tpm_limit, concurrency, is_default, description) VALUES
  ('default',    '默认分组', 1.0000,  60, 100000, 20, 1, '注册后的默认分组，标准价格与标准限额'),
  ('vip',        'VIP 分组',  0.9000, 120, 300000, 50, 0, '预付费用户，价格 9 折，限额提升'),
  ('svip',       'SVIP 分组', 0.8000, 300, 800000, 120, 0, '高价值用户，价格 8 折，限额大幅提升'),
  ('enterprise', '企业分组',  0.7500, 600, 2000000, 300, 0, '企业客户，价格 7.5 折，专属渠道与限额');

-- ---------------------------------------------------------------------------
-- 2. 模型目录（6 条）：仅当表中不存在同 slug 时才写入
-- ---------------------------------------------------------------------------
INSERT IGNORE INTO models (slug, display_name, provider, modality, context_len, max_output, description, features, is_public, sort_order) VALUES
  ('gpt-4o-mini', 'GPT-4o mini', 'openai', 'multimodal', 128000, 16384,
   'OpenAI 轻量多模态模型，适合高并发对话、分类与抽取任务，性价比高。',
   '["vision","tools","json_mode","streaming"]', 1, 100),
  ('gpt-4o', 'GPT-4o', 'openai', 'multimodal', 128000, 16384,
   'OpenAI 旗舰多模态模型，兼顾推理质量与响应速度，适合复杂对话与工具调用。',
   '["vision","tools","json_mode","streaming"]', 1, 90),
  ('claude-3-5-sonnet', 'Claude 3.5 Sonnet', 'anthropic', 'multimodal', 200000, 8192,
   'Anthropic 主力模型，长上下文与代码能力突出，支持视觉输入与工具调用。',
   '["vision","tools","streaming"]', 1, 80),
  ('gemini-2.0-flash', 'Gemini 2.0 Flash', 'google', 'multimodal', 1048576, 8192,
   'Google 高速多模态模型，百万级上下文，适合大规模文档理解与低延迟场景。',
   '["vision","audio","tools","streaming"]', 1, 70),
  ('deepseek-chat', 'DeepSeek Chat', 'deepseek', 'text', 65536, 8192,
   'DeepSeek 通用对话模型，中英双语与代码表现均衡，价格低廉。',
   '["tools","json_mode","streaming"]', 1, 60),
  ('text-embedding-3-small', 'Text Embedding 3 Small', 'openai', 'embedding', 8191, NULL,
   'OpenAI 轻量向量模型，用于检索、聚类与语义搜索，按输入 token 计费。',
   '["embedding"]', 1, 50);

-- ---------------------------------------------------------------------------
-- 3. 模型定价占位：模型 x 分组 = 24 行
--    价格仅为占位值，运营在后台按实际上游成本调整（改价只追加新 effective_from 行）。
--    price_cache_read ≈ 输入价 50%，price_cache_write ≈ 输入价，price_reasoning ≈ 输出价。
-- ---------------------------------------------------------------------------
INSERT IGNORE INTO model_pricing
  (model_slug, group_name, mode, price_input, price_output, price_cache_read, price_cache_write, price_reasoning, price_per_call, effective_from)
VALUES
  -- gpt-4o-mini
  ('gpt-4o-mini', 'default',    'per_token', 1000,  4000,  500,  1000,  4000,  0, '2026-01-01 00:00:00.000'),
  ('gpt-4o-mini', 'vip',        'per_token', 900,   3600,  450,  900,   3600,  0, '2026-01-01 00:00:00.000'),
  ('gpt-4o-mini', 'svip',       'per_token', 800,   3200,  400,  800,   3200,  0, '2026-01-01 00:00:00.000'),
  ('gpt-4o-mini', 'enterprise', 'per_token', 750,   3000,  375,  750,   3000,  0, '2026-01-01 00:00:00.000'),
  -- gpt-4o
  ('gpt-4o', 'default',    'per_token', 18000, 72000, 9000,  18000, 72000, 0, '2026-01-01 00:00:00.000'),
  ('gpt-4o', 'vip',        'per_token', 16200, 64800, 8100,  16200, 64800, 0, '2026-01-01 00:00:00.000'),
  ('gpt-4o', 'svip',       'per_token', 14400, 57600, 7200,  14400, 57600, 0, '2026-01-01 00:00:00.000'),
  ('gpt-4o', 'enterprise', 'per_token', 13500, 54000, 6750,  13500, 54000, 0, '2026-01-01 00:00:00.000'),
  -- claude-3-5-sonnet
  ('claude-3-5-sonnet', 'default',    'per_token', 21000, 105000, 10500, 21000, 105000, 0, '2026-01-01 00:00:00.000'),
  ('claude-3-5-sonnet', 'vip',        'per_token', 18900, 94500,  9450,  18900, 94500,  0, '2026-01-01 00:00:00.000'),
  ('claude-3-5-sonnet', 'svip',       'per_token', 16800, 84000,  8400,  16800, 84000,  0, '2026-01-01 00:00:00.000'),
  ('claude-3-5-sonnet', 'enterprise', 'per_token', 15750, 78750,  7875,  15750, 78750,  0, '2026-01-01 00:00:00.000'),
  -- gemini-2.0-flash
  ('gemini-2.0-flash', 'default',    'per_token', 700,  2800,  350,  700,  2800,  0, '2026-01-01 00:00:00.000'),
  ('gemini-2.0-flash', 'vip',        'per_token', 630,  2520,  315,  630,  2520,  0, '2026-01-01 00:00:00.000'),
  ('gemini-2.0-flash', 'svip',       'per_token', 560,  2240,  280,  560,  2240,  0, '2026-01-01 00:00:00.000'),
  ('gemini-2.0-flash', 'enterprise', 'per_token', 525,  2100,  263,  525,  2100,  0, '2026-01-01 00:00:00.000'),
  -- deepseek-chat
  ('deepseek-chat', 'default',    'per_token', 1400, 5600, 700,  1400, 5600, 0, '2026-01-01 00:00:00.000'),
  ('deepseek-chat', 'vip',        'per_token', 1260, 5040, 630,  1260, 5040, 0, '2026-01-01 00:00:00.000'),
  ('deepseek-chat', 'svip',       'per_token', 1120, 4480, 560,  1120, 4480, 0, '2026-01-01 00:00:00.000'),
  ('deepseek-chat', 'enterprise', 'per_token', 1050, 4200, 525,  1050, 4200, 0, '2026-01-01 00:00:00.000'),
  -- text-embedding-3-small（纯嵌入，无输出 token / 无缓存写入）
  ('text-embedding-3-small', 'default',    'per_token', 140, 0, 70, 0, 0, 0, '2026-01-01 00:00:00.000'),
  ('text-embedding-3-small', 'vip',        'per_token', 126, 0, 63, 0, 0, 0, '2026-01-01 00:00:00.000'),
  ('text-embedding-3-small', 'svip',       'per_token', 112, 0, 56, 0, 0, 0, '2026-01-01 00:00:00.000'),
  ('text-embedding-3-small', 'enterprise', 'per_token', 105, 0, 53, 0, 0, 0, '2026-01-01 00:00:00.000');

-- ---------------------------------------------------------------------------
-- 4. 站点配置键（值为 JSON；由后台 /api/v1/admin/settings 覆盖）
-- ---------------------------------------------------------------------------
INSERT IGNORE INTO settings (k, v) VALUES
  ('site.name',                    '"GateHub"'),
  ('site.description',             '"统一 AI API 网关：一个 base_url 接入多家模型"'),
  ('site.domain',                  '"localhost"'),
  ('site.icp',                     '""'),
  ('site.support_email',           '"support@localhost"'),
  ('register.enabled',             'true'),
  ('register.email_verify',        'true'),
  ('register.invite_required',     'false'),
  ('billing.currency',             '"CNY"'),
  ('billing.micro_per_yuan',       '1000000'),
  ('billing.first_charge_bonus_bps', '0'),
  ('affiliate.level1_ratio_bps',   '800'),
  ('affiliate.level2_ratio_bps',   '200'),
  ('affiliate.settle_cooling_days', '7'),
  ('affiliate.min_withdraw_micro', '10000000'),
  ('ratelimit.default_token_qps',  '20'),
  ('ratelimit.default_user_qps',   '50'),
  ('pay.epay_enabled',             'false'),
  ('announcement',                 '""'),
  ('seo.default_title',            '"GateHub - 统一 AI API 网关"'),
  ('seo.default_description',      '"OpenAI 兼容入口，聚合 OpenAI / Anthropic / Gemini / DeepSeek 等模型，支持令牌、计费、充值与分销。"'),
  ('usage.retention_days',         '90'),
  ('audit.retention_days',         '365');