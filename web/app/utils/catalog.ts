/**
 * 模型目录静态快照（数据兜底层）
 *
 * 用途：
 * - 当控制面 API（`GET /api/v1/models`）不可达时，营销页与模型页仍能渲染出完整内容；
 * - 同时作为构建期 prerender / sitemap 的唯一数据源，保证 `pnpm build` 不依赖后端可用性。
 *
 * 价格单位：微元 / 1K tokens（与 `model_pricing.price_input` 字段口径一致）。
 * 1 元 = 1,000,000 微元；前端展示统一按「元 / 1M tokens」换算。
 *
 * 运行时可用 API 覆盖：见 `useCatalog()`（composables/useCatalog.ts）。
 */

export type ModelTone = 'cyan' | 'violet' | 'amber' | 'emerald' | 'rose'

/** 单个模型的静态快照结构 */
export interface CatalogModel {
  /** 对外模型标识，同时作为 `/models/[slug]` 路由参数 */
  slug: string
  /** 展示名 */
  name: string
  /** 上游厂商展示名 */
  vendor: string
  /** 厂商色彩语言（对应 --tone-* 变量） */
  tone: ModelTone
  /** 上下文窗口（tokens） */
  contextWindow: number
  /** 单次最大输出（tokens） */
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

/** 价格快照更新时间（static preset 下用于页面显式展示「价格更新时间」） */
export const PRICING_UPDATED_AT = '2026-12-15'

/** 12 个模型的静态快照 */
export const CATALOG: CatalogModel[] = [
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
    tagline: '通用旗舰多模态，视觉与工具调用成熟',
    seoDesc:
      'GPT-4o 通过 GateHub 提供 OpenAI 兼容接口，上下文 128K、单次最多输出 16K tokens，输入 18 元/百万 tokens、输出 72 元/百万 tokens，支持流式与函数调用，按默认分组倍率 1.00 计费。',
    useCases: ['多模态问答', '复杂工具编排', '长文档摘要'],
  },
  {
    slug: 'gpt-4o-mini',
    name: 'GPT-4o mini',
    vendor: 'OpenAI',
    tone: 'emerald',
    contextWindow: 128000,
    maxOutput: 16384,
    priceInput: 1080,
    priceOutput: 4320,
    priceCacheRead: 540,
    streaming: true,
    capabilities: ['流式', '视觉', '函数调用', 'JSON 模式'],
    tagline: '低成本高频调用首选',
    seoDesc:
      'GPT-4o mini 通过 GateHub 提供，上下文 128K，输入 1.08 元/百万 tokens、输出 4.32 元/百万 tokens，适合分类、抽取、客服问答等高并发场景，兼容 /v1/chat/completions。',
    useCases: ['内容分类', '结构化抽取', '高频客服'],
  },
  {
    slug: 'claude-3-7-sonnet',
    name: 'Claude 3.7 Sonnet',
    vendor: 'Anthropic',
    tone: 'amber',
    contextWindow: 200000,
    maxOutput: 8192,
    priceInput: 21600,
    priceOutput: 108000,
    priceCacheRead: 10800,
    streaming: true,
    capabilities: ['流式', '视觉', '函数调用', '长上下文'],
    tagline: '长上下文写作与代码重构',
    seoDesc:
      'Claude 3.7 Sonnet 上下文 200K，输入 21.6 元/百万 tokens、输出 108 元/百万 tokens，通过 GateHub 的 /v1/messages 与 OpenAI 兼容层统一接入，支持提示缓存与流式输出。',
    useCases: ['代码重构', '长文写作', '合同审阅'],
  },
  {
    slug: 'claude-3-5-haiku',
    name: 'Claude 3.5 Haiku',
    vendor: 'Anthropic',
    tone: 'amber',
    contextWindow: 200000,
    maxOutput: 8192,
    priceInput: 5760,
    priceOutput: 28800,
    priceCacheRead: 2880,
    streaming: true,
    capabilities: ['流式', '函数调用', '长上下文'],
    tagline: '低延迟长文本处理',
    seoDesc:
      'Claude 3.5 Haiku 上下文 200K，输入 5.76 元/百万 tokens、输出 28.8 元/百万 tokens，延迟低、吞吐高，适合批量打标与日志清洗，经 GateHub 统一令牌鉴权。',
    useCases: ['批量打标', '日志清洗', '实时摘要'],
  },
  {
    slug: 'gemini-2-5-pro',
    name: 'Gemini 2.5 Pro',
    vendor: 'Google',
    tone: 'cyan',
    contextWindow: 1000000,
    maxOutput: 65536,
    priceInput: 9000,
    priceOutput: 36000,
    priceCacheRead: 2250,
    streaming: true,
    capabilities: ['流式', '视觉', '音频', '超长上下文', '推理'],
    tagline: '百万级上下文，音视频原生输入',
    seoDesc:
      'Gemini 2.5 Pro 上下文 1M tokens，输入 9 元/百万 tokens、输出 36 元/百万 tokens，支持图片/音频直接输入与 /v1beta/models/{model}:generateContent 原生协议，亦可通过 OpenAI 兼容层调用。',
    useCases: ['超长文档检索', '音视频理解', '整库代码分析'],
  },
  {
    slug: 'gemini-2-5-flash',
    name: 'Gemini 2.5 Flash',
    vendor: 'Google',
    tone: 'cyan',
    contextWindow: 1000000,
    maxOutput: 32768,
    priceInput: 1080,
    priceOutput: 4320,
    priceCacheRead: 270,
    streaming: true,
    capabilities: ['流式', '视觉', '超长上下文', 'JSON 模式'],
    tagline: '长上下文高性价比',
    seoDesc:
      'Gemini 2.5 Flash 上下文 1M tokens，输入 1.08 元/百万 tokens、输出 4.32 元/百万 tokens，适合大规模文档问答与数据管道，GateHub 侧按分组倍率统一结算。',
    useCases: ['文档问答', '数据管道', '批量翻译'],
  },
  {
    slug: 'deepseek-chat',
    name: 'DeepSeek Chat',
    vendor: 'DeepSeek',
    tone: 'violet',
    contextWindow: 131072,
    maxOutput: 8192,
    priceInput: 2000,
    priceOutput: 8000,
    priceCacheRead: 500,
    streaming: true,
    capabilities: ['流式', '函数调用', 'JSON 模式', '中文优化'],
    tagline: '中文语料友好，价格稳定',
    seoDesc:
      'DeepSeek Chat 上下文 131K，输入 2 元/百万 tokens、输出 8 元/百万 tokens，中文理解与代码能力均衡，通过 GateHub 接入可获得统一限流、用量明细与失败不计费保障。',
    useCases: ['中文问答', '代码补全', '智能客服'],
  },
  {
    slug: 'deepseek-reasoner',
    name: 'DeepSeek Reasoner',
    vendor: 'DeepSeek',
    tone: 'violet',
    contextWindow: 131072,
    maxOutput: 32768,
    priceInput: 4000,
    priceOutput: 16000,
    priceCacheRead: 1000,
    streaming: true,
    capabilities: ['流式', '推理', '中文优化'],
    tagline: '思维链推理，数学与逻辑任务',
    seoDesc:
      'DeepSeek Reasoner 上下文 131K、单次输出上限 32K，输入 4 元/百万 tokens、输出 16 元/百万 tokens，推理过程单独计费为推理 token，GateHub 会在响应头回填 X-GateHub-Cost。',
    useCases: ['数学推理', '逻辑校验', '复杂规划'],
  },
  {
    slug: 'qwen-max',
    name: '通义千问 Max',
    vendor: '阿里云',
    tone: 'rose',
    contextWindow: 32768,
    maxOutput: 8192,
    priceInput: 2400,
    priceOutput: 9600,
    priceCacheRead: 0,
    streaming: true,
    capabilities: ['流式', '函数调用', '中文优化', 'JSON 模式'],
    tagline: '国内节点低延迟，中文合规',
    seoDesc:
      '通义千问 Max 上下文 32K，输入 2.4 元/百万 tokens、输出 9.6 元/百万 tokens，模型部署在境内节点，适合对时延与数据出境有要求的业务，GateHub 支持分组白名单控制可用模型。',
    useCases: ['境内业务问答', '工单分类', '营销文案'],
  },
  {
    slug: 'glm-4-plus',
    name: 'GLM-4 Plus',
    vendor: '智谱 AI',
    tone: 'rose',
    contextWindow: 131072,
    maxOutput: 4096,
    priceInput: 5000,
    priceOutput: 5000,
    priceCacheRead: 0,
    streaming: true,
    capabilities: ['流式', '函数调用', '中文优化'],
    tagline: '输入输出同价，成本可预测',
    seoDesc:
      'GLM-4 Plus 上下文 128K，输入与输出均为 5 元/百万 tokens，价格结构简单便于预算估算，支持函数调用与流式输出，通过 GateHub 统一令牌与用量看板管理。',
    useCases: ['智能助手', '内容审核', '知识库问答'],
  },
  {
    slug: 'moonshot-v1-32k',
    name: 'Moonshot v1 32K',
    vendor: '月之暗面',
    tone: 'violet',
    contextWindow: 32768,
    maxOutput: 4096,
    priceInput: 24000,
    priceOutput: 24000,
    priceCacheRead: 0,
    streaming: true,
    capabilities: ['流式', '中文优化', '长上下文'],
    tagline: '长文阅读与结构化输出',
    seoDesc:
      'Moonshot v1 32K 上下文 32K，输入输出均 24 元/百万 tokens，擅长长文阅读与结构化输出，适合法务、投研等专业文档处理，GateHub 侧支持按令牌设置模型白名单。',
    useCases: ['投研报告', '法务审阅', '结构化输出'],
  },
  {
    slug: 'doubao-pro-32k',
    name: '豆包 Pro 32K',
    vendor: '字节跳动',
    tone: 'cyan',
    contextWindow: 32768,
    maxOutput: 4096,
    priceInput: 800,
    priceOutput: 2000,
    priceCacheRead: 0,
    streaming: true,
    capabilities: ['流式', '中文优化', 'JSON 模式'],
    tagline: '极致性价比，海量调用',
    seoDesc:
      '豆包 Pro 32K 上下文 32K，输入 0.8 元/百万 tokens、输出 2 元/百万 tokens，单价为目录内最低区间，适合海量短文本处理，GateHub 提供 rpm/tpm 与并发上限保护。',
    useCases: ['海量短文本', '评论分析', '批量生成'],
  },
]

/** 分组倍率表（与 plan 决策 D-03 一致） */
export interface GroupRatio {
  name: string
  ratio: number
  rpm: number
  note: string
  tone: ModelTone
}

export const GROUP_RATIOS: GroupRatio[] = [
  { name: 'default', ratio: 1.0, rpm: 60, note: '注册即得，标准倍率', tone: 'cyan' },
  { name: 'vip', ratio: 0.85, rpm: 300, note: '人工开通，享受 8.5 折', tone: 'violet' },
  { name: 'svip', ratio: 0.75, rpm: 600, note: '人工开通，享受 7.5 折', tone: 'emerald' },
  { name: 'free', ratio: 1.0, rpm: 3, note: '首日 5 元体验额度，限速 3 rpm', tone: 'amber' },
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

/** 目录中最便宜的输出价格（微元/1K），用于「起价」文案 */
export function lowestOutputPrice(): number {
  return Math.min(...CATALOG.map(m => m.priceOutput))
}

/** 上下文窗口格式化：1000000 → 1M，131072 → 128K */
export function formatContext(tokens: number): string {
  if (tokens >= 1_000_000) return `${tokens / 1_000_000}M`
  return `${Math.round(tokens / 1000)}K`
}