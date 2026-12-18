/**
 * 站点品牌读取层（标题 / 徽标 / Favicon / 页脚 / 联系方式）。
 *
 * 数据只有一个来源：`GET /api/v1/site` 的 `branding` 段落 —— 服务端已经把所有
 * 默认值（站点名、标题模板、页脚文案）解析成最终值，前端**不再自带一份配置**，
 * 否则后台改了名字而前端还在用常量兜底，就会出现「设置生效一半」。
 *
 * 唯一的前端常量是 `PRE_HYDRATION_NAME`：
 * - 预渲染是构建期行为，那时不可能知道运行时的站点名，产物里必须有一个静态标题；
 * - 它只在数据到达前出现（首屏 < 1 帧），hydrate 后立即被真实站点名替换；
 * - 取值与后端 `defaultBrandName` 保持一致，改后端默认值时同步改这里。
 */

/** 构建期静态占位名（= 后端 defaultBrandName，仅用于 hydrate 前的首屏）。 */
const PRE_HYDRATION_NAME = 'GateHub'

/** 标题模板的最终兜底（后端默认值相同；这里只防 branding 缺失时拼出空标题）。 */
const FALLBACK_TITLE_TEMPLATE = '{page} · {site}'

/** 把模板里的 {page} / {site} 展开；未知占位符原样保留（不猜）。 */
export function applyTitleTemplate(template: string, page: string, site: string): string {
  const tpl = template || FALLBACK_TITLE_TEMPLATE
  return tpl.replaceAll('{page}', page).replaceAll('{site}', site).trim()
}

export function useSiteBranding() {
  const { facts, ready: factsReady } = useSiteFacts()

  const branding = computed(() => facts.value?.branding ?? null)
  /** 品牌数据是否已到达（到达前布局用占位名，不做任何数字/图片编造）。 */
  const ready = computed(() => factsReady.value && branding.value !== null)

  const name = computed(() => branding.value?.name || PRE_HYDRATION_NAME)
  const titleTemplate = computed(() => branding.value?.title_template || FALLBACK_TITLE_TEMPLATE)
  const description = computed(() => branding.value?.description ?? '')
  const footerText = computed(() => branding.value?.footer_text ?? '')
  const icp = computed(() => branding.value?.icp ?? '')
  const supportEmail = computed(() => branding.value?.support_email ?? '')
  const social = computed(() => branding.value?.social ?? [])

  /** 站点 Logo：`source` 为 `none` 时为空串，布局回落到排版字标。 */
  const logoUrl = computed(() => (branding.value?.logo_source === 'none' ? '' : (branding.value?.logo_url ?? '')))
  const hasLogo = computed(() => logoUrl.value !== '')
  const faviconUrl = computed(() => branding.value?.favicon_url ?? '')
  const ogImageUrl = computed(() => branding.value?.og_image_url ?? '')

  /** 生成「页面标题」：page 是页面自身名（不含站点名），由模板决定站点名出现在哪。 */
  function formatTitle(page?: string): string {
    const site = name.value
    const chunk = (page ?? '').trim()
    if (!chunk) return site
    // 页面已经在标题里写了站点名时不再套模板，避免「Acme · Acme」。
    if (site && chunk.includes(site)) return chunk
    return applyTitleTemplate(titleTemplate.value, chunk, site)
  }

  return {
    branding,
    ready,
    name,
    titleTemplate,
    description,
    footerText,
    icp,
    supportEmail,
    social,
    logoUrl,
    hasLogo,
    faviconUrl,
    ogImageUrl,
    formatTitle,
  }
}