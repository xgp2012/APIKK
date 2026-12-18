<script setup lang="ts">
/**
 * 文档页（prerender + @nuxt/content）
 * 路由：/docs/quickstart、/docs/sdk、/docs/errors、/docs/billing
 */
const route = useRoute()
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)

const DOCS_NAV = [
  { to: '/docs/quickstart', label: '快速开始', desc: '五分钟发出第一个请求' },
  { to: '/docs/sdk', label: 'SDK 对接', desc: '多语言客户端与重试策略' },
  { to: '/docs/errors', label: '错误码', desc: '状态码、错误体与排查' },
  { to: '/docs/billing', label: '计费规则', desc: '预扣、结算与对账' },
]

const activePath = computed(() => route.path.replace(/\/$/, ''))

const { data: doc } = await useAsyncData(`doc:${route.path}`, () =>
  queryCollection('docs').path(activePath.value).first(),
)

if (!doc.value) {
  throw createError({ statusCode: 404, statusMessage: '文档不存在', fatal: true })
}

const { name: brandName } = useSiteBranding()
const docTitle = computed(() => doc.value?.title ?? '文档')
const docDesc = computed(() => doc.value?.description ?? '开发者文档')

const currentIndex = computed(() => DOCS_NAV.findIndex(item => item.to === activePath.value))
const prev = computed(() => (currentIndex.value > 0 ? DOCS_NAV[currentIndex.value - 1] : null))
const next = computed(() =>
  currentIndex.value >= 0 && currentIndex.value < DOCS_NAV.length - 1 ? DOCS_NAV[currentIndex.value + 1] : null,
)

useSeoMeta({
  title: `${docTitle.value} · 文档`,
  description: docDesc.value,
  ogTitle: `${docTitle.value} · 文档`,
  ogDescription: docDesc.value,
  ogType: 'article',
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}${activePath.value}` }],
  script: [
    jsonLdScript({
      '@context': 'https://schema.org',
      '@type': 'TechArticle',
      headline: docTitle.value,
      description: docDesc.value,
      url: `${siteUrl}${activePath.value}`,
      author: { '@type': 'Organization', name: brandName.value },
    }),
    jsonLdScript(breadcrumbLd([
      { name: '首页', url: `${siteUrl}/` },
      { name: '文档', url: `${siteUrl}/docs/quickstart` },
      { name: docTitle.value, url: `${siteUrl}${activePath.value}` },
    ])),
  ],
})
</script>

<template>
  <div class="mx-auto w-full max-w-6xl px-4 py-10">
    <div class="grid gap-8 lg:grid-cols-[15rem_minmax(0,1fr)]">
      <!-- 文档导航 -->
      <aside class="lg:sticky lg:top-20 lg:self-start">
        <p class="text-xs font-medium text-text">开发者文档</p>
        <nav class="mt-2 flex flex-col gap-0.5" aria-label="文档目录">
          <NuxtLink
            v-for="item in DOCS_NAV"
            :key="item.to"
            :to="item.to"
            class="rounded-[var(--radius-sm)] px-2.5 py-1.5 transition-colors duration-150"
            :class="
              activePath === item.to
                ? 'bg-ink text-paper'
                : 'text-text-2 hover:bg-surface-2 hover:text-text'
            "
            :aria-current="activePath === item.to ? 'page' : undefined"
          >
            <span class="block text-sm">{{ item.label }}</span>
            <span class="block text-[11px] text-text-3">{{ item.desc }}</span>
          </NuxtLink>
        </nav>
        <div class="mt-4 rounded-[var(--radius)] border border-border bg-surface p-3">
          <p class="text-xs font-medium text-text">需要更多模型？</p>
          <p class="mt-1 text-[11px] leading-relaxed text-text-3">
            模型目录含 12 个模型的上下文与价格，可直接对比选型。
          </p>
          <UiButton to="/models" size="sm" variant="outline" class="mt-2">模型目录</UiButton>
        </div>
      </aside>

      <!-- 正文 -->
      <article class="min-w-0">
        <nav class="flex items-center gap-1.5 text-xs text-text-3" aria-label="面包屑">
          <NuxtLink to="/" class="hover:text-text-2">首页</NuxtLink>
          <span aria-hidden="true">/</span>
          <span>文档</span>
          <span aria-hidden="true">/</span>
          <span class="text-text-2">{{ docTitle }}</span>
        </nav>

        <h1 class="mt-3 text-2xl font-semibold tracking-tight text-text">{{ docTitle }}</h1>
        <p v-if="docDesc" class="mt-1.5 text-sm text-text-2">{{ docDesc }}</p>

        <div class="prose-gh mt-6 max-w-none">
          <ContentRenderer :value="doc" />
        </div>

        <div class="mt-10 flex items-center justify-between gap-3 border-t border-border pt-4">
          <UiButton v-if="prev" :to="prev.to" size="sm" variant="ghost">← {{ prev.label }}</UiButton>
          <span v-else />
          <UiButton v-if="next" :to="next.to" size="sm" variant="outline">{{ next.label }} →</UiButton>
        </div>
      </article>
    </div>
  </div>
</template>