-- ===========================================================================
-- GateHub 种子数据回滚：仅删除 0002 写入的种子行，不动任何业务数据。
-- 顺序：先删定价（引用模型 slug），再删模型，最后删分组与配置键。
-- ===========================================================================

SET NAMES utf8mb4;

DELETE FROM model_pricing WHERE model_slug IN (
  'gpt-4o-mini', 'gpt-4o', 'claude-3-5-sonnet',
  'gemini-2.0-flash', 'deepseek-chat', 'text-embedding-3-small'
);

DELETE FROM models WHERE slug IN (
  'gpt-4o-mini', 'gpt-4o', 'claude-3-5-sonnet',
  'gemini-2.0-flash', 'deepseek-chat', 'text-embedding-3-small'
);

DELETE FROM user_groups WHERE name IN ('default', 'vip', 'svip', 'enterprise');

DELETE FROM settings WHERE k IN (
  'site.name', 'site.description', 'site.domain', 'site.icp', 'site.support_email',
  'register.enabled', 'register.email_verify', 'register.invite_required',
  'billing.currency', 'billing.micro_per_yuan', 'billing.first_charge_bonus_bps',
  'affiliate.level1_ratio_bps', 'affiliate.level2_ratio_bps',
  'affiliate.settle_cooling_days', 'affiliate.min_withdraw_micro',
  'ratelimit.default_token_qps', 'ratelimit.default_user_qps',
  'pay.epay_enabled', 'announcement',
  'seo.default_title', 'seo.default_description',
  'usage.retention_days', 'audit.retention_days'
);