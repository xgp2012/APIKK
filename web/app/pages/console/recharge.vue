<script setup lang="ts">
/**
 * 充值
 * 接口：GET|POST /v1/orders、POST /v1/redemptions/redeem、GET /v1/pay/epay/notify（服务端回调）
 */
definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()

const PRESETS = [10, 30, 100, 300, 500, 1000]

const amount = ref(100)
const customAmount = ref('')
const redeemCode = ref('')
const paying = ref(false)
const redeeming = ref(false)

const orders = ref<{ no: string; amount: number; status: string; created_at?: string; pay_method?: string }[]>([])
const loadingOrders = ref(true)

const finalAmount = computed(() => {
  const custom = Number(customAmount.value)
  return custom > 0 ? custom : amount.value
})

async function loadOrders() {
  loadingOrders.value = true
  try {
    const payload = await api.get<{ data?: typeof orders.value }>('/v1/orders')
    orders.value = payload.data ?? []
  } catch {
    orders.value = []
  } finally {
    loadingOrders.value = false
  }
}

async function pay() {
  paying.value = true
  try {
    const payload = await api.post<{ pay_url?: string; url?: string; data?: { pay_url?: string } }>('/v1/orders', {
      // 后端金额单位：微元
      amount: Math.round(finalAmount.value * 1_000_000),
      pay_method: 'epay',
    })
    const url = payload.pay_url ?? payload.url ?? payload.data?.pay_url
    if (url) {
      window.location.href = url
    } else {
      toast.success('订单已创建', '请到订单列表继续支付')
      await loadOrders()
    }
  } catch (error) {
    toast.error('下单失败', error instanceof Error ? error.message : undefined)
  } finally {
    paying.value = false
  }
}

async function redeem() {
  const code = redeemCode.value.trim()
  if (!code) return
  redeeming.value = true
  try {
    await api.post('/v1/redemptions/redeem', { code })
    toast.success('兑换成功', '额度已到账')
    redeemCode.value = ''
    await auth.fetchMe()
  } catch (error) {
    toast.error('兑换失败', error instanceof Error ? error.message : undefined)
  } finally {
    redeeming.value = false
  }
}

const statusTone = (status: string) =>
  status === 'paid' || status === 'success' ? 'emerald' : status === 'pending' ? 'amber' : 'neutral'

onMounted(() => {
  auth.restore().then(loadOrders)
})
</script>

<template>
  <div>
    <header>
      <h1 class="text-lg font-semibold tracking-tight text-text">充值</h1>
      <p class="mt-1 text-xs text-text-2">
        充值为预付额度，按量扣费。未使用额度在 7 天内可申请退款（见退款政策）。
      </p>
    </header>

    <div class="mt-4 grid gap-3 lg:grid-cols-[minmax(0,1fr)_20rem]">
      <div class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">选择金额</h2>
          <div class="mt-3 grid grid-cols-3 gap-2">
            <button
              v-for="preset in PRESETS"
              :key="preset"
              type="button"
              class="h-10 rounded-[var(--radius)] border text-sm tabular-nums transition-colors duration-150"
              :class="
                !customAmount && amount === preset
                  ? 'border-primary bg-primary-soft font-medium text-primary'
                  : 'border-border text-text-2 hover:border-border-strong hover:bg-surface-2'
              "
              @click="customAmount = ''; amount = preset"
            >
              {{ preset }} 元
            </button>
          </div>

          <div class="mt-3">
            <UiInput
              v-model="customAmount"
              type="number"
              label="自定义金额（元）"
              placeholder="最低 1 元"
              hint="自定义金额优先于上方选项"
            />
          </div>

          <div class="mt-4 flex items-center justify-between rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <span class="text-xs text-text-2">应付金额</span>
            <span class="font-mono text-md font-semibold tabular-nums text-text">{{ formatAmount(finalAmount) }} 元</span>
          </div>

          <UiButton class="mt-3" size="lg" block :loading="paying" @click="pay">去支付（易支付）</UiButton>
          <p class="mt-2 text-[11px] leading-relaxed text-text-3">
            支付完成后由网关异步回调入账（<code class="font-mono">/v1/pay/epay/notify</code>）。若 5 分钟内未到账，请到「订单」核对状态或提交工单。
          </p>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">兑换码</h2>
          <p class="mt-1 text-xs text-text-2">支持充值卡与活动兑换码，一次有效。</p>
          <div class="mt-3 flex gap-2">
            <UiInput v-model="redeemCode" placeholder="输入兑换码" class="flex-1" />
            <UiButton :loading="redeeming" :disabled="!redeemCode.trim()" @click="redeem">兑换</UiButton>
          </div>
        </UiCard>
      </div>

      <div class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">当前余额</h2>
          <p class="mt-2 font-mono text-xl font-semibold tabular-nums text-text">
            {{ formatAmount((auth.user?.balance ?? 0) / 1_000_000) }}
            <span class="text-xs font-normal text-text-3">元</span>
          </p>
          <div class="mt-3 space-y-1 text-[11px] text-text-3">
            <p>· 额度单位：微元（1 元 = 1,000,000 微元）</p>
            <p>· 预扣失败会立即释放，不会欠费</p>
            <p>· 可开票：单笔 ≥ 100 元</p>
          </div>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">对公转账</h2>
          <p class="mt-1 text-[11px] leading-relaxed text-text-2">
            企业客户可走对公转账：提交企业名称、税号与回单截图，审核后按实际到账金额入账并开票。
          </p>
          <UiButton to="/console/settings" size="sm" variant="outline" class="mt-2">提交资料</UiButton>
        </UiCard>
      </div>
    </div>

    <section class="mt-6">
      <div class="flex items-center justify-between">
        <h2 class="text-sm font-semibold text-text">订单记录</h2>
        <UiButton size="sm" variant="ghost" :loading="loadingOrders" @click="loadOrders">刷新</UiButton>
      </div>
      <div class="mt-3">
        <UiTable
          :columns="[
            { key: 'no', title: '订单号' },
            { key: 'amount', title: '金额（元）', numeric: true },
            { key: 'pay_method', title: '支付方式', hideOnMobile: true },
            { key: 'status', title: '状态' },
            { key: 'created_at', title: '创建时间', hideOnMobile: true },
          ]"
          :rows="orders as unknown as Record<string, unknown>[]"
          :loading="loadingOrders"
          empty-text="还没有充值订单"
          row-key="no"
        >
          <template #cell-no="{ row }">
            <code class="font-mono text-xs text-text-2">{{ row.no }}</code>
          </template>
          <template #cell-amount="{ row }">
            {{ formatAmount(Number(row.amount) / 1_000_000) }}
          </template>
          <template #cell-status="{ row }">
            <UiBadge :tone="statusTone(String(row.status))">{{ row.status }}</UiBadge>
          </template>
        </UiTable>
      </div>
    </section>
  </div>
</template>