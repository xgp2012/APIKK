/**
 * 模型目录数据源（运行时 API 优先，静态快照兜底）
 *
 * - prerender 阶段：后端通常不可达 → 直接使用 app/utils/catalog.ts 快照
 * - node-server 运行时：`GET /v1/models` 成功后覆盖快照中的价格与上下文
 * - 任何异常都不抛出，保证页面始终可渲染（plan 13.1 兜底策略）
 */
import { CATALOG, type CatalogModel, type ModelTone } from '~/utils/catalog'

/** 后端可能返回的模型字段（snake_case 为准，兼容 camelCase） */
interface ApiModel {
  slug?: string
  model_slug?: string
  name?: string
  display_name?: string
  vendor?: string
  context_window?: number
  contextWindow?: number
  max_output?: number
  price_input?: number
  price_output?: number
  price_cache_read?: number
  capabilities?: string[]
  tagline?: string
  description?: string
  status?: number
}

const VENDOR_TONES: Record<string, ModelTone> = {
  OpenAI: 'emerald',
  Anthropic: 'amber',
  Google: 'cyan',
  DeepSeek: 'violet',
  阿里云: 'rose',
  '智谱 AI': 'rose',
  月之暗面: 'violet',
  字节跳动: 'cyan',
}

/** 把 API 记录合并到快照上（快照提供 SEO 文案与能力标签兜底） */
function mergeModel(base: CatalogModel | undefined, incoming: ApiModel): CatalogModel {
  const slug = incoming.slug ?? incoming.model_slug ?? base?.slug ?? ''
  const vendor = incoming.vendor ?? base?.vendor ?? '第三方'
  return {
    slug,
    name: incoming.display_name ?? incoming.name ?? base?.name ?? slug,
    vendor,
    tone: base?.tone ?? VENDOR_TONES[vendor] ?? 'cyan',
    contextWindow: incoming.context_window ?? incoming.contextWindow ?? base?.contextWindow ?? 0,
    maxOutput: incoming.max_output ?? base?.maxOutput ?? 0,
    priceInput: incoming.price_input ?? base?.priceInput ?? 0,
    priceOutput: incoming.price_output ?? base?.priceOutput ?? 0,
    priceCacheRead: incoming.price_cache_read ?? base?.priceCacheRead ?? 0,
    streaming: base?.streaming ?? true,
    capabilities: incoming.capabilities ?? base?.capabilities ?? [],
    tagline: incoming.tagline ?? incoming.description ?? base?.tagline ?? '',
    seoDesc: base?.seoDesc ?? incoming.description ?? '',
    useCases: base?.useCases ?? [],
  }
}

/** 读取目录：API 优先，失败回退快照 */
export async function useCatalog() {
  const { data } = await useAsyncData<CatalogModel[]>(
    'gatehub:catalog',
    async () => {
      try {
        const api = useApi()
        const payload = await api.get<
          { data?: ApiModel[]; models?: ApiModel[] } | ApiModel[]
        >('/v1/models', undefined, { auth: false, redirectOn401: false })
        const list = Array.isArray(payload)
          ? payload
          : (payload.data ?? payload.models ?? [])
        if (!list.length) return CATALOG
        return list.map(item => mergeModel(CATALOG.find(m => m.slug === (item.slug ?? item.model_slug)), item))
      } catch {
        // 后端不可达 / 未授权：使用静态快照
        return CATALOG
      }
    },
    { default: () => CATALOG },
  )

  return {
    models: computed<CatalogModel[]>(() => data.value ?? CATALOG),
  }
}