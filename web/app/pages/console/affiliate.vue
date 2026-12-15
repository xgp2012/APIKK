<script setup lang="ts">
/**
 * 推广分销（两级返佣）
 * 接口：GET /v1/affiliate/summary、GET /v1/affiliate/commissions、
 *       GET|POST /v1/withdrawals（提现）、GET /v1/invoices（发票）
 */
definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)

interface Commission {
  id: number | string
  from_email?: string
  level?: number
  amount?: number
  status?: string
  created_at?: string
}

const summary = ref<{
  invite_code?: string
  total_earned?: number
  available?: number
  withdrawn?: number
  invitees?: number
} | null>(null)

const commissions = ref<Commission[]>([])
const loading = ref(true)
const withdrawing = ref(false)
const withdrawAmount = ref('')

const inviteCode = computed(() => summary.value?.invite_code ?? auth.user?.invite_code ?? '')
const inviteLink = computed(() => (inviteCode.value ? `${siteUrl}/register?invite=${inviteCode.value}` : ''))

async function load() {
  loading.value = true
  try {
    const [s, c] = await Promise.allSettled([
      api.get<typeof summary.value>('/v1/affiliate/summary'),
      api.get<{ data?: Commission[] }>('/v1/affiliate/commissions'),
    ])
    if (s.status === 'fulfilled') summary.value = s.value ?? null
    if (c.status === 'fulfilled') commissions.value = c.value.data ?? []
  } finally {
    loading.value = false
  }
}

async function submitWithdraw() {
  const amount = Number(withdrawAmount.value)
  if (!(amount > 0)) {
    toast.warn('请输入有效的提现金额')
    return
  }
  withdrawing.value = true
  try {
    await api.post('/v1/withdrawals', { amount: Math.round(amount * 1_000_000) })
    toast.success('提现申请已提交', '审核通过后到账，需完成 2FA 校验')
    withdrawAmount.value = ''
    await load()
  } catch (error) {
    toast.error('提现失败', error instanceof Error ? error.message : undefined)
  } finally {
    withdrawing.value = false
  }
}

const fmt = (micro?: number) => formatAmount((micro ?? 0) / 1_000_000)

onMounted(() => {
  auth.restore().then(load)
})
</script>

<template>
  <div>
    <header>
      <h1 class="text-lg font-semibold tracking-tight text-text">推广分销</h1>
      <p class="mt-1 text-xs text-text-2">
        两级返佣：直接邀请按一级比例、被邀请者再邀请按二级比例。佣金进入可提现余额，提现需 step-up 2FA。
      </p>
    </header>

    <div class="mt-4 grid gap-3 lg:grid-cols-[minmax(0,1fr)_20rem]">
      <div class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">我的邀请码</h2>
          <div class="mt-2 flex items-center gap-2 rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <code class="flex-1 truncate font-mono text-sm font-medium text-text">{{ inviteCode || '注册后自动生成' }}</code>
            <UiCopyButton :text="inviteCode" label="复制码" />
          </div>
          <div class="mt-2 flex items-center gap-2 rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <code class="min-w-0 flex-1 truncate font-mono text-xs text-text-2">{{ inviteLink || '—' }}</code>
            <UiCopyButton :text="inviteLink" label="复制链接" :disabled="!inviteLink" />
          </div>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">佣金明细</h2>
          <div class="mt-3">
            <UiTable
              :columns="[
                { key: 'created_at', title: '时间', hideOnMobile: true },
                { key: 'from_email', title: '来源用户' },
                { key: 'level', title: '层级', numeric: true },
                { key: 'amount', title: '金额（元）', numeric: true },
                { key: 'status', title: '状态' },
              ]"
              :rows="commissions as unknown as Record<string, unknown>[]"
              :loading="loading"
              empty-text="还没有佣金记录，分享邀请链接开始推广"
              dense
            >
              <template #cell-from_email="{ row }">
                <span class="text-text-2">{{ row.from_email ?? '（隐藏）' }}</span>
              </template>
              <template #cell-level="{ row }">
                <UiBadge :tone="Number(row.level) === 1 ? 'cyan' : 'violet'">L{{ row.level ?? 1 }}</UiBadge>
              </template>
              <template #cell-amount="{ row }">
                {{ fmt(Number(row.amount ?? 0)) }}
              </template>
              <template #cell-status="{ row }">
                <UiBadge :tone="row.status === 'settled' ? 'emerald' : 'amber'">{{ row.status ?? 'pending' }}</UiBadge>
              </template>
            </UiTable>
          </div>
        </UiCard>
      </div>

      <div class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">收益概览</h2>
          <dl class="mt-3 space-y-2 text-xs">
            <div class="flex items-center justify-between">
              <dt class="text-text-3">累计佣金</dt>
              <dd class="font-mono tabular-nums text-text">{{ fmt(summary?.total_earned) }} 元</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">可提现</dt>
              <dd class="font-mono tabular-nums text-text">{{ fmt(summary?.available) }} 元</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">已提现</dt>
              <dd class="font-mono tabular-nums text-text-2">{{ fmt(summary?.withdrawn) }} 元</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">邀请人数</dt>
              <dd class="font-mono tabular-nums text-text-2">{{ summary?.invitees ?? 0 }}</dd>
            </div>
          </dl>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">申请提现</h2>
          <p class="mt-1 text-[11px] text-text-3">最低 50 元起提，审核 1 个工作日。</p>
          <div class="mt-3 space-y-2">
            <UiInput v-model="withdrawAmount" type="number" placeholder="提现金额（元）" size="sm" />
            <UiButton size="sm" block :loading="withdrawing" @click="submitWithdraw">提交申请</UiButton>
          </div>
        </UiCard>
      </div>
    </div>
  </div>
</template>