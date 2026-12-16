<script setup lang="ts">
/**
 * 管理后台 · 订单
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET  /admin/orders                 ?status&user_id&page&page_size → { data: Order[], total }
 *   POST /admin/orders/{no}/credit     { credit_yuan, remark } → { order, balance_micro }（人工补单）
 *   POST /admin/orders/{no}/refund     { remark }             → { order, balance_micro }（强制 root 或 step-up）
 *
 * 说明：
 * - 订单列表已返回 user_id（后端 model.Order 的 UserID 已改为 json:"user_id"），表格可展示「用户 ID」列，
 *   仍不返回邮箱；按用户过滤需填用户 UUID/ID；
 * - 状态机：created → pending → paid / closed / failed；已支付才能退款，已退款不能补单。
 */
import type { ApiListResponse, ApiOrder, OrderSettleResponse } from '~/utils/api-types'
import { formatMicro, normalizeYuanInput } from '~/utils/money'

definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()
const stepUp = useStepUp()
const { open: stepUpOpen, submitting: stepUpSubmitting, errorText: stepUpError } = stepUp

const STATUS_OPTIONS = [
  { value: '', label: '全部状态' },
  { value: 'created', label: '待支付' },
  { value: 'pending', label: '支付中' },
  { value: 'paid', label: '已支付' },
  { value: 'closed', label: '已关闭' },
  { value: 'refunded', label: '已退款' },
  { value: 'failed', label: '支付失败' },
]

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

const rows = ref<ApiOrder[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = 20
const loading = ref(true)
const errorText = ref('')
const statusFilter = ref('')
const userFilter = ref('')

const creditOpen = ref(false)
const creditSaving = ref(false)
const creditError = ref('')
const creditTarget = ref<ApiOrder | null>(null)
const creditForm = reactive({ credit_yuan: '', remark: '' })

const refundOpen = ref(false)
const refundSaving = ref(false)
const refundError = ref('')
const refundTarget = ref<ApiOrder | null>(null)
const refundRemark = ref('')

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiOrder>>('/admin/orders', {
      status: statusFilter.value || undefined,
      user_id: userFilter.value.trim() || undefined,
      page: page.value,
      page_size: pageSize,
    })
    rows.value = payload?.data ?? []
    total.value = payload?.total ?? rows.value.length
  } catch (error) {
    rows.value = []
    total.value = 0
    errorText.value = error instanceof Error ? error.message : '订单加载失败'
  } finally {
    loading.value = false
  }
}

function openCredit(row: ApiOrder) {
  creditTarget.value = row
  creditError.value = ''
  creditForm.credit_yuan = String(row.amount_micro / 1_000_000)
  creditForm.remark = ''
  creditOpen.value = true
}

async function submitCredit() {
  if (!creditTarget.value) return
  const amount = normalizeYuanInput(creditForm.credit_yuan)
  if (!amount) {
    creditError.value = '请输入有效的入账金额（元）'
    return
  }
  creditSaving.value = true
  creditError.value = ''
  try {
    await api.post<OrderSettleResponse>(
      `/admin/orders/${encodeURIComponent(creditTarget.value.order_no)}/credit`,
      { credit_yuan: amount, remark: creditForm.remark.trim() },
    )
    toast.success('补单成功', `订单已置为已支付，入账 ${amount} 元`)
    creditOpen.value = false
    await load()
  } catch (error) {
    creditError.value = error instanceof Error ? error.message : '补单失败'
  } finally {
    creditSaving.value = false
  }
}

function openRefund(row: ApiOrder) {
  refundTarget.value = row
  refundError.value = ''
  refundRemark.value = ''
  refundOpen.value = true
}

async function submitRefund() {
  if (!refundTarget.value) return
  refundSaving.value = true
  refundError.value = ''
  try {
    await stepUp.run(
      headers =>
        api.post<OrderSettleResponse>(
          `/admin/orders/${encodeURIComponent(refundTarget.value!.order_no)}/refund`,
          { remark: refundRemark.value.trim() },
          { headers },
        ),
      async result => {
        toast.success('已退款', `订单额度已扣回，用户余额 ${formatMicro(result?.balance_micro ?? 0)} 元`)
        refundOpen.value = false
        await load()
      },
    )
  } catch (error) {
    refundError.value = error instanceof Error ? error.message : '退款失败'
  } finally {
    refundSaving.value = false
  }
}

watch([statusFilter, userFilter], () => {
  page.value = 1
  load()
})
watch(page, () => load())

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">订单管理</h1>
        <p class="mt-1 text-xs text-text-2">
          补单用于对公转账 / 人工核账；退款会扣回已入账额度并写审计（需 root 或 step-up 票据）。
        </p>
      </div>
      <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
    </header>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <UiSelect v-model="statusFilter" :options="STATUS_OPTIONS" label="订单状态" size="sm" />
      <UiInput v-model="userFilter" label="按用户过滤（UUID）" size="sm" placeholder="留空为全部用户" />
      <div class="flex items-end">
        <p class="text-[11px] leading-relaxed text-text-3">
          订单列表已返回 user_id，可展示用户列；仍不返回邮箱，按用户过滤需填用户 UUID / ID。
        </p>
      </div>
    </div>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：未展示伪造数据）
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'order_no', title: '订单号' },
          { key: 'user_id', title: '用户 ID', hideOnMobile: true },
          { key: 'kind', title: '类型', hideOnMobile: true },
          { key: 'amount_micro', title: '应付（元）', numeric: true },
          { key: 'credit_micro', title: '到账（元）', numeric: true },
          { key: 'pay_method', title: '支付方式', hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'created_at', title: '创建时间', hideOnMobile: true },
          { key: 'paid_at', title: '支付时间', hideOnMobile: true },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="没有符合条件的订单"
        row-key="order_no"
        dense
      >
        <template #cell-order_no="{ row }">
          <code class="font-mono text-xs text-text-2">{{ row.order_no }}</code>
        </template>
        <template #cell-user_id="{ row }">
          <span class="font-mono text-[11px] text-text-3">{{ row.user_id ?? '—' }}</span>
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
        <template #cell-paid_at="{ row }">
          <span class="font-mono text-[11px] text-text-3">
            {{ row.paid_at ? String(row.paid_at).slice(0, 19).replace('T', ' ') : '—' }}
          </span>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton
              v-if="row.status !== 'paid' && row.status !== 'refunded'"
              size="sm"
              variant="ghost"
              @click="openCredit(row as unknown as ApiOrder)"
            >
              补单
            </UiButton>
            <UiButton
              v-if="row.status === 'paid'"
              size="sm"
              variant="ghost"
              @click="openRefund(row as unknown as ApiOrder)"
            >
              退款
            </UiButton>
            <span v-if="row.status === 'refunded'" class="text-[11px] text-text-3">已退款</span>
          </div>
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination :page="page" :page-size="pageSize" :total="total" @update:page="value => (page = value)" />
    </div>

    <!-- 补单 -->
    <UiDialog
      v-model:open="creditOpen"
      title="人工补单"
      description="把订单置为已支付并把额度加到用户余额；用于对公转账、线下核账。"
      size="sm"
    >
      <div class="space-y-3">
        <p class="text-[11px] text-text-3">
          订单 <code class="font-mono">{{ creditTarget?.order_no }}</code> · 应付
          {{ creditTarget ? formatMicro(creditTarget.amount_micro) : '—' }} 元
        </p>
        <UiInput v-model="creditForm.credit_yuan" type="number" label="入账金额（元）" hint="默认等于应付金额，可手工调整（如补赠送）" />
        <UiInput v-model="creditForm.remark" label="备注（写审计）" placeholder="例如：对公转账 2026-02-14 到账" />
        <p v-if="creditError" class="text-xs text-danger">{{ creditError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="creditSaving" @click="submitCredit">确认入账</UiButton>
      </template>
    </UiDialog>

    <!-- 退款 -->
    <UiDialog
      v-model:open="refundOpen"
      title="订单退款"
      description="退款会把该订单已入账额度从用户余额扣回，并写审计日志；余额不足时后端会报错。"
      size="sm"
    >
      <div class="space-y-3">
        <p class="text-[11px] text-text-3">
          订单 <code class="font-mono">{{ refundTarget?.order_no }}</code> · 已入账
          {{ refundTarget ? formatMicro(refundTarget.credit_micro) : '—' }} 元
        </p>
        <UiInput v-model="refundRemark" label="退款原因（写审计）" placeholder="例如：用户申请原路退款" />
        <p v-if="refundError" class="text-xs text-danger">{{ refundError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="refundSaving" @click="submitRefund">确认退款</UiButton>
      </template>
    </UiDialog>

    <UiStepUp
      v-model:open="stepUpOpen"
      :loading="stepUpSubmitting"
      :error="stepUpError"
      title="退款需要二次验证"
      description="退款会扣回用户额度且不可撤销。已绑定 TOTP 的账号请输入验证器 6 位动态码；未绑定的账号留空即可。"
      @confirm="stepUp.confirm"
      @update:open="value => { if (!value) stepUp.cancel() }"
    />
  </div>
</template>