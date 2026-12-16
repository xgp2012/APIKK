-- ---------------------------------------------------------------------------
-- 0003_channel_prices —— 渠道模型定价（渠道 × 模型 × 分组 单独定价，不乘倍率）
--
-- 语义（本表是「显式价」的唯一来源）：
--   * 一行 = 某渠道把某个模型卖给某个分组的价格；
--   * 命中该行时最终扣费 = 本表单价，**不乘** group_ratio / model_ratio / time_ratio；
--   * 未命中时回落到 model_pricing（全局价）× 倍率，行为不变；
--   * 同一 (channel_id, model_slug, group_name, effective_from) 唯一，改价只追加新时间点，
--     历史价位保留，便于对账。
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS channel_prices (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  channel_id        BIGINT UNSIGNED NOT NULL COMMENT '渠道 ID',
  model_slug        VARCHAR(128) NOT NULL COMMENT '模型 slug',
  group_name        VARCHAR(32) NOT NULL COMMENT '只对这一个分组生效',
  mode              ENUM('per_token','per_call','per_second','tiered') NOT NULL DEFAULT 'per_token' COMMENT '计价模式',
  price_input       BIGINT NOT NULL DEFAULT 0 COMMENT '输入价（微元 / 1K token）',
  price_output      BIGINT NOT NULL DEFAULT 0 COMMENT '输出价（微元 / 1K token）',
  price_cache_read  BIGINT NOT NULL DEFAULT 0 COMMENT '缓存命中输入价（微元 / 1K token）',
  price_cache_write BIGINT NOT NULL DEFAULT 0 COMMENT '缓存写入价（微元 / 1K token）',
  price_reasoning   BIGINT NOT NULL DEFAULT 0 COMMENT '推理 token 价（微元 / 1K token）',
  price_per_call    BIGINT NOT NULL DEFAULT 0 COMMENT '按次计价单价（微元 / 次）',
  tier_json         JSON NULL COMMENT '阶梯档位 JSON：[{from_tokens,price_input,price_output}]',
  effective_from    DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '生效时间（UTC）',
  created_at        DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_channel_price (channel_id, model_slug, group_name, effective_from),
  KEY idx_channel_price_lookup (model_slug, group_name, effective_from, channel_id),
  KEY idx_channel_price_channel (channel_id, model_slug)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='渠道模型定价（显式价，不乘倍率）';