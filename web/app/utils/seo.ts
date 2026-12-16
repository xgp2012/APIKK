/**
 * SEO 结构化数据与常见问答（plan 13.2）
 *
 * 手动生成 JSON-LD，避免依赖模块内部 API：
 * Organization / WebSite(SearchAction) / SoftwareApplication / Product+AggregateOffer
 * BreadcrumbList / FAQPage
 */
import type { CatalogModel } from './catalog'

export interface FaqItem {
  q: string
  a: string
}

/** 首页 FAQ */
export const HOME_FAQ: FaqItem[] = [
  {
    q: 'GateHub 与直接调用官方 API 有什么区别？',
    a: '接口协议与官方保持一致（OpenAI 兼容），区别在于统一账号、统一令牌、统一账单：一个令牌可调用多个厂商模型，用量与费用在同一个看板里统计，上游故障时自动切换渠道重试。',
  },
  {
    q: '接入需要改代码吗？',
    a: '使用 OpenAI SDK 时只需把 baseURL 指向 GateHub、把 apiKey 换成 GateHub 令牌，业务代码无需改动；Anthropic 与 Gemini 原生协议同样支持，可分别走 /v1/messages 与 /v1beta/models/{model}:generateContent。',
  },
  {
    q: '如何计费？有最低消费吗？',
    a: '按量计费，无最低消费、无月费。充值是预付额度，请求结束后按真实 token 数结算，未使用的额度可申请退款（见退款政策）。',
  },
  {
    q: '支持流式输出与函数调用吗？',
    a: '支持。流式走 SSE，逐块下发且不攒批；函数调用、JSON 模式、视觉输入按各模型能力支持，模型详情页标注了可用能力标签。',
  },
  {
    q: '上游失败会扣费吗？',
    a: '上游 5xx 与客户端 4xx 默认不计费；若已预扣则释放。可重试错误在未写出任何字节前会换渠道重试，最多重试 routing.retry_max 次。',
  },
]

/** 定价页 FAQ */
export const PRICING_FAQ: FaqItem[] = [
  {
    q: '分组倍率是怎么算的？',
    a: '最终扣费 = 模型单价 × 分组倍率。default 为 1.00，vip 为 0.85，svip 为 0.75，free 为 1.00 但限速 3 rpm。分组由后台人工调整，不做自动升降级。',
  },
  {
    q: '价格多久更新一次？',
    a: 'node-server 形态下改价通过 revalidate webhook 即时生效；static 形态下随构建快照更新（默认 30 分钟）。页面顶部的「价格更新时间」始终显示当前数据时间。',
  },
  {
    q: '余额不足会怎样？',
    a: '预扣阶段即拒绝请求并返回额度不足错误，不会产生欠费。充值到账后立即可用，无需重新创建令牌。',
  },
  {
    q: '为什么同一模型不同分组价格不同？',
    a: '分组是针对高频 / 长期客户的折扣约定，同时也用于隔离风控与限速策略。倍率只影响价格，不改变模型能力与上下文长度。',
  },
]

/** 模型页 FAQ 模板（叠加模型真实价格与上下文） */
export function modelFaq(model: CatalogModel): FaqItem[] {
  const ctx = model.contextWindow >= 1_000_000 ? `${model.contextWindow / 1_000_000}M` : `${Math.round(model.contextWindow / 1000)}K`
  return [
    {
      q: `调用 ${model.name} 怎么收费？`,
      a: `${model.name} 输入 ${(model.priceInput * 1000) / 1_000_000} 元/百万 tokens、输出 ${(model.priceOutput * 1000) / 1_000_000} 元/百万 tokens（default 分组）。实际扣费 = 单价 × 分组倍率，各分组倍率见价格页。`,
    },
    {
      q: `${model.name} 的上下文与最大输出是多少？`,
      a: model.maxOutput > 0
        ? `上下文窗口 ${ctx} tokens，单次最大输出 ${model.maxOutput} tokens。超出上下文会被上游拒绝，建议在客户端做截断或分段。`
        : `上下文窗口 ${ctx} tokens。这是向量模型，只按输入 token 计费，不产生输出 token，因此没有「最大输出」概念。`,
    },
    {
      q: `可以用 OpenAI SDK 直接调用 ${model.name} 吗？`,
      a: `可以。把 baseURL 设为 GateHub 的 /v1，model 指定为 "${model.slug}" 即可，SDK 的其余参数与官方保持一致。`,
    },
    {
      q: `${model.name} 支持哪些能力？`,
      a: `当前支持：${model.capabilities.join('、')}。能力由上游模型决定，GateHub 只做协议适配与透传。`,
    },
  ]
}

/** 生成 JSON-LD 脚本内容（useHead 的 innerHTML） */
export function jsonLdScript(payload: Record<string, unknown>) {
  return {
    type: 'application/ld+json',
    innerHTML: JSON.stringify(payload),
  }
}

/** FAQPage 结构化数据 */
export function faqPageLd(items: FaqItem[]) {
  return {
    '@context': 'https://schema.org',
    '@type': 'FAQPage',
    mainEntity: items.map(item => ({
      '@type': 'Question',
      name: item.q,
      acceptedAnswer: { '@type': 'Answer', text: item.a },
    })),
  }
}

/** BreadcrumbList 结构化数据 */
export function breadcrumbLd(items: { name: string; url: string }[]) {
  return {
    '@context': 'https://schema.org',
    '@type': 'BreadcrumbList',
    itemListElement: items.map((item, index) => ({
      '@type': 'ListItem',
      position: index + 1,
      name: item.name,
      item: item.url,
    })),
  }
}

/** 模型页 Product + AggregateOffer 结构化数据 */
export function modelProductLd(model: CatalogModel, siteUrl: string) {
  const low = Math.min((model.priceInput * 1000) / 1_000_000, (model.priceOutput * 1000) / 1_000_000)
  const high = Math.max((model.priceInput * 1000) / 1_000_000, (model.priceOutput * 1000) / 1_000_000)
  return {
    '@context': 'https://schema.org',
    '@type': 'Product',
    name: `${model.name} API`,
    description: model.seoDesc,
    brand: { '@type': 'Brand', name: model.vendor },
    category: 'AI API 服务',
    url: `${siteUrl}/models/${model.slug}`,
    offers: {
      '@type': 'AggregateOffer',
      priceCurrency: 'CNY',
      lowPrice: low.toFixed(2),
      highPrice: high.toFixed(2),
      offerCount: 1,
      availability: 'https://schema.org/InStock',
      // 只输出 default 分组的真实单价区间；其他分组倍率属运行时数据，不在此编造。
      offers: [
        { '@type': 'Offer', name: 'default 分组（元 / 百万 tokens）', price: low.toFixed(2), priceCurrency: 'CNY' },
      ],
    },
  }
}

/** 首页 SoftwareApplication 结构化数据 */
export function softwareAppLd(siteUrl: string, lowest: number | null) {
  return {
    '@context': 'https://schema.org',
    '@type': 'SoftwareApplication',
    name: 'GateHub',
    applicationCategory: 'DeveloperApplication',
    operatingSystem: 'Web',
    url: siteUrl,
    description:
      'OpenAI 兼容的多模型 AI API 网关，统一令牌与按量计费，支持流式输出、渠道容错与用量看板。',
    // 价格来自 /api/v1/site；拿不到就不输出 offers，绝不写入占位价。
    ...(lowest === null
      ? {}
      : {
          offers: {
            '@type': 'Offer',
            price: lowest.toFixed(2),
            priceCurrency: 'CNY',
            description: '按量计费，起步价（元 / 百万 tokens）',
          },
        }),
  }
}