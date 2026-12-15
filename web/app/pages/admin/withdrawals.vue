<script setup lang="ts">
/**
 * 管理后台 · 提现审核
 *
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET  /admin/withdrawals?status=&page=&page_size=       → { data: Withdrawal[], total }
 *   POST /admin/withdrawals/{id}/approve                    → Withdrawal（需 step-up，root 直通）
 *   POST /admin/withdrawals/{id}/reject                     → Withdrawal（需 step-up，root 直通）
 *
 * 字段口径：
 * - 金额 amount_micro 为微元，展示时统一走 formatMicro（元）；
 * - 列表已返回数字 id / user_id，因此审批可直接用 id 定位（不再有「接口缺 id」占位）。
 * - 审批请求体后端不解析（handler 不 decode body），这里发送空对象即可。
 */
import type { AdminWithdrawal, ApiListResponse } from '~/utils/api-types'
import { formatMicro } from '~/utils/money'

definePageMeta({ layout: 'admin' })

const api = useApi()
const auth = useAuth()
const toast = useToast()
const stepUp = useStepUp()
const { open: stepUpOpen, submitting: stepUpSubmitting, errorText: stepUpError } = stepUp

const STATUS_OPTIONS = [
  { value: '', label: '全部状态' },
  { value: 'applied', label: '待审核' },
  { value: 'approved', label: '已通过' },
  { value: 'paid', label: '已打款' },
  { value: 'rejected', label: '已驳回' },
]

const STATUS_TEXT: Record<string, string> = {
  applied: '待审核',
  approved: '已通过',
  paid: '已打款',
  rejected: '已驳回',
}

const statusTone = (status?: string) => {
  if (status === 'paid') return 'emerald' as const
  if (status === 'rejected') return 'rose' as const
  if (status === 'approved') return 'cyan' as const
  return 'amber' as const
}

const rows = ref<AdminWithdrawal[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref('20')
const loading = ref(true)
const errorText = ref('')
const statusFilter = ref('')

/** 正在审批的提现 id（0 表示空闲），用于按钮 loading */
const reviewing = ref(0)

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<ApiListResponse<AdminWithdrawal>>('/admin/withdrawals', {
      status: statusFilter.value || undefined,
      page: page.value,
      page_size: Number(pageSize.value) || 20,
    })
    rows.value = payload?.data ?? []
    total.value = payload?.total ?? rows.value.length
  } catch (error) {
    rows.value = []
    total.value = 0
    errorText.value = error instanceof Error ? error.message : '提现列表加载失败'
  } finally {
    loading.value = false
  }
}

/** 审批：approve=true 通过，false 驳回；命中 403 时由 stepUp 弹码后自动重放 */
async function review(row: AdminWithdrawal, approve: boolean) {
  reviewing.value = row.id
  try {
    await stepUp.run(
      headers =>
        api.post<AdminWithdrawal>(
          `/admin/withdrawals/${encodeURIComponent(String(row.id))}/${approve ? 'approve' : 'reject'}`,
          {},
          { headers },
        ),
      async result => {
        toast.success(approve ? '已通过提现' : '已驳回提现', `#${row.id} 当前状态：${
          STATUS_TEXT[String(result?.status ?? '')] ?? result?.status ?? '—'
        }`)
        await load()
      },
    )
  } catch (error) {
    toast.error(approve ? '审批失败' : '驳回失败', error instanceof Error ? error.message : undefined)
  } finally {
    reviewing.value = 0
  }
}

const canReview = (status: string) => status === 'applied' || status === 'approved'

watch([statusFilter, pageSize], () => {
  page.value = 1
  load()
})
watch(page, () => load())

onMounted(async () => {
  await auth.restore()
  await load()
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">提现审核</h1>
        <p class="mt-1 text-xs text-text-2">
          共 <span class="font-mono tabular-nums text-text-2">{{ total }}</span> 笔提现；通过后由运营线下打款，
          审批会写审计日志（需 step-up，root 直通）。
        </p>
      </div>
      <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
    </header>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <UiSelect v-model="statusFilter" :options="STATUS_OPTIONS" label="提现状态" size="sm" />
      <UiSelect
        v-model="pageSize"
        :options="[
          { value: '20', label: '每页 20' },
          { value: '50', label: '每页 50' },
          { value: '100', label: '每页 100' },
        ]"
        label="每页条数"
        size="sm"
      />
      <div class="flex items-end sm:col-span-2">
        <p class="text-[11px] leading-relaxed text-text-3">
          审批「通过」会把申请置为已通过，「驳回」置为已驳回；仅待审核 / 已通过状态可操作。
        </p>
      </div>
    </div>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（未展示伪造数据）
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'id', title: '编号', width: '72px' },
          { key: 'user_id', title: '用户 ID', hideOnMobile: true },
          { key: 'amount_micro', title: '金额（元）', numeric: true },
          { key: 'method', title: '提现方式', hideOnMobile: true },
          { key: 'account_info', title: '收款账户' },
          { key: 'status', title: '状态' },
          { key: 'created_at', title: '申请时间', hideOnMobile: true },
          { key: 'reviewed_at', title: '审核时间', hideOnMobile: true },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="没有符合条件的提现申请"
        row-key="id"
        dense
      >
        <template #cell-id="{ row }"><span class="font-mono text-[11px] text-text-3">#{{ row.id }}</span></template>
        <template #cell-user_id="{ row }">
          <span class="font-mono text-[11px] text-text-2">{{ row.user_id }}</span>
        </template>
        <template #cell-amount_micro="{ row }">
          <span class="font-mono tabular-nums text-text">{{ formatMicro(Number(row.amount_micro)) }}</span>
        </template>
        <template #cell-account_info="{ row }">
          <span class="block max-w-[16rem] truncate" :title="String(row.account_info ?? '')">
            {{ row.account_info || '—' }}
          </span>
        </template>
        <template #cell-status="{ row }">
          <UiBadge :tone="statusTone(String(row.status))">
            {{ STATUS_TEXT[String(row.status)] ?? row.status }}
          </UiBadge>
        </template>
        <template #cell-created_at="{ row }">
          <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
        </template>
        <template #cell-reviewed_at="{ row }">
          <span class="font-mono text-[11px] text-text-3">
            {{ row.reviewed_at ? String(row.reviewed_at).slice(0, 19).replace('T', ' ') : '—' }}
          </span>
        </template>
        <template #cell-actions="{ row }">
          <div v-if="canReview(String(row.status))" class="flex justify-end gap-1">
            <UiButton
              size="sm"
              variant="ghost"
              :loading="reviewing === Number(row.id)"
              @click="review(row as unknown as AdminWithdrawal, true)"
            >
              通过
            </UiButton>
            <UiButton
              size="sm"
              variant="ghost"
              :disabled="reviewing === Number(row.id)"
              @click="review(row as unknown as AdminWithdrawal, false)"
            >
              驳回
            </UiButton>
          </div>
          <span v-else class="text-[11px] text-text-3">—</span>
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination
        :page="page"
        :page-size="Number(pageSize) || 20"
        :total="total"
        @update:page="value => (page = value)"
      />
    </div>

    <UiStepUp
      v-model:open="stepUpOpen"
      :loading="stepUpSubmitting"
      :error="stepUpError"
      title="提现审批需要二次验证"
      description="审批提现属于敏感操作。已绑定 TOTP 的账号请输入验证器 6 位动态码；未绑定的账号留空即可。"
      @confirm="stepUp.confirm"
      @update:open="value => { if (!value) stepUp.cancel() }"
    />
  </div>
</template>
