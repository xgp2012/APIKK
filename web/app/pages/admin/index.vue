<script setup lang="ts">
/**
 * 管理后台 · 仪表盘
 * 接口：
 *   GET /admin/stats                   → { today_usage, today_revenue_micro, today_revenue_yuan,
 *                                          users_total, orders_total, orders_paid, channels,
 *                                          withdrawals_pending, invoices_pending, usage_logs,
 *                                          schema_version, instance_id, server_time_utc }
 *   GET /admin/orders?page&page_size   → { data: Order[], total }（最近 5 条）
 *   GET /admin/channels                → 用于统计熔断 / 停用渠道数（统计接口不返回该维度）
 *
 * 后端目前没有「按天趋势」字段：趋势卡片展示骨架占位说明，不伪造曲线。
 */
import type { AdminStatsResponse, ApiChannel, ApiListResponse, ApiOrder } from '~/utils/api-types'
import { formatCount, formatMicro } from '~/utils/money'

definePageMeta({ layout: 'admin' })

const api = useApi()

const stats = ref<AdminStatsResponse | null>(null)
const orders = ref<ApiOrder[]>([])
const channels = ref<ApiChannel[]>([])
const loading = ref(true)
const errorText = ref('')

const cards = computed(() => [
  {
    label: '今日收入（元）',
    value: stats.value ? stats.value.today_revenue_yuan : '—',
    tone: 'emerald' as const,
    hint: stats.value ? `已支付订单 ${formatCount(stats.value.orders_paid)} 笔` : '等待后端返回',
  },
  {
    label: '今日请求',
    value: stats.value ? formatCount(stats.value.today_usage.requests) : '—',
    tone: 'cyan' as const,
    hint: stats.value ? `失败 ${formatCount(stats.value.today_usage.errors)} 次` : '等待后端返回',
  },
  {
    label: '今日 token',
    value: stats.value ? formatCount(stats.value.today_usage.total_tokens) : '—',
    tone: 'violet' as const,
    hint: stats.value ? `费用 ${formatMicro(stats.value.today_usage.cost_micro)} 元` : '等待后端返回',
  },
  {
    label: '用户总数',
    value: stats.value ? formatCount(stats.value.users_total) : '—',
    tone: 'amber' as const,
    hint: stats.value ? `订单总数 ${formatCount(stats.value.orders_total)}` : '等待后端返回',
  },
])

const channelBreakerCount = computed(() => channels.value.filter(item => item.status === 3).length)
const channelDisabledCount = computed(() => channels.value.filter(item => item.status === 2).length)

const orderStatusTone = (status?: string) => {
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
    const [statsResult, ordersResult, channelsResult] = await Promise.allSettled([
      api.get<AdminStatsResponse>('/admin/stats'),
      api.get<ApiListResponse<ApiOrder>>('/admin/orders', { page: 1, page_size: 5 }),
      api.get<ApiListResponse<ApiChannel>>('/admin/channels'),
    ])
    if (statsResult.status === 'fulfilled') {
      stats.value = statsResult.value
    } else {
      stats.value = null
      errorText.value = statsResult.reason instanceof Error ? statsResult.reason.message : '统计数据加载失败'
    }
    if (ordersResult.status === 'fulfilled') orders.value = ordersResult.value?.data ?? []
    else orders.value = []
    if (channelsResult.status === 'fulfilled') channels.value = channelsResult.value?.data ?? []
    else channels.value = []
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">管理仪表盘</h1>
        <p class="mt-1 text-xs text-text-2">
          数据来自 GET /admin/stats；实例
          <code class="font-mono">{{ stats?.instance_id ?? '—' }}</code>
          · 库结构版本 v{{ stats?.schema_version ?? '—' }}
        </p>
      </div>
      <div class="flex items-center gap-2">
        <UiBadge tone="rose">退款 / 改设置需 step-up</UiBadge>
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
      </div>
    </header>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：未展示伪造数据，需 admin 角色与有效会话）
    </div>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <UiCard v-for="card in cards" :key="card.label" padding="md">
        <div class="flex items-center justify-between">
          <p class="text-xs text-text-3">{{ card.label }}</p>
          <UiBadge :tone="card.tone">今日</UiBadge>
        </div>
        <p class="mt-2 font-mono text-lg font-semibold tabular-nums text-text">
          <UiSkeleton v-if="loading" width="72px" height="20px" />
          <span v-else>{{ card.value }}</span>
        </p>
        <p class="mt-1 text-[11px] text-text-3">{{ card.hint }}</p>
      </UiCard>
    </div>

    <div class="mt-3 grid gap-3 lg:grid-cols-[minmax(0,1fr)_22rem]">
      <UiCard padding="md" title="今日用量构成" description="GET /admin/stats 的 today_usage（usage_hourly 聚合）">
        <UiSkeleton v-if="loading" height="160px" rounded="base" />
        <div v-else-if="stats" class="grid gap-3 sm:grid-cols-2">
          <dl class="space-y-2 text-xs">
            <div class="flex items-center justify-between">
              <dt class="text-text-3">请求数</dt>
              <dd class="font-mono tabular-nums text-text">{{ formatCount(stats.today_usage.requests) }}</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">输入 token</dt>
              <dd class="font-mono tabular-nums text-text">{{ formatCount(stats.today_usage.prompt_tokens) }}</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">输出 token</dt>
              <dd class="font-mono tabular-nums text-text">{{ formatCount(stats.today_usage.completion_tokens) }}</dd>
            </div>
          </dl>
          <dl class="space-y-2 text-xs">
            <div class="flex items-center justify-between">
              <dt class="text-text-3">合计 token</dt>
              <dd class="font-mono tabular-nums text-text">{{ formatCount(stats.today_usage.total_tokens) }}</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">今日成本</dt>
              <dd class="font-mono tabular-nums text-text">{{ formatMicro(stats.today_usage.cost_micro) }} 元</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">失败请求</dt>
              <dd class="font-mono tabular-nums text-text">{{ formatCount(stats.today_usage.errors) }}</dd>
            </div>
          </dl>
        </div>
        <div class="mt-3 rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2 text-[11px] leading-relaxed text-text-3">
          <span class="font-medium text-text-2">近 7 天趋势（骨架）</span>：<code class="font-mono">/admin/stats</code>
          目前只返回今日汇总与累计计数，没有按天序列，因此不画曲线——接入趋势字段后在此展示折线。
          累计用量日志 <code class="font-mono">{{ formatCount(stats?.usage_logs) }}</code> 条。
        </div>
      </UiCard>

      <UiCard padding="md" title="待处理事项">
        <ul class="space-y-2 text-xs">
          <li class="flex items-center justify-between">
            <span class="text-text-2">待审核提现</span>
            <UiBadge :tone="stats?.withdrawals_pending ? 'amber' : 'neutral'">
              {{ stats ? formatCount(stats.withdrawals_pending) : '—' }}
            </UiBadge>
          </li>
          <li class="flex items-center justify-between">
            <span class="text-text-2">待开票申请</span>
            <UiBadge :tone="stats?.invoices_pending ? 'amber' : 'neutral'">
              {{ stats ? formatCount(stats.invoices_pending) : '—' }}
            </UiBadge>
          </li>
          <li class="flex items-center justify-between">
            <span class="text-text-2">渠道熔断</span>
            <UiBadge :tone="channelBreakerCount ? 'rose' : 'emerald'">{{ channelBreakerCount }}</UiBadge>
          </li>
          <li class="flex items-center justify-between">
            <span class="text-text-2">渠道停用</span>
            <UiBadge :tone="channelDisabledCount ? 'amber' : 'neutral'">{{ channelDisabledCount }}</UiBadge>
          </li>
          <li class="flex items-center justify-between">
            <span class="text-text-2">渠道总数</span>
            <UiBadge tone="cyan">{{ stats ? formatCount(stats.channels) : channels.length }}</UiBadge>
          </li>
        </ul>
        <p class="mt-2 text-[11px] leading-relaxed text-text-3">
          提现审批 / 发票处理 / 卡密 / 审计日志均已接入后台，可从下方快捷入口进入。
        </p>
        <div class="mt-3 flex flex-wrap gap-1.5">
          <UiButton to="/admin/withdrawals" size="sm" variant="outline">提现</UiButton>
          <UiButton to="/admin/invoices" size="sm" variant="outline">发票</UiButton>
          <UiButton to="/admin/redemptions" size="sm" variant="outline">卡密</UiButton>
          <UiButton to="/admin/audit-logs" size="sm" variant="outline">审计</UiButton>
          <UiButton to="/admin/channels" size="sm" variant="outline">渠道</UiButton>
          <UiButton to="/admin/pricing" size="sm" variant="outline">定价</UiButton>
          <UiButton to="/admin/orders" size="sm" variant="outline">订单</UiButton>
          <UiButton to="/admin/settings" size="sm" variant="ghost">设置</UiButton>
        </div>
      </UiCard>
    </div>

    <section class="mt-3">
      <UiCard padding="md" title="最近订单" description="GET /admin/orders?page=1&page_size=5（后端不回显用户邮箱，故不展示用户列）">
        <UiTable
          :columns="[
            { key: 'order_no', title: '订单号' },
            { key: 'amount_micro', title: '应付（元）', numeric: true },
            { key: 'credit_micro', title: '到账（元）', numeric: true, hideOnMobile: true },
            { key: 'pay_method', title: '支付方式', hideOnMobile: true },
            { key: 'status', title: '状态' },
            { key: 'created_at', title: '创建时间', hideOnMobile: true },
          ]"
          :rows="orders as unknown as Record<string, unknown>[]"
          :loading="loading"
          empty-text="暂无订单"
          row-key="order_no"
          dense
        >
          <template #cell-order_no="{ row }">
            <code class="font-mono text-xs text-text-2">{{ row.order_no }}</code>
          </template>
          <template #cell-amount_micro="{ row }">{{ formatMicro(Number(row.amount_micro)) }}</template>
          <template #cell-credit_micro="{ row }">{{ formatMicro(Number(row.credit_micro)) }}</template>
          <template #cell-status="{ row }">
            <UiBadge :tone="orderStatusTone(String(row.status))">
              {{ ORDER_STATUS_TEXT[String(row.status)] ?? row.status }}
            </UiBadge>
          </template>
          <template #cell-created_at="{ row }">
            <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
          </template>
        </UiTable>
      </UiCard>
    </section>
  </div>
</template>