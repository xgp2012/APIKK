import { PRICING_UPDATED_AT } from '../../app/utils/catalog'
import { LEGAL_SLUGS } from '../../app/utils/legal'

/**
 * 动态 sitemap：营销页 / 文档 / 博客 / 法律页（plan 13.2）
 *
 * 与 sitemap-models.xml 分片，便于在后台单独观察收录情况；
 * 两者都会被 robots.txt 的 Sitemap 指令声明。
 */
export default defineEventHandler((event) => {
  const config = useRuntimeConfig(event)
  const siteUrl = String(config.public.siteUrl).replace(/\/$/, '')
  const lastmod = PRICING_UPDATED_AT

  const esc = (value: string) =>
    value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')

  const entries: { loc: string; priority: string; changefreq: string }[] = [
    { loc: `${siteUrl}/`, priority: '1.0', changefreq: 'weekly' },
    { loc: `${siteUrl}/pricing`, priority: '0.9', changefreq: 'daily' },
    { loc: `${siteUrl}/models`, priority: '0.9', changefreq: 'daily' },
    { loc: `${siteUrl}/docs/quickstart`, priority: '0.8', changefreq: 'weekly' },
    { loc: `${siteUrl}/docs/sdk`, priority: '0.7', changefreq: 'monthly' },
    { loc: `${siteUrl}/docs/errors`, priority: '0.6', changefreq: 'monthly' },
    { loc: `${siteUrl}/docs/billing`, priority: '0.7', changefreq: 'monthly' },
    { loc: `${siteUrl}/blog`, priority: '0.6', changefreq: 'weekly' },
    { loc: `${siteUrl}/changelog`, priority: '0.5', changefreq: 'weekly' },
    ...LEGAL_SLUGS.map(slug => ({
      loc: `${siteUrl}/legal/${slug}`,
      priority: '0.3',
      changefreq: 'yearly',
    })),
  ]

  const body = `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
${entries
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