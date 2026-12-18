import tailwindcss from '@tailwindcss/vite'
import { CATALOG } from './app/utils/catalog'

/* ------------------------------------------------------------------ *
 * 1. 站点基址（可用 NUXT_PUBLIC_SITE_URL 覆盖）
 * ------------------------------------------------------------------ */
const SITE_URL = process.env.NUXT_PUBLIC_SITE_URL || 'https://www.example.com'

/* ------------------------------------------------------------------ *
 * 2. 预渲染路由清单：单一常量，三种 preset 共用
 *    （plan 3.4「预渲染路由清单集中在 prerenderRoutes 单一常量」）
 * ------------------------------------------------------------------ */
export const PRERENDER_ROUTES: string[] = [
  '/',
  '/pricing',
  '/models',
  ...CATALOG.map(m => `/models/${m.slug}`),
  '/docs/quickstart',
  '/docs/sdk',
  '/docs/errors',
  '/docs/billing',
  '/blog',
  '/changelog',
  '/legal/terms',
  '/legal/privacy',
  '/legal/refund',
  '/legal/aup',
  '/login',
  '/register',
]

/* ------------------------------------------------------------------ *
 * 3. routeRules 表格化维护：一处修改，全形态生效（plan 3.4 / 13.1）
 *
 *    三类行：
 *    - prerender 行：构建期静态化，CDN 直出零 Node
 *    - swr 行：Nitro ISR，后台改价后经 revalidate webhook 刷新
 *    - csr 行：控制台/管理后台纯客户端渲染 + noindex 响应头
 *
 *    同一路径被多行命中时按顺序合并（后者覆盖前者），
 *    因此 `/models/**` 同时拿到 prerender 与 swr 语义（static preset 用前者，
 *    node-server preset 用后者），页面组件完全不感知 preset。
 * ------------------------------------------------------------------ */
interface RouteRuleRow {
  match: string
  /** 构建期预渲染 */
  prerender?: boolean
  /** Nitro ISR 秒数 */
  swr?: number
  /** 是否客户端渲染（false = 关闭 SSR） */
  ssr?: boolean
  /** 是否加 noindex 头 */
  noindex?: boolean
  /** 缓存策略说明（仅文档用，不进入 Nitro 配置） */
  note?: string
}

const ROUTE_RULE_TABLE: RouteRuleRow[] = [
  // ---- prerender 组（营销页 / 文档 / 内容 / 法律页 / 登录注册）
  { match: '/', prerender: true, note: '营销首页' },
  { match: '/pricing', prerender: true, note: '价格页（static 下随构建快照更新）' },
  { match: '/models/**', prerender: true, note: '模型目录与详情页' },
  { match: '/docs/**', prerender: true, note: '@nuxt/content 文档' },
  { match: '/blog/**', prerender: true, note: '博客' },
  { match: '/changelog', prerender: true, note: '更新日志' },
  { match: '/legal/**', prerender: true, note: '法律页' },
  { match: '/login', prerender: true, note: '登录（CSR 逻辑，壳层可静态化）' },
  { match: '/register', prerender: true, note: '注册（CSR 逻辑，壳层可静态化）' },
  // ---- swr 组（Nitro ISR 新鲜度）
  { match: '/models', swr: 600, note: '目录 10 分钟' },
  { match: '/models/**', swr: 3600, note: '详情 60 分钟' },
  // ---- CSR 组（控制台 / 管理后台）
  {
    match: '/console/**',
    ssr: false,
    noindex: true,
    note: '用户控制台：纯 CSR，不索引',
  },
  {
    match: '/admin/**',
    ssr: false,
    noindex: true,
    note: '管理后台：纯 CSR，不索引',
  },
]

/** 把表格编译成 Nitro 可消费的 routeRules 对象 */
function buildRouteRules(rows: RouteRuleRow[]): Record<string, Record<string, unknown>> {
  const rules: Record<string, Record<string, unknown>> = {}
  for (const row of rows) {
    const current = rules[row.match] ?? (rules[row.match] = {})
    if (row.prerender) current.prerender = true
    if (typeof row.swr === 'number') current.swr = row.swr
    if (row.ssr === false) current.ssr = false
    if (row.noindex) {
      const headers = (current.headers as Record<string, string> | undefined) ?? {}
      headers['X-Robots-Tag'] = 'noindex, nofollow'
      headers['Cache-Control'] = 'private, no-store'
      current.headers = headers
    }
  }
  return rules
}

const ROUTE_RULES = buildRouteRules(ROUTE_RULE_TABLE)

/* ------------------------------------------------------------------ *
 * 4. Nuxt 配置
 * ------------------------------------------------------------------ */
export default defineNuxtConfig({
  compatibilityDate: '2025-01-01',

  devtools: { enabled: false },

  modules: [
    '@pinia/nuxt',
    '@nuxt/content',
    '@nuxtjs/i18n',
    '@nuxtjs/seo',
  ],

  css: ['~/assets/css/main.css'],

  // Tailwind v4：以 Vite 插件方式接入，token 全部走 @theme 映射
  vite: {
    plugins: [tailwindcss()],
  },

  app: {
    head: {
      // 页面标题已自带品牌（如「价格 · GateHub 计费说明」），这里关掉 @nuxtjs/seo 的
      // 默认「%s | 站点名」后缀，避免出现「… | GateHub | GateHub」的重复。
      titleTemplate: '%s',
      // 注意：不设置 htmlAttrs.lang，语言由 i18n 模块按 locale 注入（避免与 @nuxtjs/i18n 冲突）
      meta: [
        { name: 'format-detection', content: 'telephone=no' },
        { name: 'theme-color', content: '#fbfbfc', media: '(prefers-color-scheme: light)' },
        { name: 'theme-color', content: '#0b0c0f', media: '(prefers-color-scheme: dark)' },
      ],
      link: [
        // key 与 app.vue 运行时注入的 icon 相同：unhead 按 key 去重，
        // 后台配置了站点 Favicon 后会「替换」这条构建期默认值，而不是并列两个 icon。
        { rel: 'icon', key: 'site-favicon', type: 'image/svg+xml', href: '/favicon.svg' },
        // 自托管字体（字体文件放入 public/fonts，见 app/assets/css/main.css @font-face）
        { rel: 'preload', as: 'font', type: 'font/woff2', href: '/fonts/inter-var.woff2', crossorigin: '' },
        { rel: 'preload', as: 'font', type: 'font/woff2', href: '/fonts/jetbrains-mono.woff2', crossorigin: '' },
      ],
    },
  },

  /* ---------------- 运行时配置：preset 差异只允许出现在这里 ---------------- */
  runtimeConfig: {
    public: {
      // 控制面 API 基址（前端唯一出口，见 app/composables/useApi.ts）：
      // - 默认同域 `/api/v1`（Nitro 反代到网关，零 CORS）
      // - 独立 API 域名时用 NUXT_PUBLIC_API_BASE 覆盖为完整地址，如 https://api.example.com/api/v1
      apiBase: process.env.NUXT_PUBLIC_API_BASE || '/api/v1',
      // 站点基址：用于 canonical / sitemap / OG 图 / 结构化数据（NUXT_PUBLIC_SITE_URL）
      siteUrl: SITE_URL,
      // 控制面版本，用于页脚与调试角标
      appVersion: 'v1',
    },
  },

  nitro: {
    // 默认 node-server；`NITRO_PRESET=static` 由 pnpm build:static 切换
    preset: process.env.NITRO_PRESET || 'node-server',
    compressPublicAssets: { gzip: true, brotli: true },
    prerender: {
      // 页面清单来自 PRERENDER_ROUTES 常量；两个分片 sitemap 也一并静态化，
      // 保证 static preset 下无需 Node 进程即可提供（plan 13.2）
      routes: [...PRERENDER_ROUTES, '/sitemap-pages.xml', '/sitemap-models.xml', '/robots.txt'],
      crawlLinks: true,
      // 兜底：单页渲染失败不阻断构建（plan 13.1：SSR 失败返回 SPA fallback）
      failOnError: false,
      concurrency: 4,
    },
    routeRules: ROUTE_RULES,
  },

  routeRules: ROUTE_RULES,

  /* ---------------- i18n ---------------- */
  i18n: {
    defaultLocale: 'zh-CN',
    strategy: 'no_prefix',
    locales: [
      { code: 'zh-CN', language: 'zh-CN', name: '简体中文' },
      { code: 'en', language: 'en-US', name: 'English' },
    ],
    detectBrowserLanguage: false,
    bundle: { optimizeTranslationDirective: false },
  },

  /* ---------------- @nuxt/content ---------------- */
  content: {
    build: {
      markdown: {
        highlight: {
          theme: { default: 'github-light', dark: 'github-dark' },
          langs: ['bash', 'json', 'ts', 'js', 'python', 'go', 'http', 'yaml'],
        },
      },
    },
  },

  /* ---------------- @nuxtjs/seo ---------------- */
  site: {
    url: SITE_URL,
    name: 'GateHub',
    description:
      'GateHub 是 OpenAI 兼容的多模型 AI API 网关，统一令牌、按量计费、渠道容错与用量看板，一套接口接入 OpenAI、Anthropic、Gemini 与国内主流模型。',
    defaultLocale: 'zh-CN',
    trailingSlash: false,
  },
  schemaOrg: {
    identity: { type: 'Organization', name: 'GateHub' },
  },
  sitemap: {
    autoLastmod: true,
    exclude: ['/console/**', '/admin/**', '/login', '/register'],
  },
  robots: {
    groups: [
      {
        userAgent: ['*'],
        allow: ['/'],
        // plan 13.2：控制台、管理后台、对外 API 不进索引
        disallow: ['/console', '/admin', '/api'],
      },
    ],
    sitemap: ['/sitemap.xml', '/sitemap-pages.xml', '/sitemap-models.xml'],
  },

  /* ---------------- 其他 ---------------- */
  experimental: {
    payloadExtraction: true,
  },
  typescript: {
    strict: true,
    typeCheck: false,
  },
  eslint: {
    config: {
      stylistic: false,
    },
  },
})