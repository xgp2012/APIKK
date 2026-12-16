<script setup lang="ts">
/**
 * 单模型落地页（Nitro ISR：swr 3600）
 *
 * SEO 要素（plan 13.2）：独立 title、含真实价格与上下文的描述、价格表、
 * 3 段代码示例（curl/node/python）、相关模型内链、2–4 条 FAQ、
 * Product + AggregateOffer + BreadcrumbList + FAQPage 结构化数据。
 */
const route = useRoute()
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)

const slug = String(route.params.slug ?? '')
const { models } = useCatalog()
const model = computed(() => models.value.find(m => m.slug === slug))

if (!model.value) {
  throw createError({ statusCode: 404, statusMessage: '模型不存在', fatal: true })
}

const current = model.value
const related = relatedModels(slug, 3)
const faq = modelFaq(current)
const samples = modelCodeSamples(current, siteUrl)
const contextLabel = formatContext(current.contextWindow)
const outLimit = current.maxOutput > 0 ? formatContext(current.maxOutput) : '—'

// 分组倍率、单价与更新时间一律取网关实时数据（GET /api/v1/site）；
// 目录快照只负责预渲染骨架，不用来编造价格。
const { facts, ready: factsReady, loading: factsLoading, failed: factsFailed, load: reloadFacts } = useSiteFacts()
const liveModel = computed(() => facts.value?.models.find(m => m.slug === slug) ?? null)
const updatedAt = computed(() => {
  const iso = facts.value?.pricing.updated_at
  return iso ? iso.slice(0, 10) : null
})

/** 分组价格行：真实分组 × 该模型的真实单价 */
const priceRows = computed(() => {
  const baseIn = liveModel.value?.price_input ?? null
  const baseOut = liveModel.value?.price_output ?? null
  return (facts.value?.groups ?? []).map(g => ({
    id: g.name,
    group: g.name,
    ratio: `×${g.ratio.toFixed(2)}`,
    input: baseIn === null ? '—' : formatAmount(yuanPerMillion(baseIn) * g.ratio),
    output: baseOut === null ? '—' : formatAmount(yuanPerMillion(baseOut) * g.ratio),
    cacheRead: '—',
    note: g.display_name,
  }))
})

useSeoMeta({
  title: `${current.name} API 价格与接入 - GateHub`,
  description: `${current.name}（${current.vendor}）API：上下文 ${contextLabel}、单次最大输出 ${outLimit}，输入 ${formatYuanPerMillion(current.priceInput)} 元/百万 tokens、输出 ${formatYuanPerMillion(current.priceOutput)} 元/百万 tokens。支持 ${current.capabilities.join('、')}，OpenAI 兼容，改 baseURL 即可调用。`,
  ogTitle: `${current.name} API · GateHub`,
  ogDescription: current.seoDesc,
  ogType: 'article',
  twitterCard: 'summary_large_image',
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}/models/${current.slug}` }],
  script: [
    jsonLdScript(modelProductLd(current, siteUrl)),
    jsonLdScript(faqPageLd(faq)),
    jsonLdScript(breadcrumbLd([
      { name: '首页', url: `${siteUrl}/` },
      { name: '模型目录', url: `${siteUrl}/models` },
      { name: current.name, url: `${siteUrl}/models/${current.slug}` },
    ])),
  ],
})

const tab = ref('overview')
const tabs = [
  { value: 'overview', label: '概览' },
  { value: 'code', label: '代码示例' },
  { value: 'faq', label: 'FAQ' },
]
</script>

<template>
  <div class="mx-auto w-full max-w-6xl px-4 py-10">
    <!-- 面包屑 -->
    <nav class="flex items-center gap-1.5 text-xs text-text-3" aria-label="面包屑">
      <NuxtLink to="/" class="hover:text-text-2">首页</NuxtLink>
      <span aria-hidden="true">/</span>
      <NuxtLink to="/models" class="hover:text-text-2">模型目录</NuxtLink>
      <span aria-hidden="true">/</span>
      <span class="text-text-2">{{ current.name }}</span>
    </nav>

    <!-- 头部 -->
    <header class="mt-5 flex flex-wrap items-start justify-between gap-4">
      <div class="min-w-0">
        <div class="flex items-center gap-2">
          <h1 class="text-2xl font-semibold tracking-tight text-text">{{ current.name }}</h1>
          <UiBadge :tone="current.tone">{{ current.vendor }}</UiBadge>
        </div>
        <p class="mt-2 max-w-2xl text-sm leading-relaxed text-text-2">{{ current.seoDesc }}</p>
        <div class="mt-3 flex flex-wrap gap-1.5">
          <UiBadge v-for="cap in current.capabilities" :key="cap" tone="neutral">{{ cap }}</UiBadge>
        </div>
      </div>
      <div class="flex gap-2">
        <UiButton to="/register" size="md">获取令牌</UiButton>
        <UiButton :href="`${siteUrl}/v1/chat/completions`" size="md" variant="outline">API 入口</UiButton>
      </div>
    </header>

    <!-- 关键参数 -->
    <dl class="mt-6 grid grid-cols-2 gap-px overflow-hidden rounded-[var(--radius)] border border-border bg-border lg:grid-cols-4">
      <div class="bg-surface px-4 py-3">
        <dt class="text-xs text-text-3">上下文窗口</dt>
        <dd class="mt-0.5 font-mono text-md font-semibold tabular-nums text-text">{{ contextLabel }}</dd>
      </div>
      <div class="bg-surface px-4 py-3">
        <dt class="text-xs text-text-3">单次最大输出</dt>
        <dd class="mt-0.5 font-mono text-md font-semibold tabular-nums text-text">{{ outLimit }}</dd>
      </div>
      <div class="bg-surface px-4 py-3">
        <dt class="text-xs text-text-3">输入价（元/百万）</dt>
        <dd class="mt-0.5 font-mono text-md font-semibold tabular-nums text-text">{{ formatYuanPerMillion(current.priceInput) }}</dd>
      </div>
      <div class="bg-surface px-4 py-3">
        <dt class="text-xs text-text-3">输出价（元/百万）</dt>
        <dd class="mt-0.5 font-mono text-md font-semibold tabular-nums text-text">{{ formatYuanPerMillion(current.priceOutput) }}</dd>
      </div>
    </dl>

    <div class="mt-8 grid gap-8 lg:grid-cols-[minmax(0,1fr)_18rem]">
      <!-- 主内容 -->
      <div class="min-w-0">
        <UiTabs v-model="tab" :items="tabs">
          <template #panel-overview>
            <section>
              <h2 class="text-md font-semibold text-text">价格表（按分组）</h2>
              <p class="mt-1 text-xs text-text-3">
                单位为「元 / 百万 tokens」。为便于横向对比，输出价统一按每百万 tokens 计。
                <span class="tabular-nums">价格更新时间：{{ updatedAt ?? '—' }}</span>
              </p>
              <div v-if="factsFailed" class="mt-3 border border-danger p-3">
                <p class="stencil text-danger">实时价格不可用</p>
                <p class="mt-1 text-xs leading-relaxed text-text-2">
                  分组倍率与单价来自 <code class="font-mono text-text">GET /api/v1/site</code>，本次请求失败；此处不展示缓存价格。
                </p>
                <UiButton class="mt-2" size="sm" variant="outline" @click="reloadFacts(true)">重试</UiButton>
              </div>
              <div v-else-if="factsLoading" class="mt-3 space-y-2">
                <div v-for="i in 4" :key="i" class="skeleton-block h-10" />
              </div>
              <div v-else-if="factsReady" class="mt-3">
                <UiTable
                  :columns="[
                    { key: 'group', title: '分组' },
                    { key: 'ratio', title: '倍率', numeric: true },
                    { key: 'input', title: '输入', numeric: true },
                    { key: 'output', title: '输出', numeric: true },
                    { key: 'cacheRead', title: '缓存读', numeric: true, hideOnMobile: true },
                  ]"
                  :rows="priceRows"
                  row-key="id"
                >
                  <template #cell-group="{ row }">
                    <div class="flex items-center gap-2">
                      <UiBadge :tone="row.group === 'free' ? 'amber' : row.group === 'svip' ? 'emerald' : row.group === 'vip' ? 'violet' : 'cyan'">
                        {{ row.group }}
                      </UiBadge>
                      <span class="hidden text-[11px] text-text-3 md:inline">{{ row.note }}</span>
                    </div>
                  </template>
                </UiTable>
              </div>
              <p v-else class="mt-3 text-sm text-text-3">—</p>

              <h2 class="mt-8 text-md font-semibold text-text">适用场景</h2>
              <ul class="mt-2 grid gap-1.5 text-sm leading-relaxed text-text-2 sm:grid-cols-2">
                <li v-for="useCase in current.useCases" :key="useCase" class="flex items-start gap-2">
                  <span class="mt-1.5 size-1.5 shrink-0 bg-ink" aria-hidden="true" />
                  {{ useCase }}
                </li>
              </ul>

              <h2 class="mt-8 text-md font-semibold text-text">计费说明</h2>
              <p class="mt-2 text-sm leading-relaxed text-text-2">
                扣费 =（输入 tokens × 输入单价 + 输出 tokens × 输出单价）÷ 1000 × 分组倍率。
                提示缓存命中部分按缓存读价计（约为输入价 50%）。请求进入时按预估用量预扣，响应后按真实
                usage 结算并退还差额；上游 5xx 与客户端 4xx 默认不计费。
                详见 <NuxtLink to="/pricing" class="text-primary underline underline-offset-2">价格与计费</NuxtLink>。
              </p>
            </section>
          </template>

          <template #panel-code>
            <section>
              <h2 class="text-md font-semibold text-text">代码示例</h2>
              <p class="mt-1 text-xs text-text-3">
                把 baseURL 指向 <code class="font-mono text-text-2">{{ siteUrl }}/v1</code>，
                model 填 <code class="font-mono text-text-2">{{ current.slug }}</code>，
                令牌从环境变量读取（切勿硬编码到前端）。
              </p>
              <div class="mt-3">
                <UiCodeBlock :snippets="samples" />
              </div>
              <p class="mt-2 text-[11px] text-text-3">
                流式输出请设置 <code class="font-mono">"stream": true</code>，服务端逐块 flush，不攒批；
                Anthropic 原生协议可走 <code class="font-mono">/v1/messages</code>，Gemini 原生协议走
                <code class="font-mono">/v1beta/models/{model}:generateContent</code>。
              </p>
            </section>
          </template>

          <template #panel-faq>
            <section class="max-w-2xl">
              <h2 class="text-md font-semibold text-text">常见问题</h2>
              <div class="mt-3 divide-y divide-border border-y border-border">
                <details v-for="item in faq" :key="item.q" class="group py-3">
                  <summary class="flex cursor-pointer list-none items-center justify-between gap-3 text-sm font-medium text-text">
                    {{ item.q }}
                    <svg viewBox="0 0 24 24" fill="none" class="size-4 shrink-0 text-text-3 transition-transform duration-150 group-open:rotate-45" aria-hidden="true">
                      <path d="M12 5v14M5 12h14" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
                    </svg>
                  </summary>
                  <p class="mt-2 text-sm leading-relaxed text-text-2">{{ item.a }}</p>
                </details>
              </div>
            </section>
          </template>
        </UiTabs>
      </div>

      <!-- 侧栏 -->
      <aside class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">模型标识</h2>
          <div class="mt-2 flex items-center justify-between gap-2 rounded-[var(--radius-sm)] border border-border bg-surface-2 px-2 py-1.5">
            <code class="truncate font-mono text-xs text-text">{{ current.slug }}</code>
            <UiCopyButton :text="current.slug" />
          </div>
          <p class="mt-2 text-[11px] leading-relaxed text-text-3">
            请求体中的 model 字段使用该标识；别名与参数改写由后台配置，变更不影响调用方。
          </p>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">相关模型</h2>
          <ul class="mt-2 space-y-1">
            <li v-for="item in related" :key="item.slug">
              <NuxtLink
                :to="`/models/${item.slug}`"
                class="flex items-center justify-between gap-2 rounded-[var(--radius-sm)] px-2 py-1.5 text-xs transition-colors hover:bg-surface-2"
              >
                <span class="min-w-0">
                  <span class="block truncate font-medium text-text">{{ item.name }}</span>
                  <span class="block truncate text-text-3">{{ item.vendor }} · {{ formatContext(item.contextWindow) }}</span>
                </span>
                <span class="shrink-0 font-mono tabular-nums text-text-2">{{ formatYuanPerMillion(item.priceOutput) }}</span>
              </NuxtLink>
            </li>
          </ul>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">接入文档</h2>
          <ul class="mt-2 space-y-1 text-xs text-text-2">
            <li><NuxtLink to="/docs/quickstart" class="hover:text-text">快速开始</NuxtLink></li>
            <li><NuxtLink to="/docs/sdk" class="hover:text-text">SDK 对接</NuxtLink></li>
            <li><NuxtLink to="/docs/errors" class="hover:text-text">错误码对照</NuxtLink></li>
            <li><NuxtLink to="/docs/billing" class="hover:text-text">计费规则</NuxtLink></li>
          </ul>
        </UiCard>
      </aside>
    </div>
  </div>
</template>