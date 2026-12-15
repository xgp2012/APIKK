-- ===========================================================================
-- GateHub 初始库结构回滚：按依赖逆序删除全部表。
-- 说明：本项目不使用外键约束，因此 DROP 顺序只需与 up 相反以便阅读与排障。
-- 警告：down 会丢弃全部业务数据（含资金与用量明细），仅用于开发环境回滚。
-- ===========================================================================

SET NAMES utf8mb4;

DROP TABLE IF EXISTS refresh_tokens;
DROP TABLE IF EXISTS quota_changes;
DROP TABLE IF EXISTS idempotency_keys;
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS settings;
DROP TABLE IF EXISTS invoices;
DROP TABLE IF EXISTS withdrawals;
DROP TABLE IF EXISTS commissions;
DROP TABLE IF EXISTS redemptions;
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS quota_holds;
DROP TABLE IF EXISTS usage_hourly;
DROP TABLE IF EXISTS usage_logs;
DROP TABLE IF EXISTS model_pricing;
DROP TABLE IF EXISTS models;
DROP TABLE IF EXISTS channel_abilities;
DROP TABLE IF EXISTS channels;
DROP TABLE IF EXISTS user_groups;
DROP TABLE IF EXISTS tokens;
DROP TABLE IF EXISTS users;