<script setup lang="ts">
/**
 * 价格页（prerender；static 形态下随构建快照更新）
 * 内容：分组倍率表 → 分组价格表 → 计费公式 → 计费规则 → FAQ
 */
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)
const { models } = await useCatalog()

const group = ref('default')

const groupOptions = GROUP_RATIOS.map(g => ({
  value: g.name,
  label: `${g.name}（×${g.ratio}）`,
}))

/** 主表：所选分组的单价 */
const rows = computed(() =>
  models.value.map(m => ({
    id: m.slug,
    name: m.name,
    vendor: m.vendor,
    context: formatContext(m.contextWindow),
    input: formatAmount(groupedPrice(m.priceInput, group.value)),
    output: formatAmount(groupedPrice(m.priceOutput, group.value)),
    cacheRead: m.priceCacheRead ? formatAmount(groupedPrice(m.priceCacheRead, group.value)) : '—',
  })),
)

/** 对比表：三档分组同一模型的输出价 */
const compareRows = computed(() =>
  models.value.map(m => ({
    id: m.slug,
    name: m.name,
    default: formatAmount(groupedPrice(m.priceOutput, 'default')),
    vip: formatAmount(groupedPrice(m.priceOutput, 'vip')),
    svip: formatAmount(groupedPrice(m.priceOutput, 'svip')),
  })),
)

const faq = PRICING_FAQ

useSeoMeta({
  title: '价格 · GateHub 多模型 API 计费说明',
  description: `GateHub 按量计费，无月费无最低消费。${PRICING_UPDATED_AT} 价格：输入最低 ${formatYuanPerMillion(lowestOutputPrice())} 元/百万 tokens 起，分组倍率 default 1.00 / vip 0.85 / svip 0.75，预扣后按真实 usage 结算。`,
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
        上游 5xx 与客户端 4xx 默认不计费。本文档口径与后端计费实现（plan 7.2）一致。
      </p>
      <p class="mt-2 text-xs text-text-3">
        价格更新时间：<span class="font-mono tabular-nums text-text-2">{{ PRICING_UPDATED_AT }}</span>
        · 数据来源：模型目录快照（运行时由 API 覆盖）
      </p>
    </header>

    <!-- 分组倍率 -->
    <section id="groups" class="mt-10 scroll-mt-20">
      <h2 class="text-md font-semibold text-text">分组与倍率</h2>
      <p class="mt-1 text-xs text-text-2">
        分组由后台人工调整，不自动升降级；倍率只影响价格，不改变模型能力与上下文长度。
      </p>
      <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <UiCard v-for="item in GROUP_RATIOS" :key="item.name" padding="md">
          <div class="flex items-center justify-between">
            <UiBadge :tone="item.tone">{{ item.name }}</UiBadge>
            <span class="font-mono text-sm font-semibold tabular-nums text-text">×{{ item.ratio.toFixed(2) }}</span>
          </div>
          <p class="mt-2 text-xs leading-relaxed text-text-2">{{ item.note }}</p>
          <p class="mt-1.5 text-[11px] text-text-3">限速 <span class="font-mono tabular-nums">{{ item.rpm }}</span> rpm</p>
        </UiCard>
      </div>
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
        <UiTable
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
            <NuxtLink :to="`/models/${row.id}`" class="font-medium text-text hover:text-primary">{{ row.name }}</NuxtLink>
          </template>
        </UiTable>
      </div>
      <p class="mt-2 text-[11px] text-text-3">
        缓存读价仅在模型支持提示缓存时有意义（约为输入价的 50%）。阶梯价（mode=tiered）按当月累计 token 选档，规则见模型详情页。
      </p>
    </section>

    <!-- 分组对比 -->
    <section class="mt-10">
      <h2 class="text-md font-semibold text-text">输出价对比（按分组）</h2>
      <p class="mt-1 text-xs text-text-2">同一模型在 default / vip / svip 三档分组下的输出单价。</p>
      <div class="mt-4">
        <UiTable
          :columns="[
            { key: 'name', title: '模型' },
            { key: 'default', title: 'default ×1.00', numeric: true },
            { key: 'vip', title: 'vip ×0.85', numeric: true },
            { key: 'svip', title: 'svip ×0.75', numeric: true },
          ]"
          :rows="compareRows"
          dense
        />
      </div>
    </section>

    <!-- 计费公式 -->
    <section class="mt-10">
      <h2 class="text-md font-semibold text-text">计费公式</h2>
      <p class="mt-1 text-xs text-text-2">
        内部金额单位为微元（1 元 = 1,000,000 微元），结算结果向上取整到 0.0001 元。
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