-- ---------------------------------------------------------------------------
-- 0004_usergroup_settings —— 按 user_groups 表补齐 settings 里的 usergroup:<name> 键
--
-- 背景（真实 MySQL 环境暴露的问题）：
--   * 鉴权与计费（auth.LoadUserGroup）、公开站点信息（GET /api/v1/site）读的都是
--     settings 里的 `usergroup:<name>` 键；
--   * 但 0002_seed 只写了 user_groups 表，没有写这些键；
--   * 结果在 MySQL 部署下：vip/svip/enterprise 的倍率与限速全部退化为内置默认
--     （ratio 1.0、RPM 60），分组折扣静默失效；/api/v1/site 的 groups 也为空。
--
-- 处理：以 user_groups 为唯一事实来源，把每个分组物化成 settings 键。
--   * INSERT IGNORE：已存在的键不覆盖（尊重后台改过的值），可重复执行；
--   * 列名与 model.UserGroup 的 JSON tag 严格一致（name/display_name/ratio/
--     rpm_limit/tpm_limit/concurrency/is_default/description）。
-- ---------------------------------------------------------------------------
INSERT IGNORE INTO settings (k, v)
SELECT CONCAT('usergroup:', g.name),
       JSON_OBJECT(
         'name',         g.name,
         'display_name', g.display_name,
         'ratio',        CAST(g.ratio AS DOUBLE),
         'rpm_limit',    g.rpm_limit,
         'tpm_limit',    g.tpm_limit,
         'concurrency',  g.concurrency,
         -- is_default 必须写成 JSON 布尔：直接给 TINYINT 会变成 1/0，
         -- 而 model.UserGroup.IsDefault 是 bool，反序列化失败会让调用方整行跳过。
         'is_default',   IF(g.is_default, CAST('true' AS JSON), CAST('false' AS JSON)),
         'description',  COALESCE(g.description, '')
       )
FROM user_groups g;
