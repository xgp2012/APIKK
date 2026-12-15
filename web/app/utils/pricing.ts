/**
 * 计费展示工具（与后端 7.2 计费算法口径一致）
 *
 * 后端口径：cost = ceil(Σ(price_i * tokens_i) / 1000 + per_call) × group_ratio × model_ratio × time_ratio
 * 前端只负责展示：微元 → 元（保留 4 位小数，向上取整由后端完成）
 */
import { GROUP_RATIOS, type CatalogModel } from './catalog'

/** 计费公式原文（页面直接展示，避免文案与后端漂移） */
export const BILLING_FORMULA = `cost = ceil(
    (prompt_tokens - cache_read) * price_input / 1000
  + cache_read               * price_cache_read / 1000
  + completion_tokens        * price_output / 1000
  + reasoning_tokens         * price_reasoning / 1000
  + per_call
) × group_ratio × model_ratio × time_ratio`

/** 计费规则要点（定价页 / 文档页复用） */
export const BILLING_RULES: { title: string; body: string }[] = [
  {
    title: '单向计费，输入输出分开定价',
    body: '输入按 prompt_tokens、输出按 completion_tokens 分别计价；命中提示缓存的部分按 cache_read 价格计算，通常是输入价的 50%。',
  },
  {
    title: '分组倍率决定最终扣费',
    body: '同一模型不同分组价格不同：default 1.00、vip 0.85、svip 0.75、free 1.00（free 另有 3 rpm 限速与首日 5 元体验额度）。分组由后台人工调整，不自动升降级。',
  },
  {
    title: '预扣 + 结算，差额退还',
    body: '请求进入时按「预估输入 + max_tokens」预扣额度，响应结束后按真实 usage 结算并退还差额；上游 5xx 与客户端 4xx 默认不计费（可配置）。',
  },
  {
    title: '失败与断流的处理',
    body: '可重试错误在未写出任何字节前会切换渠道重试；客户端主动断开按已解析 usage（或估算）结算，不退全款。',
  },
  {
    title: '金额展示规则',
    body: '内部以微元（1 元 = 1,000,000 微元）记账，前端展示统一换算为「元 / 百万 tokens」，金额四舍五入到小数点后 4 位。',
  },
]

/** 取某模型的某分组倍率 */
export function ratioOf(group: string): number {
  return GROUP_RATIOS.find(g => g.name === group)?.ratio ?? 1
}

/** 微元 / 1K → 元 / 1M（展示值） */
export function yuanPerMillion(micro: number): number {
  return (micro * 1000) / 1_000_000
}

/** 按分组倍率折算后的展示价（元 / 1M） */
export function groupedPrice(micro: number, group: string): number {
  return yuanPerMillion(micro) * ratioOf(group)
}

/** 金额格式化：整数不带小数，其余保留 2 位 */
export function formatAmount(value: number): string {
  if (!Number.isFinite(value)) return '—'
  return value % 1 === 0 ? String(value) : value.toFixed(2)
}

/** 价格速览行：默认分组下的三列价 */
export function priceRow(model: CatalogModel, group = 'default') {
  return {
    slug: model.slug,
    name: model.name,
    vendor: model.vendor,
    input: groupedPrice(model.priceInput, group),
    output: groupedPrice(model.priceOutput, group),
    cacheRead: groupedPrice(model.priceCacheRead, group),
    context: model.contextWindow,
  }
}