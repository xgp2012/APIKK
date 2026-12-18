-- ---------------------------------------------------------------------------
-- 0005_site_assets —— 站点自定义素材（Logo / Favicon / 社交分享图）
--
-- 背景：站点名、标题模板、页脚之类用 settings 的 JSON 键就够了，但图片不行：
--   * 单二进制发布形态下，运行时不该再往磁盘写需要单独备份的文件；
--   * 把图片 base64 塞进 settings 会让 /admin/settings 的响应变成几百 KB，
--     还会被通用设置编辑器误编辑。
-- 因此单独一张小表：每个槽位（kind）只允许一张，主键即槽位。
--
-- 约束：字节由应用侧按魔数校验后写入（只允许 PNG/JPEG/WebP，favicon 额外允许 ICO），
-- 单文件上限 512KB；这里用 MEDIUMBLOB 留足余量但由应用层卡死上限。
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS site_assets (
  kind         VARCHAR(16)  NOT NULL COMMENT '槽位：logo|favicon|og',
  content_type VARCHAR(64)  NOT NULL COMMENT '真实类型（按魔数判定）',
  bytes        MEDIUMBLOB   NOT NULL COMMENT '文件字节',
  sha256       CHAR(64)     NOT NULL COMMENT '内容哈希（ETag / URL 版本化）',
  size_bytes   INT          NOT NULL COMMENT '字节数',
  updated_at   DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (kind)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='站点自定义素材';