<script setup lang="ts">
/**
 * 控制台 · 仪表盘
 * 接口：GET /user/dashboard（internal/httpapi/user_handlers.go handleDashboard）
 *
 * 后端返回结构：
 *   { user, group, balance_micro, consumed_micro, balance_yuan,
 *     today: { requests, prompt_tokens, completion_tokens, total_tokens, cost_micro, errors },
 *     today_from, hourly: UsageSummary[], recent_orders: Order[], orders_total,
 *     micro_per_yuan, server_time_utc }
 *
 * SSR：控制台为登录后页面，已在 routeRules 里设为 ssr:false；
 * 数据一律在 onMounted 后请求，构建期（预渲染）不会发出任何后端调用。
 */
import type { DashboardResponse, UsageSummary } from '~/utils/api-types'
import { formatCount, formatMicro } from '~/utils/money'

definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()

const loading = ref(true)
const errorText = ref('')
const data = ref<DashboardResponse | null>(null)

/** 今日汇总（后端 usage/summary 同款结构） */
const today = computed<UsageSummary | null>(() => data.value?.today ?? null)

const cards = computed(() => [
  {
    label: '今日请求',
    value: today.value ? formatCount(today.value.requests) : '—',
    unit: '次',
    tone: 'cyan' as const,
    hint: today.value ? `其中失败 ${formatCount(today.value.errors)} 次` : '等待后端返回',
  },
  {
    label: '今日 token',
    value: today.value ? formatCount(today.value.total_tokens) : '—',
    unit: 'tokens',
    tone: 'violet' as const,
    hint: today.value
      ? `输入 ${formatCount(today.value.prompt_tokens)} / 输出 ${formatCount(today.value.completion_tokens)}`
      : '等待后端返回',
  },
  {
    label: '今日费用',
    value: today.value ? formatMicro(today.value.cost_micro) : '—',
    unit: '元',
    tone: 'emerald' as const,
    hint: '按分组倍率折算后的实际扣费（微元记账）',
  },
])

interface TrendPoint {
  label: string
  requests: number
  tokens: number
}

/**
 * 把后端「按小时聚合」折成近 7 天按天曲线。
 * 后端 hourly 只给聚合值、不带时间戳（索引即时间序，最后一个桶 = 当前小时），
 * 因此这里从 server_time_utc 起向前推，按浏览器本地日期归并。
 */
function buildDailyTrend(hourly: UsageSummary[] | null | undefined, serverTimeUtc?: string): TrendPoint[] {
  if (!hourly?.length) return []
  const end = serverTimeUtc ? new Date(serverTimeUtc) : new Date()
  if (Number.isNaN(end.getTime())) return []
  const endHour = new Date(end.getTime())
  endHour.setMinutes(0, 0, 0)

  const buckets = new Map<string, TrendPoint>()
  hourly.forEach((point, index) => {
    const hoursAgo = hourly.length - 1 - index
    const at = new Date(endHour.getTime() - hoursAgo * 3_600_000)
    const key = `${at.getFullYear()}-${at.getMonth() + 1}-${at.getDate()}`
    const label = `${String(at.getMonth() + 1).padStart(2, '0')}-${String(at.getDate()).padStart(2, '0')}`
    const current = buckets.get(key) ?? { label, requests: 0, tokens: 0 }
    current.requests += Number(point.requests ?? 0)
    current.tokens += Number(point.total_tokens ?? 0)
    buckets.set(key, current)
  })

  return [...buckets.values()].slice(-7)
}

const trend = computed(() => buildDailyTrend(data.value?.hourly, data.value?.server_time_utc))
const trendLabels = computed(() => (trend.value.length ? trend.value.map(p => p.label) : ['D-6', 'D-5', 'D-4', 'D-3', 'D-2', 'D-1', '今天']))
const trendRequests = computed(() => (trend.value.length ? trend.value.map(p => p.requests) : [0, 0, 0, 0, 0, 0, 0]))
const trendTokens = computed(() => (trend.value.length ? trend.value.map(p => p.tokens) : [0, 0, 0, 0, 0, 0, 0]))

const recentOrders = computed(() => data.value?.recent_orders ?? [])

const orderTone = (status?: string) => {
  if (status === 'paid') return 'emerald' as const
  if (status === 'refunded' || status === 'failed') return 'rose' as const
  if (status === 'closed') return 'neutral' as const
  return 'amber' as const
}

const ORDER_STATUS_TEXT: Record<string, string> = {
  created: '待支付',
  pending: '支付中',
  paid: '已支付',
  closed: '已关闭',
  refunded: '已退款',
  failed: '支付失败',
}

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    data.value = await api.get<DashboardResponse>('/user/dashboard')
    if (data.value?.user) auth.applyUser(data.value.user)
  } catch (error) {
    data.value = null
    errorText.value = error instanceof Error ? error.message : '仪表盘数据加载失败'
  } finally {
    loading.value = false
  }
}

onMounted(async () => {
  await auth.restore()
  await load()
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">仪表盘</h1>
        <p class="mt-1 text-xs text-text-2">
          {{ auth.user?.email || auth.user?.username || '未登录' }} · 分组
          <span class="font-mono text-text-2">{{ data?.group || auth.group || auth.user?.group || '—' }}</span>
          · 可用额度
          <span class="font-mono tabular-nums text-text">{{ data ? formatMicro(data.balance_micro) : '—' }}</span>
          元
        </p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
        <UiButton size="sm" to="/console/tokens">创建令牌</UiButton>
      </div>
    </header>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}
      <span class="ml-1 text-tone-rose/80">（骨架占位：未展示任何伪造数据，接口恢复后点「刷新」即可）</span>
    </div>

    <!-- 指标卡 -->
    <div class="mt-4 grid gap-3 sm:grid-cols-3">
      <UiCard v-for="item in cards" :key="item.label" padding="md">
        <div class="flex items-center justify-between">
          <p class="text-xs text-text-3">{{ item.label }}</p>
          <UiBadge :tone="item.tone">今日</UiBadge>
        </div>
        <p class="mt-2 flex items-baseline gap-1">
          <UiSkeleton v-if="loading" width="80px" height="22px" rounded="sm" />
          <span v-else class="font-mono text-xl font-semibold tabular-nums text-text">{{ item.value }}</span>
          <span class="text-[11px] text-text-3">{{ item.unit }}</span>
        </p>
        <p class="mt-1 text-[11px] text-text-3">{{ item.hint }}</p>
      </UiCard>
    </div>

    <!-- 近 7 天趋势（由 hourly 按天归并） -->
    <div class="mt-3 grid gap-3 lg:grid-cols-2">
      <UiCard padding="md" title="近 7 天请求数" description="来源 GET /user/dashboard 的 hourly 小时聚合，按天归并">
        <UiSkeleton v-if="loading" height="180px" rounded="base" />
        <TrendChart v-else :points="trendRequests" :labels="trendLabels" tone="cyan" unit=" 次" />
      </UiCard>
      <UiCard padding="md" title="近 7 天 token 消耗" description="输入 + 输出 + 推理 token 合计">
        <UiSkeleton v-if="loading" height="180px" rounded="base" />
        <TrendChart v-else :points="trendTokens" :labels="trendLabels" tone="violet" unit=" tokens" />
      </UiCard>
    </div>

    <p v-if="!loading && !trend.length" class="mt-1.5 text-[11px] text-text-3">
      后端尚未返回小时聚合数据（多为「还没有请求」）：图中坐标为占位 0 值，发出第一个请求后自动出现曲线。
    </p>

    <!-- 最近订单 -->
    <section class="mt-4">
      <UiCard padding="md" title="最近订单" description="最多 5 条，完整记录见「充值」页">
        <UiTable
          :columns="[
            { key: 'order_no', title: '订单号' },
            { key: 'amount_micro', title: '应付（元）', numeric: true },
            { key: 'credit_micro', title: '到账（元）', numeric: true, hideOnMobile: true },
            { key: 'status', title: '状态' },
            { key: 'created_at', title: '创建时间', hideOnMobile: true },
          ]"
          :rows="recentOrders as unknown as Record<string, unknown>[]"
          :loading="loading"
          empty-text="还没有充值订单"
          row-key="order_no"
          dense
        >
          <template #cell-order_no="{ row }">
            <code class="font-mono text-xs text-text-2">{{ row.order_no }}</code>
          </template>
          <template #cell-amount_micro="{ row }">{{ formatMicro(Number(row.amount_micro)) }}</template>
          <template #cell-credit_micro="{ row }">{{ formatMicro(Number(row.credit_micro)) }}</template>
          <template #cell-status="{ row }">
            <UiBadge :tone="orderTone(String(row.status))">
              {{ ORDER_STATUS_TEXT[String(row.status)] ?? row.status }}
            </UiBadge>
          </template>
          <template #cell-created_at="{ row }">
            <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
          </template>
        </UiTable>
      </UiCard>
    </section>

    <!-- 快捷入口 -->
    <div class="mt-3 grid gap-3 sm:grid-cols-3">
      <UiCard padding="md" hoverable>
        <p class="text-sm font-medium text-text">创建 API 令牌</p>
        <p class="mt-1 text-xs leading-relaxed text-text-2">令牌明文只显示一次，创建后请立即保存。</p>
        <UiButton to="/console/tokens" size="sm" variant="outline" class="mt-3">去创建</UiButton>
      </UiCard>
      <UiCard padding="md" hoverable>
        <p class="text-sm font-medium text-text">充值额度</p>
        <p class="mt-1 text-xs leading-relaxed text-text-2">支持在线支付、对公转账与卡密兑换，到账即可用。</p>
        <UiButton to="/console/recharge" size="sm" variant="outline" class="mt-3">去充值</UiButton>
      </UiCard>
      <UiCard padding="md" hoverable>
        <p class="text-sm font-medium text-text">查看用量明细</p>
        <p class="mt-1 text-xs leading-relaxed text-text-2">按模型 / 时间筛选，费用精确到微元。</p>
        <UiButton to="/console/usage" size="sm" variant="outline" class="mt-3">查看用量</UiButton>
      </UiCard>
    </div>
  </div>
</template>