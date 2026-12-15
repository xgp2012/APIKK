<script setup lang="ts">
/**
 * 控制台仪表盘
 * 接口：GET /v1/user/dashboard（失败时展示占位数据，不阻塞页面）
 */
definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()

interface DashboardPayload {
  requests_today?: number
  tokens_today?: number
  cost_today?: number
  balance?: number
  trend?: { date: string; requests: number; tokens: number }[]
}

const loading = ref(true)
const errorText = ref('')
const payload = ref<DashboardPayload | null>(null)

const stats = computed(() => [
  {
    label: '今日请求',
    value: (payload.value?.requests_today ?? 0).toLocaleString('zh-CN'),
    unit: '次',
    tone: 'cyan' as const,
    hint: '含被限流与被拒绝请求',
  },
  {
    label: '今日 token',
    value: (payload.value?.tokens_today ?? 0).toLocaleString('zh-CN'),
    unit: 'tokens',
    tone: 'violet' as const,
    hint: '输入 + 输出 + 推理 token',
  },
  {
    label: '今日费用',
    value: formatAmount((payload.value?.cost_today ?? 0) / 1_000_000),
    unit: '元',
    tone: 'emerald' as const,
    hint: '按分组倍率折算后的实际扣费',
  },
])

const trend = computed(() => payload.value?.trend ?? [])
const trendLabels = computed(() =>
  trend.value.length ? trend.value.map(point => point.date.slice(5)) : ['D-6', 'D-5', 'D-4', 'D-3', 'D-2', 'D-1', '今天'],
)
const trendRequests = computed(() =>
  trend.value.length ? trend.value.map(point => point.requests) : [0, 0, 0, 0, 0, 0, 0],
)
const trendTokens = computed(() =>
  trend.value.length ? trend.value.map(point => point.tokens) : [0, 0, 0, 0, 0, 0, 0],
)

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    payload.value = await api.get<DashboardPayload>('/v1/user/dashboard')
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '数据加载失败'
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  auth.restore().then(load)
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">仪表盘</h1>
        <p class="mt-1 text-xs text-text-2">
          {{ auth.user?.email ?? '未登录' }} · 分组
          <span class="font-mono text-text-2">{{ auth.user?.group ?? 'default' }}</span>
          · 余额
          <span class="font-mono tabular-nums text-text">{{ formatAmount((payload?.balance ?? 0) / 1_000_000) }}</span>
          元
        </p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
        <UiButton size="sm" to="/console/tokens">创建令牌</UiButton>
      </div>
    </header>

    <div v-if="errorText" class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose">
      {{ errorText }}（展示的是占位数据，接口恢复后点击刷新）
    </div>

    <!-- 指标卡 -->
    <div class="mt-4 grid gap-3 sm:grid-cols-3">
      <UiCard v-for="item in stats" :key="item.label" padding="md">
        <div class="flex items-center justify-between">
          <p class="text-xs text-text-3">{{ item.label }}</p>
          <UiBadge :tone="item.tone">24h</UiBadge>
        </div>
        <p class="mt-2 flex items-baseline gap-1">
          <span class="font-mono text-xl font-semibold tabular-nums text-text">{{ item.value }}</span>
          <span class="text-[11px] text-text-3">{{ item.unit }}</span>
        </p>
        <p class="mt-1 text-[11px] text-text-3">{{ item.hint }}</p>
      </UiCard>
    </div>

    <!-- 趋势 -->
    <div class="mt-3 grid gap-3 lg:grid-cols-2">
      <UiCard padding="md" title="近 7 天请求数" description="按天聚合，数据来源 usage_logs">
        <UiSkeleton v-if="loading" height="180px" rounded="base" />
        <TrendChart v-else :points="trendRequests" :labels="trendLabels" tone="cyan" unit=" 次" />
      </UiCard>
      <UiCard padding="md" title="近 7 天 token 消耗" description="输入 + 输出 + 推理 token 合计">
        <UiSkeleton v-if="loading" height="180px" rounded="base" />
        <TrendChart v-else :points="trendTokens" :labels="trendLabels" tone="violet" unit=" tokens" />
      </UiCard>
    </div>

    <p v-if="!trend.length && !loading" class="mt-1.5 text-[11px] text-text-3">
      当前为占位坐标（无真实数据）：发出第一个请求后，这里会显示真实趋势。
    </p>

    <!-- 快捷入口 -->
    <div class="mt-3 grid gap-3 sm:grid-cols-3">
      <UiCard padding="md" hoverable>
        <p class="text-sm font-medium text-text">创建 API 令牌</p>
        <p class="mt-1 text-xs leading-relaxed text-text-2">令牌明文只显示一次，创建后请立即保存。</p>
        <UiButton to="/console/tokens" size="sm" variant="outline" class="mt-3">去创建</UiButton>
      </UiCard>
      <UiCard padding="md" hoverable>
        <p class="text-sm font-medium text-text">充值额度</p>
        <p class="mt-1 text-xs leading-relaxed text-text-2">支持在线支付与兑换码，到账即可用。</p>
        <UiButton to="/console/recharge" size="sm" variant="outline" class="mt-3">去充值</UiButton>
      </UiCard>
      <UiCard padding="md" hoverable>
        <p class="text-sm font-medium text-text">查看用量明细</p>
        <p class="mt-1 text-xs leading-relaxed text-text-2">按模型 / 令牌 / 时间筛选，支持导出。</p>
        <UiButton to="/console/usage" size="sm" variant="outline" class="mt-3">查看用量</UiButton>
      </UiCard>
    </div>
  </div>
</template>