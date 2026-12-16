<script setup lang="ts">
/**
 * 营销首页（prerender）
 *
 * 版式：规格牌（全宽墨条）→ 主张 + 终端样例 → 规格条（四格工程图）
 *       → 核心能力（整块分格面板）→ 模型覆盖 → 价格速览 → FAQ → CTA
 * 结构化数据：SoftwareApplication + WebSite + Organization + FAQPage（plan 13.2）
 */
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)
const { models } = await useCatalog()

const preview = computed(() => models.value.slice(0, 6))
const lowest = computed(() => lowestOutputPrice())

const valueProps = [
  {
    title: '一个令牌，全部模型',
    body: 'OpenAI、Anthropic、Gemini 与国内主流模型共用一套 /v1 接口与一把令牌，切换模型只改一个字符串。',
  },
  {
    title: '预扣 + 结算，不超支',
    body: '请求进入即预扣，结束按真实 usage 结算并退还差额；上游 5xx 与客户端 4xx 默认不计费。',
  },
  {
    title: '渠道容错，失败重试',
    body: '上游未写出字节前自动切换渠道重试，熔断与并发信号量兜住突发流量，SSE 逐块下发不攒批。',
  },
]

/** 规格条：只放可验证的事实，不放形容词 */
const specs = computed(() => [
  { label: '模型', value: String(models.value.length), unit: '个在线' },
  { label: '最低输出价', value: formatYuanPerMillion(lowest.value), unit: '元 / 百万 tokens' },
  { label: '计费粒度', value: '1', unit: '微元 = 0.000001 元' },
  { label: '流式', value: 'SSE', unit: '逐块下发，不攒批' },
])

const faq = HOME_FAQ

/* ---------------- SEO ---------------- */
useSeoMeta({
  title: 'GateHub · OpenAI 兼容的多模型 AI API 网关',
  description:
    'GateHub 用一个令牌统一接入 OpenAI、Anthropic、Gemini 与国内主流模型：按量计费、预扣结算、渠道容错、用量看板，OpenAI SDK 零改造直接跑。',
  ogTitle: 'GateHub · 多模型 AI API 网关',
  ogDescription: '统一令牌、按量计费、渠道容错。OpenAI SDK 改 baseURL 即可接入。',
  ogType: 'website',
  twitterCard: 'summary_large_image',
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}/` }],
  script: [
    jsonLdScript(
      softwareAppLd(siteUrl, lowest.value),
    ),
    jsonLdScript(faqPageLd(faq)),
    jsonLdScript(breadcrumbLd([{ name: '首页', url: `${siteUrl}/` }])),
    jsonLdScript({
      '@context': 'https://schema.org',
      '@type': 'WebSite',
      name: 'GateHub',
      url: siteUrl,
      potentialAction: {
        '@type': 'SearchAction',
        target: { '@type': 'EntryPoint', urlTemplate: `${siteUrl}/models?q={search_term_string}` },
        'query-input': 'required name=search_term_string',
      },
    }),
  ],
})
</script>

<template>
  <div>
    <!-- Hero：规格牌 → 主张 + 终端样例 → 规格条 -->
    <section class="border-b border-ink">
      <div class="bg-ink text-paper">
        <div class="mx-auto flex w-full max-w-6xl flex-wrap items-center gap-x-6 gap-y-1 px-4 py-2">
          <span class="stencil">GateHub / 多模型 API 网关</span>
          <span class="stencil text-paper/50">OpenAI · Anthropic · Gemini · 国内模型</span>
          <span class="stencil ml-auto text-paper/50">v1.0 · 单二进制部署</span>
        </div>
      </div>

      <div class="mx-auto grid w-full max-w-6xl gap-10 px-4 py-14 lg:grid-cols-[1.1fr_0.9fr] lg:items-start lg:py-16">
        <div>
          <h1 class="text-[clamp(34px,5vw,56px)] font-semibold leading-[1.05] tracking-[-0.03em] text-text">
            一个令牌<br>调用所有主流大模型
          </h1>
          <p class="mt-5 max-w-xl text-md leading-relaxed text-text-2">
            OpenAI、Anthropic、Gemini 与国内模型收敛到同一套
            <code class="border border-border-soft bg-surface-2 px-1.5 py-0.5 font-mono text-[13px] text-text">/v1</code>
            接口。改一行 baseURL 就能跑，账单、限流、重试、用量都在一处。
          </p>
          <div class="mt-7 flex flex-wrap items-center gap-2.5">
            <UiButton to="/register" size="lg">免费注册 · 领 5 元额度</UiButton>
            <UiButton to="/docs/quickstart" size="lg" variant="outline">查看快速开始</UiButton>
          </div>
        </div>

        <!-- 终端面板：真实请求形态，黑底铭牌 -->
        <div class="border border-ink bg-[#0a0a0a]">
          <div class="flex items-center justify-between gap-3 border-b border-white/15 px-3 py-2">
            <span class="stencil text-white/50">请求</span>
            <span class="stencil text-white/40">POST /v1/chat/completions</span>
          </div>
          <pre class="overflow-x-auto px-3 py-3 font-mono text-[11.5px] leading-[1.85] text-white/75"><code><span class="text-white/40"># 只改这一行</span>
from openai import OpenAI

client = OpenAI(
    base_url=<span class="text-white">"{{ siteUrl }}/v1"</span>,
    api_key=<span class="text-white">"gh-…"</span>,
)

resp = client.chat.completions.create(
    model=<span class="text-white">"gpt-4o-mini"</span>,
    messages=[{"role": "user", "content": "hi"}],
)</code></pre>
          <div class="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-white/15 px-3 py-2">
            <span class="stencil text-white">200 OK</span>
            <span class="stencil text-white/50">x-gatehub-channel: openai-primary</span>
            <span class="stencil ml-auto text-white/50">usage: 136 tokens</span>
          </div>
        </div>
      </div>

      <!-- 规格条：靠 1px 灰线拼出的工程图表格，无外框 -->
      <div class="border-t border-ink">
        <dl class="mx-auto grid w-full max-w-6xl grid-cols-2 gap-px bg-border-soft lg:grid-cols-4">
          <div v-for="spec in specs" :key="spec.label" class="bg-bg px-4 py-4">
            <dt class="stencil text-text-3">{{ spec.label }}</dt>
            <dd class="mt-1.5 flex items-baseline gap-1.5">
              <span class="text-xl font-semibold tabular-nums tracking-tight text-text">{{ spec.value }}</span>
              <span class="text-[11px] text-text-3">{{ spec.unit }}</span>
            </dd>
          </div>
        </dl>
      </div>
    </section>

    <!-- 核心能力：一整块分格面板，靠 1px 墨线切分 -->
    <section id="product" class="mx-auto w-full max-w-6xl scroll-mt-20 px-4 py-14">
      <div class="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2 class="text-xl font-semibold text-text">为生产环境设计的接入层</h2>
          <p class="mt-1.5 max-w-2xl text-sm text-text-2">
            不改变模型能力，只把「怎么调、怎么算钱、怎么兜底」这三件事做扎实。
          </p>
        </div>
        <span class="stencil text-text-3">3 / 3 已实现</span>
      </div>

      <div class="ruled-grid mt-6 md:grid-cols-3">
        <div v-for="item in valueProps" :key="item.title" class="p-5">
          <span class="block size-2.5 bg-ink" aria-hidden="true" />
          <h3 class="mt-3 text-sm font-semibold text-text">{{ item.title }}</h3>
          <p class="mt-2 text-sm leading-relaxed text-text-2">{{ item.body }}</p>
        </div>
      </div>
    </section>

    <!-- 模型覆盖 -->
    <section class="mx-auto w-full max-w-6xl border-t border-border-soft px-4 py-12">
      <div class="flex items-end justify-between gap-4">
        <div>
          <h2 class="text-xl font-semibold text-text">模型覆盖</h2>
          <p class="mt-1.5 text-sm text-text-2">
            共 {{ models.length }} 个模型，价格均以「元 / 百万 tokens（default 分组）」展示。
          </p>
        </div>
        <UiButton to="/models" size="sm" variant="outline">查看全部</UiButton>
      </div>

      <div class="mt-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
        <NuxtLink
          v-for="model in preview"
          :key="model.slug"
          :to="`/models/${model.slug}`"
          class="rounded-[var(--radius)] border border-border bg-surface p-4 transition-colors duration-150 hover:bg-surface-2"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0">
              <p class="truncate text-sm font-medium text-text">{{ model.name }}</p>
              <p class="mt-0.5 text-xs text-text-3">{{ model.vendor }}</p>
            </div>
            <UiBadge tone="neutral">{{ formatContext(model.contextWindow) }}</UiBadge>
          </div>
          <p class="mt-2 line-clamp-2 text-xs leading-relaxed text-text-2">{{ model.tagline }}</p>
          <p class="mt-3 flex items-baseline gap-1 text-xs text-text-3">
            输入
            <span class="font-mono tabular-nums text-text">{{ formatYuanPerMillion(model.priceInput) }}</span>
            / 输出
            <span class="font-mono tabular-nums text-text">{{ formatYuanPerMillion(model.priceOutput) }}</span>
            元
          </p>
        </NuxtLink>
      </div>
    </section>

    <!-- 价格速览 -->
    <section class="mx-auto w-full max-w-6xl border-t border-border-soft px-4 py-12">
      <div class="flex items-end justify-between gap-4">
        <div>
          <h2 class="text-xl font-semibold text-text">价格速览</h2>
          <p class="mt-1.5 text-sm text-text-2">
            分组倍率：default 1.00 / vip 0.85 / svip 0.75 / free 1.00（3 rpm）。
            <span class="tabular-nums">价格更新时间：{{ PRICING_UPDATED_AT }}</span>
          </p>
        </div>
        <UiButton to="/pricing" size="sm" variant="outline">完整价格表</UiButton>
      </div>

      <div class="mt-6">
        <UiTable
          :columns="[
            { key: 'name', title: '模型' },
            { key: 'vendor', title: '厂商', hideOnMobile: true },
            { key: 'context', title: '上下文', numeric: true },
            { key: 'input', title: '输入（元/百万）', numeric: true },
            { key: 'output', title: '输出（元/百万）', numeric: true },
          ]"
          :rows="models.map(m => ({ id: m.slug, name: m.name, vendor: m.vendor, context: formatContext(m.contextWindow), input: formatYuanPerMillion(m.priceInput), output: formatYuanPerMillion(m.priceOutput) }))"
        >
          <template #cell-name="{ row }">
            <NuxtLink :to="`/models/${row.id}`" class="font-medium text-text underline decoration-border-soft underline-offset-4 hover:decoration-solid">
              {{ row.name }}
            </NuxtLink>
          </template>
        </UiTable>
      </div>
    </section>

    <!-- FAQ -->
    <section class="mx-auto w-full max-w-3xl px-4 py-12">
      <h2 class="text-xl font-semibold text-text">常见问题</h2>
      <div class="mt-4 border-y border-ink">
        <details v-for="item in faq" :key="item.q" class="group border-b border-border-soft py-3 last:border-b-0">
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

    <!-- CTA：不对称的规格单，不做居中大圆角卡 -->
    <section class="mx-auto w-full max-w-6xl px-4 pb-16">
      <div class="flex flex-col gap-6 border-2 border-ink px-6 py-8 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <p class="stencil text-text-3">接入 / 五分钟</p>
          <h2 class="mt-2 text-xl font-semibold text-text">五分钟接入，按量付费</h2>
          <p class="mt-2 max-w-lg text-sm leading-relaxed text-text-2">
            注册即得首日 5 元体验额度，无需绑定支付方式。超量后再充值，未使用额度支持退款。
          </p>
        </div>
        <div class="flex shrink-0 flex-wrap items-center gap-2.5">
          <UiButton to="/register" size="lg">创建账号</UiButton>
          <UiButton to="/models" size="lg" variant="outline">先看模型价格</UiButton>
        </div>
      </div>
    </section>
  </div>
</template>