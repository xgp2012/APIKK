<script setup lang="ts">
/**
 * 控制台 · 充值
 * 接口（internal/httpapi/order_handlers.go）：
 *   GET  /orders                      ?status&page&page_size → { data: Order[], total }
 *   POST /orders                      { amount_yuan, pay_method, kind } → { order, provider, pay_url, credit_micro, credit_yuan, bonus, manual_instructions? }
 *   POST /orders/{no}/cancel          → Order（仅 created / pending 可取消）
 *   POST /redemptions/redeem          { code } → { code_prefix, credit_micro, credit_yuan, balance_micro, balance_yuan }
 *
 * 说明：
 * - 金额入参单位是「元」文本（后端 yuanAmount 兼容数字/字符串），响应金额是微元；
 * - 易支付开启时返回 pay_url（跳收银台）；未开启时返回 provider=manual + 对公转账说明；
 * - 卡密明文只在兑换时提交，后端只存哈希。
 */
import type {
  ApiListResponse,
  ApiOrder,
  CreateOrderResponse,
  ManualInstructions,
  RedeemResponse,
} from '~/utils/api-types'
import { formatMicro, normalizeYuanInput } from '~/utils/money'

definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()

const PRESETS = [10, 30, 100, 300, 500, 1000]
const MIN_YUAN = 1
const MAX_YUAN = 50000

const amount = ref(100)
const customAmount = ref('')
const payMethod = ref('alipay')
const paying = ref(false)

const redeemCode = ref('')
const redeeming = ref(false)

const orders = ref<ApiOrder[]>([])
const ordersTotal = ref(0)
const ordersPage = ref(1)
const ordersPageSize = 10
const loadingOrders = ref(true)
const ordersError = ref('')

/** 下单后后端返回的对公转账说明（未配置时后端给占位文案） */
const manual = ref<ManualInstructions | null>(null)
const manualOrderNo = ref('')

const payMethodOptions = [
  { value: 'alipay', label: '支付宝' },
  { value: 'wxpay', label: '微信支付' },
]

const finalAmount = computed(() => {
  const custom = normalizeYuanInput(customAmount.value)
  return custom ? Number(custom) : amount.value
})

const ORDER_STATUS_TEXT: Record<string, string> = {
  created: '待支付',
  pending: '支付中',
  paid: '已支付',
  closed: '已关闭',
  refunded: '已退款',
  failed: '支付失败',
}

const statusTone = (status?: string) => {
  if (status === 'paid') return 'emerald' as const
  if (status === 'refunded' || status === 'failed') return 'rose' as const
  if (status === 'closed') return 'neutral' as const
  return 'amber' as const
}

async function loadOrders() {
  loadingOrders.value = true
  ordersError.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiOrder>>('/orders', {
      page: ordersPage.value,
      page_size: ordersPageSize,
    })
    orders.value = payload?.data ?? []
    ordersTotal.value = payload?.total ?? orders.value.length
  } catch (error) {
    orders.value = []
    ordersTotal.value = 0
    ordersError.value = error instanceof Error ? error.message : '订单列表加载失败'
  } finally {
    loadingOrders.value = false
  }
}

async function pay() {
  const amountText = normalizeYuanInput(customAmount.value) ?? String(amount.value)
  const value = Number(amountText)
  if (!(value >= MIN_YUAN && value <= MAX_YUAN)) {
    toast.warn('金额不合法', `单笔充值需在 ${MIN_YUAN}–${MAX_YUAN} 元之间`)
    return
  }
  paying.value = true
  manual.value = null
  try {
    const payload = await api.post<CreateOrderResponse>('/orders', {
      amount_yuan: amountText,
      pay_method: payMethod.value,
      kind: 'recharge',
    })
    // 易支付：直接跳收银台
    if (payload?.pay_url) {
      window.location.assign(payload.pay_url)
      return
    }
    // 人工转账：展示后端下发的对公账户说明
    manual.value = payload?.manual_instructions ?? null
    manualOrderNo.value = payload?.order?.order_no ?? ''
    toast.success(
      '订单已创建',
      `应付 ${amountText} 元，到账 ${payload?.credit_yuan ?? '—'} 元（含首充赠送 ${formatMicro(payload?.bonus?.first_charge_micro)} 元）`,
    )
    await loadOrders()
  } catch (error) {
    toast.error('下单失败', error instanceof Error ? error.message : undefined)
  } finally {
    paying.value = false
  }
}

async function cancelOrder(row: ApiOrder) {
  if (!window.confirm(`取消订单 ${row.order_no}？`)) return
  try {
    await api.post<ApiOrder>(`/orders/${encodeURIComponent(row.order_no)}/cancel`)
    toast.success('订单已取消')
    await loadOrders()
  } catch (error) {
    toast.error('取消失败', error instanceof Error ? error.message : undefined)
  }
}

async function redeem() {
  const code = redeemCode.value.trim()
  if (!code) return
  redeeming.value = true
  try {
    const payload = await api.post<RedeemResponse>('/redemptions/redeem', { code })
    toast.success(
      '兑换成功',
      `本次到账 ${payload?.credit_yuan ?? '—'} 元，当前余额 ${payload?.balance_yuan ?? '—'} 元`,
    )
    redeemCode.value = ''
    await auth.fetchMe()
  } catch (error) {
    toast.error('兑换失败', error instanceof Error ? error.message : undefined)
  } finally {
    redeeming.value = false
  }
}

watch(ordersPage, () => loadOrders())

onMounted(async () => {
  await auth.restore()
  await loadOrders()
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

          <div class="mt-3 grid gap-3 sm:grid-cols-2">
            <UiInput
              v-model="customAmount"
              type="number"
              label="自定义金额（元）"
              :placeholder="`最低 ${MIN_YUAN} 元`"
              hint="自定义金额优先于上方选项"
            />
            <UiSelect v-model="payMethod" :options="payMethodOptions" label="支付方式" />
          </div>

          <div class="mt-4 flex items-center justify-between rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <span class="text-xs text-text-2">应付金额</span>
            <span class="font-mono text-md font-semibold tabular-nums text-text">{{ finalAmount }} 元</span>
          </div>

          <UiButton class="mt-3" size="lg" block :loading="paying" @click="pay">去支付 / 生成对公订单</UiButton>
          <p class="mt-2 text-[11px] leading-relaxed text-text-3">
            易支付开启时跳转收银台，异步回调入账；未开启时后端返回对公转账说明，管理员核对到账后手动补单。
          </p>
        </UiCard>

        <!-- 对公转账说明（下单后由后端下发） -->
        <UiCard v-if="manual" padding="md">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h2 class="text-sm font-semibold text-text">对公转账信息</h2>
            <UiBadge tone="amber">待人工入账</UiBadge>
          </div>
          <p class="mt-1 text-[11px] text-text-3">订单号 <code class="font-mono">{{ manualOrderNo || '—' }}</code>，请在转账备注中填写</p>
          <dl class="mt-3 space-y-2 text-xs">
            <div class="flex items-center justify-between gap-3">
              <dt class="shrink-0 text-text-3">开户行</dt>
              <dd class="min-w-0 text-right font-medium text-text">{{ manual.bank_name || '（未配置）' }}</dd>
            </div>
            <div class="flex items-center justify-between gap-3">
              <dt class="shrink-0 text-text-3">户名</dt>
              <dd class="min-w-0 text-right font-medium text-text">{{ manual.account_name || '—' }}</dd>
            </div>
            <div class="flex items-center justify-between gap-3">
              <dt class="shrink-0 text-text-3">账号</dt>
              <dd class="flex min-w-0 items-center justify-end gap-1">
                <code class="truncate font-mono text-text">{{ manual.account_no || '—' }}</code>
                <UiCopyButton :text="manual.account_no || ''" :disabled="!manual.account_no" />
              </dd>
            </div>
          </dl>
          <p class="mt-3 text-[11px] leading-relaxed text-text-2">{{ manual.remark }}</p>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">兑换码 / 卡密</h2>
          <p class="mt-1 text-xs text-text-2">支持充值卡与活动兑换码，一次有效；兑换成功后额度立即到账。</p>
          <div class="mt-3 flex gap-2">
            <UiInput v-model="redeemCode" placeholder="输入卡密，如 GH-XXXX-XXXX-XXXX" class="flex-1" />
            <UiButton :loading="redeeming" :disabled="!redeemCode.trim()" @click="redeem">兑换</UiButton>
          </div>
        </UiCard>
      </div>

      <div class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">当前余额</h2>
          <p class="mt-2 font-mono text-xl font-semibold tabular-nums text-text">
            {{ auth.user ? formatMicro(auth.user.quota_available) : '—' }}
            <span class="text-xs font-normal text-text-3">元</span>
          </p>
          <div class="mt-3 space-y-1 text-[11px] text-text-3">
            <p>· 额度单位：微元（1 元 = {{ auth.microPerYuan.toLocaleString('zh-CN') }} 微元）</p>
            <p>· 累计消耗 {{ auth.user ? formatMicro(auth.user.quota_consumed) : '—' }} 元</p>
            <p>· 可开票：单笔 ≥ 100 元</p>
          </div>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">对公转账</h2>
          <p class="mt-1 text-[11px] leading-relaxed text-text-2">
            企业客户可走对公转账：在上方按金额下单后，后端会下发收款账户与备注要求；
            到账后由管理员核对并手动补单，随后可在控制台申请开票。
          </p>
          <p class="mt-2 text-[11px] leading-relaxed text-text-3">
            需要企业抬头资料？请到「账户设置」补充用户名与邮箱，开票信息由财务在后台处理。
          </p>
          <UiButton to="/console/settings" size="sm" variant="outline" class="mt-2">前往账户设置</UiButton>
        </UiCard>
      </div>
    </div>

    <section class="mt-6">
      <div class="flex items-center justify-between">
        <h2 class="text-sm font-semibold text-text">订单记录</h2>
        <UiButton size="sm" variant="ghost" :loading="loadingOrders" @click="loadOrders">刷新</UiButton>
      </div>

      <div
        v-if="ordersError"
        class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
      >
        {{ ordersError }}（骨架占位：订单列表为空，未展示伪造数据）
      </div>

      <div class="mt-3">
        <UiTable
          :columns="[
            { key: 'order_no', title: '订单号' },
            { key: 'amount_micro', title: '应付（元）', numeric: true },
            { key: 'credit_micro', title: '到账（元）', numeric: true, hideOnMobile: true },
            { key: 'pay_method', title: '支付方式', hideOnMobile: true },
            { key: 'status', title: '状态' },
            { key: 'created_at', title: '创建时间', hideOnMobile: true },
            { key: 'actions', title: '操作', align: 'right' },
          ]"
          :rows="orders as unknown as Record<string, unknown>[]"
          :loading="loadingOrders"
          empty-text="还没有充值订单"
          row-key="order_no"
        >
          <template #cell-order_no="{ row }">
            <code class="font-mono text-xs text-text-2">{{ row.order_no }}</code>
          </template>
          <template #cell-amount_micro="{ row }">{{ formatMicro(Number(row.amount_micro)) }}</template>
          <template #cell-credit_micro="{ row }">{{ formatMicro(Number(row.credit_micro)) }}</template>
          <template #cell-status="{ row }">
            <UiBadge :tone="statusTone(String(row.status))">
              {{ ORDER_STATUS_TEXT[String(row.status)] ?? row.status }}
            </UiBadge>
          </template>
          <template #cell-created_at="{ row }">
            <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
          </template>
          <template #cell-actions="{ row }">
            <div class="flex justify-end">
              <UiButton
                v-if="row.status === 'created' || row.status === 'pending'"
                size="sm"
                variant="ghost"
                @click="cancelOrder(row as unknown as ApiOrder)"
              >
                取消
              </UiButton>
              <span v-else class="text-[11px] text-text-3">—</span>
            </div>
          </template>
        </UiTable>
      </div>

      <div class="mt-4">
        <UiPagination
          :page="ordersPage"
          :page-size="ordersPageSize"
          :total="ordersTotal"
          @update:page="value => (ordersPage = value)"
        />
      </div>
    </section>
  </div>
</template>