<script setup lang="ts">
/**
 * 管理后台 · 仪表盘
 * 接口：GET /v1/admin/stats、GET /v1/admin/orders（最近 5 条）
 */
definePageMeta({ layout: 'admin' })

const api = useApi()

interface Stats {
  revenue_today?: number
  requests_today?: number
  active_users?: number
  error_rate?: number
  trend?: { date: string; requests: number }[]
}

const stats = ref<Stats | null>(null)
const orders = ref<{ no: string; amount: number; status: string; user_email?: string }[]>([])
const loading = ref(true)

const cards = computed(() => [
  { label: '今日收入（元）', value: formatAmount((stats.value?.revenue_today ?? 0) / 1_000_000), tone: 'emerald' as const },
  { label: '今日请求', value: (stats.value?.requests_today ?? 0).toLocaleString('zh-CN'), tone: 'cyan' as const },
  { label: '活跃用户', value: (stats.value?.active_users ?? 0).toLocaleString('zh-CN'), tone: 'violet' as const },
  { label: '错误率', value: `${((stats.value?.error_rate ?? 0) * 100).toFixed(2)}%`, tone: 'amber' as const },
])

const trendPoints = computed(() => stats.value?.trend?.map(item => item.requests) ?? [0, 0, 0, 0, 0, 0, 0])
const trendLabels = computed(() => stats.value?.trend?.map(item => item.date.slice(5)) ?? ['D-6', 'D-5', 'D-4', 'D-3', 'D-2', 'D-1', '今天'])

onMounted(async () => {
  try {
    const [s, o] = await Promise.allSettled([
      api.get<Stats>('/v1/admin/stats'),
      api.get<{ data?: typeof orders.value }>('/v1/admin/orders', { page: 1, page_size: 5 }),
    ])
    if (s.status === 'fulfilled') stats.value = s.value
    if (o.status === 'fulfilled') orders.value = o.value.data ?? []
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <div>
    <header class="flex items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">管理仪表盘</h1>
        <p class="mt-1 text-xs text-text-2">数据来自 /v1/admin/stats；未接入时展示占位 0 值。</p>
      </div>
      <UiBadge tone="rose">root 操作需 step-up</UiBadge>
    </header>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <UiCard v-for="card in cards" :key="card.label" padding="md">
        <div class="flex items-center justify-between">
          <p class="text-xs text-text-3">{{ card.label }}</p>
          <UiBadge :tone="card.tone">24h</UiBadge>
        </div>
        <p class="mt-2 font-mono text-lg font-semibold tabular-nums text-text">{{ card.value }}</p>
      </UiCard>
    </div>

    <div class="mt-3 grid gap-3 lg:grid-cols-[minmax(0,1fr)_22rem]">
      <UiCard padding="md" title="近 7 天请求趋势" description="用于快速判断流量异常">
        <UiSkeleton v-if="loading" height="180px" rounded="base" />
        <TrendChart v-else :points="trendPoints" :labels="trendLabels" tone="cyan" unit=" 次" />
      </UiCard>

      <UiCard padding="md" title="待处理事项">
        <ul class="space-y-2 text-xs">
          <li class="flex items-center justify-between">
            <span class="text-text-2">待审核提现</span>
            <UiBadge tone="amber">0</UiBadge>
          </li>
          <li class="flex items-center justify-between">
            <span class="text-text-2">待开票申请</span>
            <UiBadge tone="amber">0</UiBadge>
          </li>
          <li class="flex items-center justify-between">
            <span class="text-text-2">渠道熔断</span>
            <UiBadge tone="emerald">0</UiBadge>
          </li>
          <li class="flex items-center justify-between">
            <span class="text-text-2">价格待生效变更</span>
            <UiBadge tone="neutral">0</UiBadge>
          </li>
        </ul>
        <div class="mt-3 flex flex-wrap gap-1.5">
          <UiButton to="/admin/channels" size="sm" variant="outline">渠道</UiButton>
          <UiButton to="/admin/pricing" size="sm" variant="outline">定价</UiButton>
          <UiButton to="/admin/settings" size="sm" variant="ghost">设置</UiButton>
        </div>
      </UiCard>
    </div>

    <section class="mt-3">
      <UiCard padding="md" title="最近订单">
        <UiTable
          :columns="[
            { key: 'no', title: '订单号' },
            { key: 'user_email', title: '用户' },
            { key: 'amount', title: '金额（元）', numeric: true },
            { key: 'status', title: '状态' },
          ]"
          :rows="orders as unknown as Record<string, unknown>[]"
          :loading="loading"
          empty-text="暂无订单"
          row-key="no"
          dense
        >
          <template #cell-no="{ row }">
            <code class="font-mono text-xs text-text-2">{{ row.no }}</code>
          </template>
          <template #cell-amount="{ row }">
            {{ formatAmount(Number(row.amount) / 1_000_000) }}
          </template>
          <template #cell-status="{ row }">
            <UiBadge :tone="row.status === 'paid' ? 'emerald' : 'amber'">{{ row.status ?? 'pending' }}</UiBadge>
          </template>
        </UiTable>
      </UiCard>
    </section>
  </div>
</template>