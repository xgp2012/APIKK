-- 回滚：删除由 0004 物化出来的分组键（表里的 user_groups 数据保持不动）
DELETE FROM settings WHERE k LIKE 'usergroup:%';
