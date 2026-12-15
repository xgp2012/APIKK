import { CATALOG, PRICING_UPDATED_AT } from '../../app/utils/catalog'

/**
 * 动态 sitemap：模型目录与全部模型详情页（plan 13.2）
 *
 * - 直接使用前端内置的模型快照，构建期与运行期都不依赖后端可用性
 * - lastmod 取「价格更新时间」，改价后 sitemap 会随之更新
 * - 缓存：public, max-age=600（与控制台/API 的 no-store 区分开）
 */
export default defineEventHandler((event) => {
  const config = useRuntimeConfig(event)
  const siteUrl = String(config.public.siteUrl).replace(/\/$/, '')
  const lastmod = PRICING_UPDATED_AT

  const esc = (value: string) =>
    value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')

  const urls = [
    { loc: `${siteUrl}/models`, priority: '0.9', changefreq: 'daily' },
    ...CATALOG.map(model => ({
      loc: `${siteUrl}/models/${model.slug}`,
      priority: '0.8',
      changefreq: 'weekly',
    })),
  ]

  const body = `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
${urls
  .map(
    item => `  <url>
    <loc>${esc(item.loc)}</loc>
    <lastmod>${lastmod}</lastmod>
    <changefreq>${item.changefreq}</changefreq>
    <priority>${item.priority}</priority>
  </url>`,
  )
  .join('\n')}
</urlset>
`

  setHeader(event, 'Content-Type', 'application/xml; charset=utf-8')
  setHeader(event, 'Cache-Control', 'public, max-age=600, s-maxage=600')
  return body
})