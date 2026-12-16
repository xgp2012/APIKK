<script setup lang="ts">
/**
 * 价格页（prerender 骨架 + 运行时真实数据）
 *
 * 数据纪律：单价、分组倍率、限速、价格更新时间全部来自 `GET /api/v1/site`；
 * 加载中显示「—」，失败显示「实时数据不可用」，不读任何前端价格常量。
 */
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)
const { facts, ready, loading, failed, load } = useSiteFacts()

const group = ref('default')

/** 分组下拉：真实分组 */
const groupOptions = computed(() =>
  (facts.value?.groups ?? []).map(g => ({
    value: g.name,
    label: `${g.name}（×${g.ratio.toFixed(2)}）`,
  })),
)

/** 当前分组倍率；未知分组返回 null（展示「—」而不是按 1.0 猜） */
const ratio = computed(() => {
  const hit = (facts.value?.groups ?? []).find(g => g.name === group.value)
  return hit ? hit.ratio : null
})

/** 当前分组的单价行（基础价 × 该分组倍率） */
const rows = computed(() => {
  const r = ratio.value
  return (facts.value?.models ?? []).map(m => ({
    id: m.slug,
    name: m.name,
    vendor: m.vendor,
    context: m.context_len ? formatContext(m.context_len) : '—',
    input:
      m.price_input === null || r === null
        ? '—'
        : formatAmount(yuanPerMillion(m.price_input) * r),
    output:
      m.price_output === null || r === null
        ? '—'
        : formatAmount(yuanPerMillion(m.price_output) * r),
    cacheRead: '—', // /api/v1/site 只给输入/输出价，缓存读价不在此表展示
  }))
})

/** 输出价对比：列由真实分组生成（默认 default / vip / svip，取存在的） */
const compareGroups = computed(() => {
  const names = (facts.value?.groups ?? []).map(g => g.name)
  const wanted = ['default', 'vip', 'svip'].filter(n => names.includes(n))
  return wanted.length > 0 ? wanted : names
})

const compareColumns = computed(() => {
  const byName = new Map((facts.value?.groups ?? []).map(g => [g.name, g]))
  return [
    { key: 'name', title: '模型' },
    ...compareGroups.value.map(n => ({
      key: n,
      title: `${n} ×${(byName.get(n)?.ratio ?? 0).toFixed(2)}`,
      numeric: true,
    })),
  ]
})

const compareRows = computed(() =>
  (facts.value?.models ?? []).map((m) => {
    const row: Record<string, string> = { id: m.slug, name: m.name }
    const byName = new Map((facts.value?.groups ?? []).map(g => [g.name, g]))
    for (const n of compareGroups.value) {
      const r = byName.get(n)?.ratio ?? null
      row[n] =
        m.price_output === null || r === null
          ? '—'
          : formatAmount(yuanPerMillion(m.price_output) * r)
    }
    return row
  }),
)

const updatedAt = computed(() => {
  const iso = facts.value?.pricing.updated_at
  return iso ? iso.slice(0, 10) : null
})

const faq = PRICING_FAQ

useSeoMeta({
  title: '价格 · GateHub 多模型 API 计费说明',
  description:
    'GateHub 按量计费，无月费无最低消费。单价、分组倍率与限速实时取自网关，预扣后按真实 usage 结算，上游 5xx 与客户端 4xx 默认不计费。',
  ogTitle: 'GateHub 价格与计费公式',
  ogDescription: '分组倍率、单价表、计费公式与失败不退费规则一页看完。',
  ogType: 'website',
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}/pricing` }],
  script: [
    jsonLdScript(faqPageLd(faq)),
    jsonLdScript(breadcrumbLd([
      { name: '首页', url: `${siteUrl}/` },
      { name: '价格', url: `${siteUrl}/pricing` },
    ])),
  ],
})
</script>

<template>
  <div class="mx-auto w-full max-w-6xl px-4 py-12">
    <header class="max-w-3xl">
      <UiBadge tone="primary">按量计费 · 无月费</UiBadge>
      <h1 class="mt-3 text-2xl font-semibold tracking-tight text-text">价格与计费</h1>
      <p class="mt-2 text-sm leading-relaxed text-text-2">
        单价以「元 / 百万 tokens」展示；实际扣费 = 单价 × 分组倍率。请求进入时预扣、结束后结算并退还差额，
        上游 5xx 与客户端 4xx 默认不计费。口径与后端计费实现（plan 7.2）一致。
      </p>
      <p class="mt-2 text-xs text-text-3">
        价格更新时间：
        <span class="font-mono tabular-nums text-text-2">{{ updatedAt ?? '—' }}</span>
        · 数据来源：<code class="font-mono text-[11px] text-text">GET /api/v1/site</code>
      </p>
    </header>

    <!-- 失败提示：不展示任何缓存价格 -->
    <div
      v-if="failed"
      class="mt-6 flex flex-col gap-3 border border-danger p-4 sm:flex-row sm:items-center sm:justify-between"
    >
      <div>
        <p class="stencil text-danger">实时数据不可用</p>
        <p class="mt-1.5 text-sm leading-relaxed text-text-2">
          价格与分组倍率来自
          <code class="font-mono text-xs text-text">GET /api/v1/site</code>，本次请求失败。为避免误导，此处不展示任何缓存值或默认倍率。
        </p>
      </div>
      <UiButton size="sm" variant="outline" @click="load(true)">重试</UiButton>
    </div>

    <!-- 分组与倍率 -->
    <section id="groups" class="mt-10 scroll-mt-20">
      <h2 class="text-md font-semibold text-text">分组与倍率</h2>
      <p class="mt-1 text-xs text-text-2">
        分组由后台人工调整，不自动升降级；倍率只影响价格，不改变模型能力与上下文长度。
      </p>

      <div v-if="loading" class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <div v-for="i in 4" :key="i" class="skeleton-block h-[104px]" />
      </div>

      <div v-else-if="ready && (facts?.groups.length ?? 0) > 0" class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <UiCard v-for="item in facts?.groups" :key="item.name" padding="md">
          <div class="flex items-center justify-between">
            <UiBadge tone="neutral">{{ item.name }}</UiBadge>
            <span class="font-mono text-sm font-semibold tabular-nums text-text">×{{ item.ratio.toFixed(2) }}</span>
          </div>
          <p class="mt-2 text-xs leading-relaxed text-text-2">{{ item.display_name }}</p>
          <p class="mt-1.5 text-[11px] text-text-3">
            限速 <span class="font-mono tabular-nums">{{ item.rpm_limit }}</span> rpm
          </p>
        </UiCard>
      </div>

      <p v-else-if="!failed" class="mt-4 text-sm text-text-3">—</p>
    </section>

    <!-- 分组价格表 -->
    <section class="mt-10">
      <div class="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2 class="text-md font-semibold text-text">分组价格表</h2>
          <p class="mt-1 text-xs text-text-2">选择分组查看对应单价，右侧列在移动端自动隐藏。</p>
        </div>
        <UiSelect
          v-model="group"
          :options="groupOptions"
          size="sm"
          placeholder="选择分组"
          prefix="分组"
          class="w-56"
        />
      </div>

      <div class="mt-4">
        <div v-if="loading" class="space-y-2">
          <div v-for="i in 6" :key="i" class="skeleton-block h-10" />
        </div>
        <UiTable
          v-else-if="ready"
          :columns="[
            { key: 'name', title: '模型' },
            { key: 'vendor', title: '厂商', hideOnMobile: true },
            { key: 'context', title: '上下文', numeric: true, hideOnMobile: true },
            { key: 'input', title: '输入（元/百万）', numeric: true },
            { key: 'output', title: '输出（元/百万）', numeric: true },
            { key: 'cacheRead', title: '缓存读', numeric: true, hideOnMobile: true },
          ]"
          :rows="rows"
        >
          <template #cell-name="{ row }">
            <NuxtLink :to="`/models/${row.id}`" class="font-medium text-text hover:underline">{{ row.name }}</NuxtLink>
          </template>
        </UiTable>
        <p v-else class="text-sm text-text-3">—</p>
      </div>
      <p class="mt-2 text-[11px] text-text-3">
        缓存读价仅在模型支持提示缓存时有意义（约为输入价的 50%），明细见模型详情页。
      </p>
    </section>

    <!-- 分组对比 -->
    <section class="mt-10">
      <h2 class="text-md font-semibold text-text">输出价对比（按分组）</h2>
      <p class="mt-1 text-xs text-text-2">同一模型在不同分组下的输出单价，列标题中的倍率取自实时分组数据。</p>
      <div class="mt-4">
        <div v-if="loading" class="space-y-2">
          <div v-for="i in 6" :key="i" class="skeleton-block h-10" />
        </div>
        <UiTable v-else-if="ready" :columns="compareColumns" :rows="compareRows" dense />
        <p v-else class="text-sm text-text-3">—</p>
      </div>
    </section>

    <!-- 计费公式 -->
    <section class="mt-10">
      <h2 class="text-md font-semibold text-text">计费公式</h2>
      <p class="mt-1 text-xs text-text-2">
        内部金额单位为微元（1 元 = {{ facts ? facts.micro_per_yuan.toLocaleString('en-US') : '1,000,000' }} 微元），结算结果向上取整到 0.0001 元。
      </p>
      <div class="mt-4">
        <UiCodeBlock :code="BILLING_FORMULA" lang="text" filename="billing.formula" />
      </div>
    </section>

    <!-- 计费规则 -->
    <section class="mt-10">
      <h2 class="text-md font-semibold text-text">计费规则要点</h2>
      <div class="mt-4 grid gap-3 md:grid-cols-2">
        <UiCard v-for="rule in BILLING_RULES" :key="rule.title" padding="md">
          <h3 class="text-sm font-medium text-text">{{ rule.title }}</h3>
          <p class="mt-1.5 text-xs leading-relaxed text-text-2">{{ rule.body }}</p>
        </UiCard>
      </div>
    </section>

    <!-- FAQ -->
    <section class="mt-10 max-w-3xl">
      <h2 class="text-md font-semibold text-text">定价常见问题</h2>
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

    <div class="mt-10 flex flex-wrap gap-2.5">
      <UiButton to="/register" size="lg">注册并充值</UiButton>
      <UiButton to="/models" size="lg" variant="outline">按模型查看价格</UiButton>
      <UiButton to="/docs/billing" size="lg" variant="ghost">计费文档</UiButton>
    </div>
  </div>
</template>