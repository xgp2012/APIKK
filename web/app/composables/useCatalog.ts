/**
 * 模型目录数据源（预渲染页面专用：与网关对齐的静态快照）
 *
 * 关键约束（plan 13.1）：
 * - `/models` 与 `/models/[slug]` 是**构建期预渲染**的 SEO 页面，
 *   不得依赖后端接口，否则 `pnpm build` 会因网关未启动而波动 / 变慢；
 * - 因此这里直接返回 `app/utils/catalog.ts` 的静态快照，**不发任何 HTTP 请求**；
 * - 快照必须与网关注册的模型一致（改价 / 增删模型请同时更新两边）；
 * - **需要实时数字的地方（首页 / 价格页）一律走 `useSiteFacts()`**（`GET /api/v1/site`），
 *   不读本快照，也不保留任何前端兜底价格。
 */
import { CATALOG, type CatalogModel } from '~/utils/catalog'

/** 读取目录（预渲染快照，构建期与运行时一致） */
export function useCatalog() {
  const models = computed<CatalogModel[]>(() => CATALOG)
  return { models }
}