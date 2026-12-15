<script setup lang="ts">
/**
 * 管理后台 · 订单
 * 接口：GET /v1/admin/orders、POST /v1/admin/orders/{no}/credit|refund
 *
 * 角色守卫：补单（credit）与退款（refund）需 root 或 step-up 2FA，并写入审计日志。
 */
definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()

interface Order {
  no: string
  user_email?: string
  amount?: number
  status?: string
  pay_method?: string
  created_at?: string
}

const rows = ref<Order[]>([])
const loading = ref(true)
const errorText = ref('')
const keyword = ref('')
const status = ref('all')
const page = ref(1)
const pageSize = 20
const total = ref(0)

const statusOptions = [
  { value: 'all', label: '全部状态' },
  { value: 'pending', label: '待支付' },
  { value: 'paid', label: '已支付' },
  { value: 'refunded', label: '已退款' },
  { value: 'cancelled', label: '已取消' },
]

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<{ data?: Order[]; total?: number }>('/v1/admin/orders', {
      page: page.value,
      page_size: pageSize,
      q: keyword.value || undefined,
      status: status.value === 'all' ? undefined : status.value,
    })
    rows.value = payload.data ?? []
    total.value = payload.total ?? rows.value.length
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '加载失败'
    rows.value = []
    total.value = 0
  } finally {
    loading.value = false
  }
}

async function credit(row: Order) {
  if (!window.confirm(`为订单 ${row.no} 手动补单？该操作会直接增加用户额度并记录审计日志。`)) return
  try {
    await api.post(`/v1/admin/orders/${row.no}/credit`)
    toast.success('已补单', '额度已到账')
    await load()
  } catch (error) {
    toast.error('补单失败', error instanceof Error ? error.message : undefined)
  }
}

async function refund(row: Order) {
  if (!window.confirm(`为订单 ${row.no} 发起退款？需 root 权限或 step-up 2FA。`)) return
  try {
    await api.post(`/v1/admin/orders/${row.no}/refund`)
    toast.success('退款已提交')
    await load()
  } catch (error) {
    toast.error('退款失败', error instanceof Error ? error.message : undefined)
  }
}

watch([status, page], load)

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">订单</h1>
        <p class="mt-1 text-xs text-text-2">支付回调入账失败时可手动补单；退款会影响用户可用额度。</p>
      </div>
      <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
    </header>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
      <UiInput v-model="keyword" type="search" label="搜索" placeholder="订单号 / 用户邮箱" size="sm" @enter="load" />
      <UiSelect v-model="status" :options="statusOptions" label="状态" size="sm" />
      <div class="flex items-end">
        <UiButton size="sm" variant="outline" @click="page = 1; load()">查询</UiButton>
      </div>
    </div>

    <div v-if="errorText" class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose">
      {{ errorText }}
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'no', title: '订单号' },
          { key: 'user_email', title: '用户', hideOnMobile: true },
          { key: 'amount', title: '金额（元）', numeric: true },
          { key: 'pay_method', title: '支付方式', hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'created_at', title: '创建时间', hideOnMobile: true },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="没有匹配的订单"
        row-key="no"
        dense
      >
        <template #cell-no="{ row }">
          <code class="font-mono text-xs text-text-2">{{ row.no }}</code>
        </template>
        <template #cell-amount="{ row }">
          {{ formatAmount(Number(row.amount ?? 0) / 1_000_000) }}
        </template>
        <template #cell-status="{ row }">
          <UiBadge
            :tone="row.status === 'paid' ? 'emerald' : row.status === 'refunded' ? 'rose' : 'amber'"
          >{{ row.status ?? 'pending' }}</UiBadge>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton size="sm" variant="ghost" @click="credit(row as unknown as Order)">补单</UiButton>
            <UiButton size="sm" variant="ghost" @click="refund(row as unknown as Order)">退款</UiButton>
          </div>
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination :page="page" :page-size="pageSize" :total="total" @update:page="value => (page = value)" />
    </div>
  </div>
</template>