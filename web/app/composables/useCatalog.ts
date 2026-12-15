/**
 * 模型目录数据源（SEO 页面专用：静态快照）
 *
 * 关键约束（plan 13.1）：
 * - `/`、`/pricing`、`/models/**` 是**构建期预渲染**的 SEO 页面，
 *   它们不得依赖后端接口，否则 `pnpm build` 会因网关未启动而波动 / 变慢；
 * - 因此这里直接返回 `app/utils/catalog.ts` 的静态快照，**不发任何 HTTP 请求**；
 * - 控制台 / 管理后台需要实时价格时走各自页面里的 `/pricing`、`/admin/pricing` 接口。
 */
import { CATALOG, type CatalogModel } from '~/utils/catalog'

/** 读取目录（静态快照，构建期与运行时一致） */
export function useCatalog() {
  const models = computed<CatalogModel[]>(() => CATALOG)
  return { models }
}