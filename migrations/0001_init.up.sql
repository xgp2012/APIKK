-- ===========================================================================
-- GateHub 初始库结构（生产 MySQL 8.0，兼容 MariaDB 10.11）
-- 约定：
--   * 金额一律为「微元」BIGINT（1 CNY = 1,000,000 微元），禁止浮点。
--   * 时间一律 DATETIME(3) 且以 UTC 存储，展示层做时区转换。
--   * 主键统一 BIGINT UNSIGNED AUTO_INCREMENT；对外标识用 uuid / order_no / hold_id。
--   * 软删除统一 deleted_at DATETIME(3) NULL。
--   * 不使用外键约束（高并发写入与分区表都不适合 FK），引用完整性由应用层保证。
--   * 只使用 MySQL 8.0 与 MariaDB 10.11 的交集特性：不使用 generated column、
--     不使用函数索引、不依赖 JSON 专有函数（JSON 只作存储类型）。
--   * 字符集：utf8mb4 / utf8mb4_0900_ai_ci。MariaDB 10.11 无 0900 排序规则，
--     在其上部署时需将 COLLATE 替换为 utf8mb4_unicode_ci（语义等价、索引行为一致）。
-- ===========================================================================

SET NAMES utf8mb4;

-- ---------------------------------------------------------------------------
-- 1. users —— 用户
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS users (
  id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键，仅内部使用',
  tenant_id       VARCHAR(32) NOT NULL DEFAULT 'default' COMMENT '租户标识，v1 单库逻辑隔离预留',
  uuid            CHAR(36) NOT NULL COMMENT '对外暴露的用户标识（UUID）',
  username        VARCHAR(64) NOT NULL COMMENT '登录名',
  email           VARCHAR(191) NULL COMMENT '邮箱，可空（三方登录用户无邮箱）',
  password_hash   VARCHAR(255) NULL COMMENT 'Argon2id 口令哈希，三方登录可为空',
  role            ENUM('user','admin','root') NOT NULL DEFAULT 'user' COMMENT '角色：user < admin < root',
  user_group      VARCHAR(32) NOT NULL DEFAULT 'default' COMMENT '所属分组，决定计费倍率与限额',
  status          TINYINT NOT NULL DEFAULT 1 COMMENT '1 正常 2 封禁 3 欠费停用 9 已注销',
  quota_available BIGINT NOT NULL DEFAULT 0 COMMENT '可用额度（微元）：只能由 AddQuota 原子修改',
  quota_consumed  BIGINT NOT NULL DEFAULT 0 COMMENT '累计已消费额度（微元）',
  invite_code     CHAR(8) NOT NULL COMMENT '本人邀请码（唯一，8 位）',
  inviter_id      BIGINT UNSIGNED NULL COMMENT '上级用户 ID，自引用（两级分销）',
  aff_ratio       DECIMAL(5,4) NOT NULL DEFAULT 0.0000 COMMENT '自购返佣比例（0.0800 = 8%）',
  aff_code_used   TINYINT NOT NULL DEFAULT 0 COMMENT '注册时是否使用了邀请码',
  last_login_at   DATETIME(3) NULL COMMENT '最近登录时间（UTC）',
  last_login_ip   VARCHAR(45) NULL COMMENT '最近登录 IP（IPv4/IPv6 文本）',
  deleted_at      DATETIME(3) NULL COMMENT '软删时间，NULL 表示未删除',
  created_at      DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  updated_at      DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3) COMMENT '更新时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_users_username (username),
  UNIQUE KEY uk_users_email (email),
  UNIQUE KEY uk_users_invite (invite_code),
  UNIQUE KEY uk_users_uuid (uuid),
  KEY idx_users_inviter (inviter_id),
  KEY idx_users_group_status (user_group, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='用户';

-- ---------------------------------------------------------------------------
-- 2. tokens —— API 令牌（仅存哈希）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS tokens (
  id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  uuid           CHAR(36) NOT NULL COMMENT '对外暴露的令牌标识',
  user_id        BIGINT UNSIGNED NOT NULL COMMENT '归属用户',
  name           VARCHAR(64) NOT NULL COMMENT '令牌名称（用户自定义）',
  key_prefix     VARCHAR(12) NOT NULL COMMENT '明文前缀，如 sk-abc12345，用于识别',
  key_hash       CHAR(64) NOT NULL COMMENT 'sha256(pepper||key) 十六进制，明文不落库',
  group_name     VARCHAR(32) NULL COMMENT '覆盖用户分组，NULL 表示跟随用户',
  status         TINYINT NOT NULL DEFAULT 1 COMMENT '1 启用 2 禁用 3 过期 4 额度耗尽',
  quota_limit    BIGINT NOT NULL DEFAULT -1 COMMENT '令牌额度上限（微元），-1 表示无限',
  quota_used     BIGINT NOT NULL DEFAULT 0 COMMENT '令牌已用额度（微元）',
  rate_limit_qps INT NOT NULL DEFAULT 0 COMMENT '令牌级 QPS 上限，0 表示跟随默认',
  expires_at     DATETIME(3) NULL COMMENT '过期时间，NULL 表示永不过期',
  allowed_models TEXT NULL COMMENT '模型白名单 JSON 数组，NULL 表示全部允许',
  allowed_ips    TEXT NULL COMMENT 'IP 白名单 JSON CIDR 数组，NULL 表示不限制',
  created_at     DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  accessed_at    DATETIME(3) NULL COMMENT '最近使用时间（异步更新）',
  deleted_at     DATETIME(3) NULL COMMENT '软删时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_tokens_hash (key_hash),
  UNIQUE KEY uk_tokens_uuid (uuid),
  KEY idx_tokens_user (user_id, deleted_at),
  KEY idx_tokens_prefix (key_prefix)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='API 令牌';

-- ---------------------------------------------------------------------------
-- 3. user_groups —— 分组倍率与限额
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS user_groups (
  name         VARCHAR(32) NOT NULL COMMENT '分组标识（主键）',
  display_name VARCHAR(64) NOT NULL COMMENT '展示名称',
  ratio        DECIMAL(8,4) NOT NULL DEFAULT 1.0000 COMMENT '计费倍率',
  rpm_limit    INT NOT NULL DEFAULT 0 COMMENT '每分钟请求上限，0 表示不限',
  tpm_limit    INT NOT NULL DEFAULT 0 COMMENT '每分钟 token 上限，0 表示不限',
  concurrency  INT NOT NULL DEFAULT 0 COMMENT '并发上限，0 表示不限',
  is_default   TINYINT NOT NULL DEFAULT 0 COMMENT '是否默认注册分组',
  description  VARCHAR(255) NULL COMMENT '分组说明',
  PRIMARY KEY (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='用户分组';

-- ---------------------------------------------------------------------------
-- 4. channels —— 上游渠道
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS channels (
  id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键，同时用作 X-GateHub-Channel',
  name           VARCHAR(64) NOT NULL COMMENT '渠道名称',
  type           ENUM('openai','anthropic','gemini','azure','custom','openai_compatible') NOT NULL COMMENT '上游协议类型',
  base_url       VARCHAR(255) NOT NULL COMMENT '上游基址（https）',
  api_key_enc    VARBINARY(1024) NOT NULL COMMENT 'AES-256-GCM 密文（含 nonce）',
  key_version    SMALLINT NOT NULL DEFAULT 1 COMMENT '主密钥版本，支持轮换双版本可读',
  models_raw     TEXT NULL COMMENT '上游 /models 原始返回缓存',
  group_names    VARCHAR(255) NOT NULL DEFAULT 'default' COMMENT '可用分组，逗号分隔',
  priority       INT NOT NULL DEFAULT 0 COMMENT '优先级，越大越优先',
  weight         INT NOT NULL DEFAULT 100 COMMENT '同级加权随机权重',
  status         TINYINT NOT NULL DEFAULT 1 COMMENT '1 启用 2 手动禁用 3 自动熔断',
  max_conns      INT NOT NULL DEFAULT 0 COMMENT '渠道并发上限，0 表示不限',
  timeout_ms     INT NOT NULL DEFAULT 60000 COMMENT '上游超时（毫秒）',
  proxy_url      VARCHAR(255) NULL COMMENT '出网代理地址',
  balance_cents  BIGINT NULL COMMENT '上游余额缓存（分）',
  last_tested_at DATETIME(3) NULL COMMENT '最近连通性测试时间',
  last_error     VARCHAR(255) NULL COMMENT '最近一次错误摘要',
  created_at     DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  deleted_at     DATETIME(3) NULL COMMENT '软删时间',
  PRIMARY KEY (id),
  KEY idx_channels_status (status, priority)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='上游渠道';

-- ---------------------------------------------------------------------------
-- 5. channel_abilities —— 渠道 x 模型能力（路由索引核心）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS channel_abilities (
  id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  channel_id BIGINT UNSIGNED NOT NULL COMMENT '渠道 ID',
  model_name VARCHAR(128) NOT NULL COMMENT '模型 slug（含别名）',
  enabled    TINYINT NOT NULL DEFAULT 1 COMMENT '是否启用该能力',
  PRIMARY KEY (id),
  UNIQUE KEY uk_ability (channel_id, model_name),
  KEY idx_ability_lookup (model_name, enabled, channel_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='渠道模型能力绑定';

-- ---------------------------------------------------------------------------
-- 6. models —— 模型目录（SEO 定价页数据源）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS models (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  slug         VARCHAR(128) NOT NULL COMMENT '模型标识，如 gpt-4o-mini',
  display_name VARCHAR(128) NOT NULL COMMENT '展示名称',
  provider     VARCHAR(32) NOT NULL COMMENT '厂商标识',
  modality     ENUM('text','image','audio','embedding','video','multimodal') NOT NULL COMMENT '模态',
  context_len  INT NULL COMMENT '上下文长度（token）',
  max_output   INT NULL COMMENT '最大输出 token',
  description  TEXT NULL COMMENT '模型描述',
  features     JSON NULL COMMENT '能力标签 JSON 数组，如 ["vision","tools"]',
  is_public    TINYINT NOT NULL DEFAULT 1 COMMENT '是否进入公开 SEO 目录',
  seo_title    VARCHAR(160) NULL COMMENT 'SEO 标题覆盖',
  seo_desc     VARCHAR(320) NULL COMMENT 'SEO 描述覆盖',
  sort_order   INT NOT NULL DEFAULT 0 COMMENT '排序权重，越大越靠前',
  created_at   DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_models_slug (slug),
  KEY idx_models_public_order (is_public, sort_order)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='模型目录';

-- ---------------------------------------------------------------------------
-- 7. model_pricing —— 模型定价（分组 x 模型 x 生效时间）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS model_pricing (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  model_slug        VARCHAR(128) NOT NULL COMMENT '模型 slug',
  group_name        VARCHAR(32) NOT NULL COMMENT '分组标识',
  mode              ENUM('per_token','per_call','per_second','tiered') NOT NULL DEFAULT 'per_token' COMMENT '计价模式',
  price_input       BIGINT NOT NULL DEFAULT 0 COMMENT '输入价（微元 / 1K token）',
  price_output      BIGINT NOT NULL DEFAULT 0 COMMENT '输出价（微元 / 1K token）',
  price_cache_read  BIGINT NOT NULL DEFAULT 0 COMMENT '缓存命中输入价（微元 / 1K token）',
  price_cache_write BIGINT NOT NULL DEFAULT 0 COMMENT '缓存写入价（微元 / 1K token）',
  price_reasoning   BIGINT NOT NULL DEFAULT 0 COMMENT '推理 token 价（微元 / 1K token）',
  price_per_call    BIGINT NOT NULL DEFAULT 0 COMMENT '按次计价单价（微元 / 次）',
  tier_json         JSON NULL COMMENT '阶梯档位 JSON：[{from_tokens,price_input,price_output}]',
  effective_from    DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '生效时间（UTC），保留历史价位',
  PRIMARY KEY (id),
  UNIQUE KEY uk_pricing (model_slug, group_name, effective_from),
  KEY idx_pricing_group (group_name, model_slug)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='模型定价';

-- ---------------------------------------------------------------------------
-- 8. usage_logs —— 用量明细（按月 RANGE 分区，仅由 worker 批量写入）
--    分区列 created_at 必须包含在主键内；每增一个二级索引都会放大写入，
--    因此只保留 4 个必要索引（user/time、token/time、model/time、request_id）。
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS usage_logs (
  id                  BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键（分区内自增）',
  request_id          CHAR(26) NOT NULL COMMENT '请求级 ULID，用于全链路检索',
  user_id             BIGINT UNSIGNED NOT NULL COMMENT '用户 ID',
  token_id            BIGINT UNSIGNED NOT NULL COMMENT '令牌 ID',
  channel_id          BIGINT UNSIGNED NULL COMMENT '命中渠道 ID',
  model_slug          VARCHAR(128) NOT NULL COMMENT '模型 slug',
  group_name          VARCHAR(32) NOT NULL COMMENT '计费分组',
  is_stream           TINYINT NOT NULL DEFAULT 0 COMMENT '是否流式请求',
  prompt_tokens       INT NOT NULL DEFAULT 0 COMMENT '输入 token（含缓存命中）',
  completion_tokens   INT NOT NULL DEFAULT 0 COMMENT '输出 token',
  cache_read_tokens   INT NOT NULL DEFAULT 0 COMMENT '缓存命中 token',
  total_tokens        INT NOT NULL DEFAULT 0 COMMENT '总 token',
  cost_micro          BIGINT NOT NULL DEFAULT 0 COMMENT '对外计费（微元）',
  upstream_cost_micro BIGINT NOT NULL DEFAULT 0 COMMENT '上游成本（微元）',
  ratio_applied       DECIMAL(8,4) NOT NULL DEFAULT 1.0000 COMMENT '本次生效倍率',
  usage_estimated     TINYINT NOT NULL DEFAULT 0 COMMENT 'usage 是否由本地估算',
  status_code         SMALLINT NOT NULL DEFAULT 200 COMMENT '对外状态码',
  error_code          VARCHAR(64) NULL COMMENT '错误码（成功为 NULL）',
  latency_ms          INT NOT NULL DEFAULT 0 COMMENT '端到端延迟（毫秒）',
  ttft_ms             INT NOT NULL DEFAULT 0 COMMENT '首字节延迟（毫秒）',
  upstream_ms         INT NOT NULL DEFAULT 0 COMMENT '上游耗时（毫秒）',
  client_ip           VARBINARY(16) NULL COMMENT '客户端 IP（二进制，便于 90 天后置空）',
  created_at          DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间（分区键）',
  PRIMARY KEY (id, created_at),
  KEY idx_usage_user_time (user_id, created_at),
  KEY idx_usage_token_time (token_id, created_at),
  KEY idx_usage_model_time (model_slug, created_at),
  KEY idx_usage_request (request_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='用量明细（按创建时间月份分区）'
PARTITION BY RANGE COLUMNS(created_at) (
  PARTITION p202601 VALUES LESS THAN ('2026-02-01'),
  PARTITION p202602 VALUES LESS THAN ('2026-03-01'),
  PARTITION p202603 VALUES LESS THAN ('2026-04-01'),
  PARTITION p202604 VALUES LESS THAN ('2026-05-01'),
  PARTITION p202605 VALUES LESS THAN ('2026-06-01'),
  PARTITION p202606 VALUES LESS THAN ('2026-07-01'),
  PARTITION p202607 VALUES LESS THAN ('2026-08-01'),
  PARTITION p202608 VALUES LESS THAN ('2026-09-01'),
  PARTITION p202609 VALUES LESS THAN ('2026-10-01'),
  PARTITION p202610 VALUES LESS THAN ('2026-11-01'),
  PARTITION p202611 VALUES LESS THAN ('2026-12-01'),
  PARTITION p202612 VALUES LESS THAN ('2027-01-01'),
  PARTITION pmax    VALUES LESS THAN (MAXVALUE)
);

-- ---------------------------------------------------------------------------
-- 9. usage_hourly —— 小时聚合（看板用，worker 增量 upsert）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS usage_hourly (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  bucket_hour       DATETIME NOT NULL COMMENT '小时桶起点（UTC）',
  user_id           BIGINT UNSIGNED NOT NULL COMMENT '用户 ID',
  model_slug        VARCHAR(128) NOT NULL COMMENT '模型 slug',
  requests          BIGINT NOT NULL DEFAULT 0 COMMENT '请求数',
  prompt_tokens     BIGINT NOT NULL DEFAULT 0 COMMENT '输入 token 累计',
  completion_tokens BIGINT NOT NULL DEFAULT 0 COMMENT '输出 token 累计',
  cost_micro        BIGINT NOT NULL DEFAULT 0 COMMENT '金额累计（微元）',
  errors            BIGINT NOT NULL DEFAULT 0 COMMENT '错误请求数',
  PRIMARY KEY (id),
  UNIQUE KEY uk_hourly (bucket_hour, user_id, model_slug),
  KEY idx_hourly_user (user_id, bucket_hour)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='用量小时聚合';

-- ---------------------------------------------------------------------------
-- 10. quota_holds —— 额度预扣（幂等 + TTL 兜底）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS quota_holds (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  hold_id      CHAR(26) NOT NULL COMMENT '预扣标识（ULID），幂等键',
  user_id      BIGINT UNSIGNED NOT NULL COMMENT '用户 ID',
  token_id     BIGINT UNSIGNED NOT NULL COMMENT '令牌 ID',
  amount_micro BIGINT NOT NULL COMMENT '预扣金额（微元）',
  state        ENUM('held','settled','released') NOT NULL DEFAULT 'held' COMMENT '预扣状态机',
  expires_at   DATETIME(3) NOT NULL COMMENT '失效时间，超时由 worker 扫描释放',
  created_at   DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_holds (hold_id),
  KEY idx_holds_expire (state, expires_at),
  KEY idx_holds_user (user_id, state, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='额度预扣';

-- ---------------------------------------------------------------------------
-- 11. orders —— 充值订单
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS orders (
  id                BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  order_no          VARCHAR(32) NOT NULL COMMENT '订单号：GH + yyyymmdd + 12 位随机',
  user_id           BIGINT UNSIGNED NOT NULL COMMENT '用户 ID',
  kind              ENUM('recharge','subscription','invoice_fee') NOT NULL DEFAULT 'recharge' COMMENT '订单类型',
  amount_micro      BIGINT NOT NULL COMMENT '用户实付金额（微元，含优惠后）',
  credit_micro      BIGINT NOT NULL COMMENT '到账额度（微元，可含赠送）',
  pay_method        VARCHAR(32) NOT NULL COMMENT '支付方式：alipay/wxpay/qqpay/usdt/manual/bank',
  provider          ENUM('epay','redemption','manual','bank') NOT NULL COMMENT '支付渠道来源',
  provider_trade_no VARCHAR(64) NULL COMMENT '上游交易号，回调幂等键',
  status            ENUM('created','pending','paid','closed','refunded','failed') NOT NULL DEFAULT 'created' COMMENT '订单状态机',
  client_ip         VARCHAR(45) NULL COMMENT '下单 IP',
  paid_at           DATETIME(3) NULL COMMENT '支付成功时间',
  closed_at         DATETIME(3) NULL COMMENT '关闭时间',
  remark            VARCHAR(255) NULL COMMENT '备注',
  raw_notify        JSON NULL COMMENT '回调原始报文（对账留档）',
  created_at        DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  updated_at        DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3) COMMENT '更新时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_orders_no (order_no),
  UNIQUE KEY uk_orders_provider_trade (provider, provider_trade_no),
  KEY idx_orders_user (user_id, created_at),
  KEY idx_orders_status (status, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='充值订单';

-- ---------------------------------------------------------------------------
-- 12. redemptions —— 充值卡密（仅存哈希）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS redemptions (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  code_hash    CHAR(64) NOT NULL COMMENT 'sha256(pepper||code) 十六进制',
  code_prefix  VARCHAR(12) NOT NULL COMMENT '卡密前缀，便于人工识别',
  batch_no     VARCHAR(32) NOT NULL COMMENT '批次号',
  credit_micro BIGINT NOT NULL COMMENT '面额（微元）',
  status       ENUM('unused','used','disabled','expired') NOT NULL DEFAULT 'unused' COMMENT '卡密状态',
  used_by      BIGINT UNSIGNED NULL COMMENT '使用人用户 ID',
  used_at      DATETIME(3) NULL COMMENT '使用时间',
  expires_at   DATETIME(3) NULL COMMENT '过期时间，NULL 表示长期有效',
  created_by   BIGINT UNSIGNED NULL COMMENT '生成人用户 ID',
  created_at   DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_redeem_hash (code_hash),
  KEY idx_redeem_batch (batch_no, status),
  KEY idx_redeem_expire (status, expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='充值卡密';

-- ---------------------------------------------------------------------------
-- 13. commissions —— 分销佣金（两级）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS commissions (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  user_id      BIGINT UNSIGNED NOT NULL COMMENT '受益人（上级）',
  from_user_id BIGINT UNSIGNED NOT NULL COMMENT '被推荐人（下单人）',
  order_id     BIGINT UNSIGNED NOT NULL COMMENT '来源订单 ID',
  level        TINYINT NOT NULL COMMENT '层级：1 直接上级 2 间接上级',
  amount_micro BIGINT NOT NULL COMMENT '佣金金额（微元）',
  state        ENUM('pending','settled','reversed') NOT NULL DEFAULT 'pending' COMMENT '佣金状态',
  settled_at   DATETIME(3) NULL COMMENT '结算时间',
  created_at   DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_comm (order_id, user_id, level),
  KEY idx_comm_user (user_id, created_at),
  KEY idx_comm_state (state, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='分销佣金';

-- ---------------------------------------------------------------------------
-- 14. withdrawals —— 提现申请
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS withdrawals (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  user_id      BIGINT UNSIGNED NOT NULL COMMENT '申请人',
  amount_micro BIGINT NOT NULL COMMENT '提现金额（微元）',
  method       VARCHAR(32) NOT NULL COMMENT '收款方式',
  account_info JSON NOT NULL COMMENT '收款账户信息',
  status       ENUM('applied','approved','rejected','paid') NOT NULL DEFAULT 'applied' COMMENT '审批状态',
  reviewer_id  BIGINT UNSIGNED NULL COMMENT '审批人',
  reviewed_at  DATETIME(3) NULL COMMENT '审批时间',
  created_at   DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  KEY idx_withdrawals_user (user_id, created_at),
  KEY idx_withdrawals_status (status, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='提现申请';

-- ---------------------------------------------------------------------------
-- 15. invoices —— 发票申请
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS invoices (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  user_id      BIGINT UNSIGNED NOT NULL COMMENT '申请人',
  order_ids    JSON NOT NULL COMMENT '关联订单号数组',
  title_type   ENUM('personal','company') NOT NULL COMMENT '抬头类型',
  title        VARCHAR(191) NOT NULL COMMENT '发票抬头',
  tax_no       VARCHAR(64) NULL COMMENT '税号（企业抬头必填）',
  amount_micro BIGINT NOT NULL COMMENT '开票金额（微元）',
  email        VARCHAR(191) NOT NULL COMMENT '接收邮箱',
  status       ENUM('applied','issuing','issued','rejected') NOT NULL DEFAULT 'applied' COMMENT '开票状态',
  file_url     VARCHAR(255) NULL COMMENT '发票文件地址',
  created_at   DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  KEY idx_invoices_user (user_id, created_at),
  KEY idx_invoices_status (status, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='发票申请';

-- ---------------------------------------------------------------------------
-- 16. settings —— 站点配置（JSON 值）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS settings (
  k          VARCHAR(191) NOT NULL COMMENT '配置键',
  v          JSON NOT NULL COMMENT '配置值（JSON）',
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3) COMMENT '更新时间',
  PRIMARY KEY (k)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='站点配置';

-- ---------------------------------------------------------------------------
-- 17. audit_logs —— 审计日志（只追加，DB 侧不授予 UPDATE/DELETE）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS audit_logs (
  id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  actor_id   BIGINT UNSIGNED NULL COMMENT '操作人，系统任务为 NULL',
  action     VARCHAR(64) NOT NULL COMMENT '动作标识，如 user.ban / pricing.update',
  target     VARCHAR(191) NULL COMMENT '操作对象标识',
  ip         VARCHAR(45) NULL COMMENT '操作来源 IP',
  detail     JSON NULL COMMENT '操作明细（脱敏后）',
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  KEY idx_audit_time (created_at),
  KEY idx_audit_action (action, created_at),
  KEY idx_audit_actor (actor_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='审计日志';

-- ---------------------------------------------------------------------------
-- 18. notifications —— 站内信 / 邮件 / Webhook 通知
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS notifications (
  id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  user_id    BIGINT UNSIGNED NULL COMMENT '接收用户，NULL 表示全员公告',
  channel    ENUM('inbox','email','webhook') NOT NULL COMMENT '投递通道',
  title      VARCHAR(191) NULL COMMENT '标题',
  body       TEXT NULL COMMENT '正文',
  read_at    DATETIME(3) NULL COMMENT '已读时间',
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  KEY idx_notify_user (user_id, read_at, created_at),
  KEY idx_notify_time (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='通知';

-- ---------------------------------------------------------------------------
-- 19. idempotency_keys —— 幂等键（回调、敏感写操作）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS idempotency_keys (
  k          VARCHAR(191) NOT NULL COMMENT '幂等键（业务前缀 + 唯一标识）',
  scope      VARCHAR(32) NOT NULL COMMENT '作用域，如 pay.notify / admin.write',
  result     JSON NULL COMMENT '首次执行结果（供重放返回）',
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (k),
  KEY idx_idem_time (created_at),
  KEY idx_idem_scope (scope, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='幂等键';

-- ---------------------------------------------------------------------------
-- 20. quota_changes —— 额度变动流水（对账三方校验：Redis 预扣 / quota_holds / 本表）
--     所有额度写入路径都必须落一条流水，供每日对账与客诉追溯。
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS quota_changes (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  user_id       BIGINT UNSIGNED NOT NULL COMMENT '用户 ID',
  kind          VARCHAR(16) NOT NULL COMMENT '类型：recharge/consume/refund/grant/redeem/adjust',
  amount_micro  BIGINT NOT NULL COMMENT '变动金额（微元），正增负减',
  balance_after BIGINT NOT NULL COMMENT '变动后可用额度（微元）',
  ref_type      VARCHAR(32) NOT NULL DEFAULT '' COMMENT '关联业务类型：order/redemption/usage/hold/manual',
  ref_id        VARCHAR(64) NOT NULL DEFAULT '' COMMENT '关联业务标识：订单号/卡密批次/request_id',
  remark        VARCHAR(255) NOT NULL DEFAULT '' COMMENT '备注',
  created_at    DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  KEY idx_qc_user_time (user_id, created_at),
  KEY idx_qc_ref (ref_type, ref_id),
  KEY idx_qc_time (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='额度变动流水';

-- ---------------------------------------------------------------------------
-- 21. refresh_tokens —— 会话刷新令牌（轮换 + 重放检测）
--     只存哈希；使用即轮换，旧串被再次使用时触发全端下线。
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS refresh_tokens (
  id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '自增主键',
  user_id    BIGINT UNSIGNED NOT NULL COMMENT '归属用户',
  token_hash CHAR(64) NOT NULL COMMENT 'sha256(pepper||token) 十六进制',
  user_agent VARCHAR(255) NOT NULL DEFAULT '' COMMENT '签发时 UA，用于设备识别',
  ip         VARCHAR(45) NOT NULL DEFAULT '' COMMENT '签发时 IP',
  expires_at DATETIME(3) NOT NULL COMMENT '过期时间',
  revoked_at DATETIME(3) NULL COMMENT '吊销时间，NULL 表示仍有效',
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '创建时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_refresh_hash (token_hash),
  KEY idx_refresh_user (user_id, created_at),
  KEY idx_refresh_cleanup (expires_at, revoked_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='会话刷新令牌';