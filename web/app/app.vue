<script setup lang="ts">
/**
 * 应用根组件
 * - 深浅色：cookie → html class 在 SSR 首屏即注入，避免闪烁
 * - 全局 Toast 挂载点放在这里，任何布局都能触发
 * - 站点品牌（标题 / Favicon / OG）：数据来自 /api/v1/site，服务端已解析默认值；
 *   预渲染时用占位名，hydrate 后自动换成真实站点名与图标
 */
const { htmlClass } = useTheme()
const { name, faviconUrl, ogImageUrl, description, formatTitle } = useSiteBranding()
const config = useRuntimeConfig()

/** 站内相对地址转绝对地址（og:image 要求绝对 URL）。 */
function absolute(path: string): string {
  if (!path) return ''
  if (/^https?:\/\//i.test(path)) return path
  const base = (config.public.siteUrl as string | undefined) || ''
  return `${base.replace(/\/$/, '')}${path.startsWith('/') ? path : `/${path}`}`
}

useHead({
  htmlAttrs: { class: htmlClass },
  // 页面只声明「自己叫什么」，站点名统一由模板拼接：改站点名不必动任何页面。
  titleTemplate: (chunk?: string) => formatTitle(chunk),
  link: computed(() => [{ rel: 'icon', key: 'site-favicon', href: faviconUrl.value || '/favicon.svg' }]),
  meta: computed(() => {
    const out: Array<Record<string, string>> = [{ property: 'og:site_name', content: name.value }]
    if (description.value) out.push({ name: 'description', content: description.value })
    if (ogImageUrl.value) out.push({ property: 'og:image', content: absolute(ogImageUrl.value) })
    return out
  }),
})
</script>

<template>
  <div>
    <NuxtLoadingIndicator color="var(--primary)" :height="2" />
    <NuxtLayout>
      <NuxtPage />
    </NuxtLayout>
    <UiToast />
  </div>
</template>