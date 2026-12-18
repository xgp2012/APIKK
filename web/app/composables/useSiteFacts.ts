/**
 * 站点事实（真实数据）数据源。
 *
 * 约束：营销页上出现的每个数字都必须来自 `GET /api/v1/site`。
 * - 该接口由网关自身提供（公开只读），数据取自模型目录与定价表，不是前端常量；
 * - 前端**不允许**保留任何兜底数字：请求中显示「—」，失败显示「实时数据不可用」；
 * - 只在浏览器侧拉取（`onMounted`），因此不影响 111 个页面的预渲染构建。
 */

export interface SiteModel {
  slug: string
  name: string
  vendor: string
  vendor_id: string
  context_len: number | null
  tagline: string
  price_input: number | null
  price_output: number | null
}

export interface SiteVendor {
  id: string
  label: string
  count: number
}

export interface SiteGroup {
  name: string
  display_name: string
  ratio: number
  rpm_limit: number
}

export interface SitePricing {
  groups: string[]
  rows: number
  updated_at?: string
  lowest_output?: {
    slug: string
    name: string
    micro_per_1k: number
  } | null
}

export interface SiteSocialLink {
  label: string
  url: string
}

/** 上传素材的元数据（未上传的槽位为 null）。 */
export interface SiteAssetMeta {
  url: string
  content_type: string
  sha256: string
  size: number
  updated_at: string
}

/**
 * 站点品牌信息。**所有字段都是服务端解析后的最终值**（默认值只在服务端定义）：
 * 前端不再判断「没配置就用 GateHub」——那样等于在前端留一份会漂移的配置。
 */
export interface SiteBranding {
  name: string
  title_template: string
  description: string
  logo_url: string
  logo_source: 'asset' | 'url' | 'none'
  favicon_url: string
  favicon_source: 'asset' | 'url' | 'none'
  og_image_url: string
  og_image_source: 'asset' | 'url' | 'none'
  footer_text: string
  icp: string
  support_email: string
  social: SiteSocialLink[]
  assets: Partial<Record<'logo' | 'favicon' | 'og', SiteAssetMeta>>
}

export interface SiteFacts {
  version: string
  currency: string
  micro_per_yuan: number
  runtime_mode?: string
  config_version?: string
  generated_at: string
  model_count: number
  models: SiteModel[]
  vendors: SiteVendor[]
  groups: SiteGroup[]
  pricing: SitePricing
  branding?: SiteBranding
}

/** 每次页面命中都重新拉取（接口自身带 60s 公共缓存，不在前端再加缓存层）。 */
export function useSiteFacts() {
  const facts = useState<SiteFacts | null>('site-facts', () => null)
  const pending = useState<boolean>('site-facts-pending', () => false)
  const error = useState<boolean>('site-facts-error', () => false)
  const loadedAt = useState<number>('site-facts-at', () => 0)

  async function load(force = false) {
    if (pending.value && !force) return
    // 60 秒内复用，避免单页多处调用时重复请求
    if (!force && facts.value && Date.now() - loadedAt.value < 60_000) return
    pending.value = true
    error.value = false
    try {
      facts.value = await $fetch<SiteFacts>('/api/v1/site', {
        headers: { accept: 'application/json' },
      })
      loadedAt.value = Date.now()
    } catch {
      // 这里不做任何兜底：拿不到就把页面交给「实时数据不可用」空态
      facts.value = null
      error.value = true
    } finally {
      pending.value = false
    }
  }

  onMounted(() => {
    void load()
  })

  /** 数据就绪：有值才能渲染数字 */
  const ready = computed(() => facts.value !== null)
  /** 正在首次加载 */
  const loading = computed(() => pending.value && facts.value === null)
  /** 真实失败（非首次加载中的空态） */
  const failed = computed(() => error.value && facts.value === null)

  return { facts, ready, loading, failed, pending, load }
}