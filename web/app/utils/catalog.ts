/**
 * 模型目录快照（与网关 `GET /api/v1/site` 对齐的 6 个公开模型）
 *
 * 用途与边界：
 * - 供**预渲染**页面（`/models`、`/models/[slug]`）在构建期生成路由与静态内容，
 *   保证 `pnpm build` 不依赖后端在线；
 * - 首页与价格页的**数字**必须走运行时的 `GET /api/v1/site`（useSiteFacts），不读本文件；
 * - 本文件的每条数据都必须能在网关上查到（slug / 价格 / 上下文 / 最大输出）。
 *   改价或增删模型时：先改网关定价表，再同步这里，并跑 `tests/smoke.ps1` 的站点断言。
 *
 * 价格单位：微元 / 1K tokens（与 `model_pricing.price_input` 字段口径一致）。
 * 1 元 = 1,000,000 微元；前端展示统一按「元 / 1M tokens」换算。
 */

export type ModelTone = 'cyan' | 'violet' | 'amber' | 'emerald' | 'rose'

/** 单个模型的目录项 */
export interface CatalogModel {
  /** 对外模型标识，同时作为 `/models/[slug]` 路由参数 */
  slug: string
  /** 展示名 */
  name: string
  /** 上游厂商展示名（与 /api/v1/site 的 vendor 一致） */
  vendor: string
  /** 厂商色彩语言（对应 --tone-* 变量；当前视觉为黑白，仅保留结构字段） */
  tone: ModelTone
  /** 上下文窗口（tokens） */
  contextWindow: number
  /** 单次最大输出（tokens）；向量模型为 0 */
  maxOutput: number
  /** 输入价格：微元 / 1K tokens */
  priceInput: number
  /** 输出价格：微元 / 1K tokens */
  priceOutput: number
  /** 缓存命中读价格：微元 / 1K tokens */
  priceCacheRead: number
  /** 是否支持流式（SSE） */
  streaming: boolean
  /** 能力标签 */
  capabilities: string[]
  /** 一句话定位（用于卡片与筛选） */
  tagline: string
  /** SEO 描述 60–120 字，含真实价格与上下文长度 */
  seoDesc: string
  /** 常见使用场景 */
  useCases: string[]
}

/** 目录快照：与网关 pricing 表 default 分组逐条对齐 */
export const CATALOG: CatalogModel[] = [
  {
    slug: 'gpt-4o-mini',
    name: 'GPT-4o mini',
    vendor: 'OpenAI',
    tone: 'emerald',
    contextWindow: 128000,
    maxOutput: 16384,
    priceInput: 1000,
    priceOutput: 4000,
    priceCacheRead: 500,
    streaming: true,
    capabilities: ['流式', '视觉', '函数调用', 'JSON 模式'],
    tagline: 'OpenAI 轻量多模态模型，适合高并发对话、分类与抽取任务。',
    seoDesc:
      'GPT-4o mini 通过 GateHub 提供，上下文 128K、单次最多输出 16K tokens，输入 1 元/百万 tokens、输出 4 元/百万 tokens，适合分类、抽取、客服问答等高并发场景，兼容 /v1/chat/completions。',
    useCases: ['内容分类', '结构化抽取', '高频客服'],
  },
  {
    slug: 'gpt-4o',
    name: 'GPT-4o',
    vendor: 'OpenAI',
    tone: 'emerald',
    contextWindow: 128000,
    maxOutput: 16384,
    priceInput: 18000,
    priceOutput: 72000,
    priceCacheRead: 9000,
    streaming: true,
    capabilities: ['流式', '视觉', '函数调用', 'JSON 模式'],
    tagline: 'OpenAI 旗舰多模态模型，兼顾推理质量与响应速度。',
    seoDesc:
      'GPT-4o 通过 GateHub 提供 OpenAI 兼容接口，上下文 128K、单次最多输出 16K tokens，输入 18 元/百万 tokens、输出 72 元/百万 tokens，支持流式与函数调用，按所选分组倍率计费。',
    useCases: ['多模态问答', '复杂工具编排', '长文档摘要'],
  },
  {
    slug: 'claude-3-5-sonnet',
    name: 'Claude 3.5 Sonnet',
    vendor: 'Anthropic',
    tone: 'amber',
    contextWindow: 200000,
    maxOutput: 8192,
    priceInput: 21000,
    priceOutput: 105000,
    priceCacheRead: 10500,
    streaming: true,
    capabilities: ['流式', '视觉', '函数调用', '长上下文'],
    tagline: 'Anthropic 主力模型，长上下文与代码能力突出。',
    seoDesc:
      'Claude 3.5 Sonnet 上下文 200K、单次最多输出 8K tokens，输入 21 元/百万 tokens、输出 105 元/百万 tokens，通过 GateHub 的 /v1/messages 与 OpenAI 兼容层统一接入，支持流式输出。',
    useCases: ['代码重构', '长文写作', '合同审阅'],
  },
  {
    slug: 'gemini-2.0-flash',
    name: 'Gemini 2.0 Flash',
    vendor: 'Google',
    tone: 'cyan',
    contextWindow: 1048576,
    maxOutput: 8192,
    priceInput: 700,
    priceOutput: 2800,
    priceCacheRead: 350,
    streaming: true,
    capabilities: ['流式', '视觉', '音频', '函数调用', '超长上下文'],
    tagline: 'Google 高速多模态模型，百万级上下文。',
    seoDesc:
      'Gemini 2.0 Flash 上下文 1M tokens、单次最多输出 8K tokens，输入 0.7 元/百万 tokens、输出 2.8 元/百万 tokens，支持图片/音频直接输入，可走 /v1beta/models/{model}:generateContent 原生协议或 OpenAI 兼容层。',
    useCases: ['超长文档检索', '音视频理解', '数据管道'],
  },
  {
    slug: 'deepseek-chat',
    name: 'DeepSeek Chat',
    vendor: 'OpenAI 兼容',
    tone: 'violet',
    contextWindow: 65536,
    maxOutput: 8192,
    priceInput: 1400,
    priceOutput: 5600,
    priceCacheRead: 700,
    streaming: true,
    capabilities: ['流式', '函数调用', 'JSON 模式'],
    tagline: 'DeepSeek 通用对话模型，中英双语与代码表现均衡。',
    seoDesc:
      'DeepSeek Chat 上下文 64K、单次最多输出 8K tokens，输入 1.4 元/百万 tokens、输出 5.6 元/百万 tokens，通过 GateHub 的 OpenAI 兼容通道接入，可获得统一限流、用量明细与失败不计费保障。',
    useCases: ['中文问答', '代码补全', '智能客服'],
  },
  {
    slug: 'text-embedding-3-small',
    name: 'Text Embedding 3 Small',
    vendor: 'OpenAI',
    tone: 'emerald',
    contextWindow: 8191,
    maxOutput: 0,
    priceInput: 140,
    priceOutput: 0,
    priceCacheRead: 70,
    streaming: false,
    capabilities: ['向量'],
    tagline: 'OpenAI 轻量向量模型，用于检索、聚类与语义搜索。',
    seoDesc:
      'Text Embedding 3 Small 上下文 8K tokens，输入 0.14 元/百万 tokens，只按输入计费、不产生输出 token，适合检索、聚类与语义搜索，经 GateHub 的 /v1/embeddings 调用。',
    useCases: ['向量检索', '文本聚类', '语义去重'],
  },
]

/** 全部能力标签（用于 /models 筛选） */
export const ALL_CAPABILITIES: string[] = Array.from(
  new Set(CATALOG.flatMap(m => m.capabilities)),
).sort((a, b) => a.localeCompare(b, 'zh-Hans-CN'))

/** 全部厂商（用于 /models 筛选） */
export const ALL_VENDORS: string[] = Array.from(new Set(CATALOG.map(m => m.vendor)))

/** 把「微元 / 1K tokens」换算为「元 / 1M tokens」 */
export function microPer1kToYuanPerMillion(micro: number): number {
  return (micro * 1000) / 1_000_000
}

/** 格式化「元 / 1M tokens」：整数不带小数，其余保留两位 */
export function formatYuanPerMillion(micro: number): string {
  const yuan = microPer1kToYuanPerMillion(micro)
  if (yuan === 0) return '0'
  return yuan % 1 === 0 ? String(yuan) : yuan.toFixed(2)
}

/** 按 slug 查找模型 */
export function findModel(slug: string): CatalogModel | undefined {
  return CATALOG.find(m => m.slug === slug)
}

/** 取相关模型：同厂商优先，其次同 tone */
export function relatedModels(slug: string, limit = 3): CatalogModel[] {
  const base = findModel(slug)
  if (!base) return CATALOG.slice(0, limit)
  const sameVendor = CATALOG.filter(m => m.slug !== slug && m.vendor === base.vendor)
  const sameTone = CATALOG.filter(
    m => m.slug !== slug && m.vendor !== base.vendor && m.tone === base.tone,
  )
  const rest = CATALOG.filter(
    m => m.slug !== slug && m.vendor !== base.vendor && m.tone !== base.tone,
  )
  return [...sameVendor, ...sameTone, ...rest].slice(0, limit)
}

/** 上下文窗口格式化：1000000 → 1M，131072 → 128K */
export function formatContext(tokens: number): string {
  if (tokens >= 1_000_000) return `${tokens / 1_000_000}M`
  return `${Math.round(tokens / 1000)}K`
}