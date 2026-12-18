<script setup lang="ts">
/**
 * 模型目录（Nitro ISR：swr 600）
 *
 * 搜索与筛选在 hydration 后由客户端完成：
 * 首屏 SSR 输出全量列表（可被爬虫抓取），输入框交互不触发额外请求。
 */
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)
const { models } = useCatalog()
const route = useRoute()

// 价格更新时间属运行时数据（GET /api/v1/site），拿不到显示「—」
const { facts } = useSiteFacts()
const { name: brandName } = useSiteBranding()
const updatedAt = computed(() => {
  const iso = facts.value?.pricing.updated_at
  return iso ? iso.slice(0, 10) : null
})

const q = ref(typeof route.query.q === 'string' ? route.query.q : '')
const vendor = ref('all')
const capability = ref('all')
const sort = ref<'name' | 'input' | 'context'>('name')

const vendorOptions = computed(() => [
  { value: 'all', label: '全部厂商' },
  ...ALL_VENDORS.map(v => ({ value: v, label: v })),
])

const capabilityOptions = computed(() => [
  { value: 'all', label: '全部能力' },
  ...ALL_CAPABILITIES.map(c => ({ value: c, label: c })),
])

const sortOptions = [
  { value: 'name', label: '按名称' },
  { value: 'input', label: '按输入价（低→高）' },
  { value: 'context', label: '按上下文（大→小）' },
]

const filtered = computed(() => {
  const keyword = q.value.trim().toLowerCase()
  let list = models.value.filter((model) => {
    const matchKeyword =
      !keyword ||
      model.slug.includes(keyword) ||
      model.name.toLowerCase().includes(keyword) ||
      model.vendor.toLowerCase().includes(keyword) ||
      model.capabilities.some(c => c.toLowerCase().includes(keyword))
    const matchVendor = vendor.value === 'all' || model.vendor === vendor.value
    const matchCapability = capability.value === 'all' || model.capabilities.includes(capability.value)
    return matchKeyword && matchVendor && matchCapability
  })

  list = [...list].sort((a, b) => {
    if (sort.value === 'input') return a.priceInput - b.priceInput
    if (sort.value === 'context') return b.contextWindow - a.contextWindow
    return a.name.localeCompare(b.name, 'zh-Hans-CN')
  })
  return list
})

const hasFilter = computed(() => Boolean(q.value.trim()) || vendor.value !== 'all' || capability.value !== 'all')

function reset() {
  q.value = ''
  vendor.value = 'all'
  capability.value = 'all'
  sort.value = 'name'
}

useSeoMeta({
  title: '模型目录 · 支持的大模型与价格',
  description: `当前提供 ${CATALOG.length} 个公开模型（${CATALOG.map(m => m.name).join('、')}），全部 OpenAI 兼容，价格与上下文长度一页对比。`,
  ogTitle: '模型目录',
  ogDescription: '多厂商模型的价格、上下文与能力标签对比。',
  ogType: 'website',
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}/models` }],
  script: [
    jsonLdScript({
      '@context': 'https://schema.org',
      '@type': 'ItemList',
      name: `${brandName.value} 模型目录`,
      numberOfItems: models.value.length,
      itemListElement: models.value.map((model, index) => ({
        '@type': 'ListItem',
        position: index + 1,
        name: model.name,
        url: `${siteUrl}/models/${model.slug}`,
      })),
    }),
    jsonLdScript(breadcrumbLd([
      { name: '首页', url: `${siteUrl}/` },
      { name: '模型目录', url: `${siteUrl}/models` },
    ])),
  ],
})
</script>

<template>
  <div class="mx-auto w-full max-w-6xl px-4 py-12">
    <header class="max-w-3xl">
      <UiBadge tone="cyan">{{ models.length }} 个模型</UiBadge>
      <h1 class="mt-3 text-2xl font-semibold tracking-tight text-text">模型目录</h1>
      <p class="mt-2 text-sm leading-relaxed text-text-2">
        全部模型共用一把令牌与同一个 <code class="font-mono text-xs text-text">/v1</code> 入口。
        价格单位为「元 / 百万 tokens（default 分组）」，更新时间取自网关。
        <span class="tabular-nums">价格更新时间：{{ updatedAt ?? '—' }}</span>
      </p>
    </header>

    <!-- 筛选区（hydration 后生效） -->
    <div class="mt-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <UiInput v-model="q" type="search" placeholder="搜索模型名、厂商或能力" size="sm">
        <template #prefix>
          <span class="pl-2.5 text-text-3">
            <svg viewBox="0 0 24 24" fill="none" class="size-3.5" aria-hidden="true">
              <circle cx="11" cy="11" r="6" stroke="currentColor" stroke-width="1.7" />
              <path d="M15.5 15.5 20 20" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" />
            </svg>
          </span>
        </template>
      </UiInput>
      <UiSelect v-model="vendor" :options="vendorOptions" size="sm" label="厂商" />
      <UiSelect v-model="capability" :options="capabilityOptions" size="sm" label="能力" />
      <UiSelect v-model="sort" :options="sortOptions" size="sm" label="排序" />
    </div>

    <div class="mt-3 flex items-center justify-between gap-3">
      <p class="text-xs text-text-3">
        匹配 <span class="font-mono tabular-nums text-text-2">{{ filtered.length }}</span> 个模型
      </p>
      <UiButton v-if="hasFilter" size="sm" variant="ghost" @click="reset">清除筛选</UiButton>
    </div>

    <!-- 卡片网格 -->
    <div v-if="filtered.length" class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
      <NuxtLink
        v-for="model in filtered"
        :key="model.slug"
        :to="`/models/${model.slug}`"
        class="group rounded-[var(--radius)] border border-border bg-surface p-4 transition-colors duration-150 hover:bg-surface-2"
      >
        <div class="flex items-start justify-between gap-2">
          <div class="min-w-0">
            <p class="truncate text-sm font-medium text-text group-hover:underline">{{ model.name }}</p>
            <p class="mt-0.5 text-xs text-text-3">{{ model.vendor }}</p>
          </div>
          <UiBadge :tone="model.tone">{{ formatContext(model.contextWindow) }}</UiBadge>
        </div>

        <p class="mt-2 line-clamp-2 text-xs leading-relaxed text-text-2">{{ model.tagline }}</p>

        <div class="mt-3 flex flex-wrap gap-1">
          <UiBadge v-for="cap in model.capabilities.slice(0, 3)" :key="cap" tone="neutral">{{ cap }}</UiBadge>
        </div>

        <dl class="mt-3 grid grid-cols-3 gap-2 border-t border-border pt-2.5 text-[11px]">
          <div>
            <dt class="text-text-3">输入</dt>
            <dd class="font-mono tabular-nums text-text">{{ formatYuanPerMillion(model.priceInput) }}</dd>
          </div>
          <div>
            <dt class="text-text-3">输出</dt>
            <dd class="font-mono tabular-nums text-text">{{ formatYuanPerMillion(model.priceOutput) }}</dd>
          </div>
          <div>
            <dt class="text-text-3">上限输出</dt>
            <dd class="font-mono tabular-nums text-text">{{ formatContext(model.maxOutput) }}</dd>
          </div>
        </dl>
      </NuxtLink>
    </div>

    <UiCard v-else class="mt-4" padding="none">
      <UiEmptyState
        title="没有匹配的模型"
        description="试试更短的关键词，或清除厂商与能力筛选条件。"
      >
        <template #action>
          <UiButton size="sm" variant="outline" @click="reset">清除筛选</UiButton>
        </template>
      </UiEmptyState>
    </UiCard>

    <section class="mt-10 bordered-none">
      <UiCard padding="lg">
        <h2 class="text-sm font-semibold text-text">怎么选模型</h2>
        <ul class="mt-2 space-y-1.5 text-xs leading-relaxed text-text-2">
          <li>· 高并发短请求：优先看输入价与 rpm 限额，豆包 Pro / GPT-4o mini 更省。</li>
          <li>· 长文档与整库代码：看上下文窗口，Gemini 2.5 Pro（1M）与 Claude 系列（200K）更稳。</li>
          <li>· 推理与数学：选带「推理」标签的模型，推理 token 单独计费。</li>
          <li>· 境内合规与时延：通义千问、glm、豆包等境内节点模型，支持分组白名单限制。</li>
        </ul>
        <div class="mt-3 flex flex-wrap gap-2">
          <UiButton to="/pricing" size="sm" variant="outline">价格与倍率</UiButton>
          <UiButton to="/docs/quickstart" size="sm" variant="ghost">快速开始</UiButton>
        </div>
      </UiCard>
    </section>
  </div>
</template>