<script setup lang="ts">
/**
 * 管理后台 · 发票处理
 *
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET  /admin/invoices?status=&page=&page_size=   → { data: Invoice[], total }
 *   POST /admin/invoices/{id}/issue                 → Invoice
 *
 * 开具入参（invoiceIssueRequest，已核对源码）：
 *   { file_url: "https://.../invoice.pdf", status: "issuing|issued|rejected" }
 *   - status 省略时后端要求必须带 file_url 并置为 issued；
 *   - 这里显式传 status：常规开具选「已开票」并填 file_url，也可先置「开票中」。
 *
 * 字段口径：
 * - amount_micro 为微元，展示统一走 formatMicro；
 * - 列表已返回数字 id / user_id，开具可直接用 id 定位。
 */
import type { AdminInvoice, ApiListResponse } from '~/utils/api-types'
import { formatMicro } from '~/utils/money'

definePageMeta({ layout: 'admin' })

const api = useApi()
const auth = useAuth()
const toast = useToast()
const stepUp = useStepUp()
const { open: stepUpOpen, submitting: stepUpSubmitting, errorText: stepUpError } = stepUp

const STATUS_OPTIONS = [
  { value: '', label: '全部状态' },
  { value: 'applied', label: '待开票' },
  { value: 'issuing', label: '开票中' },
  { value: 'issued', label: '已开票' },
  { value: 'rejected', label: '已驳回' },
]

const STATUS_TEXT: Record<string, string> = {
  applied: '待开票',
  issuing: '开票中',
  issued: '已开票',
  rejected: '已驳回',
}

const ISSUE_STATUS_OPTIONS = [
  { value: 'issuing', label: '开票中（处理中）' },
  { value: 'issued', label: '已开票（完成）' },
  { value: 'rejected', label: '驳回申请' },
]

const statusTone = (status?: string) => {
  if (status === 'issued') return 'emerald' as const
  if (status === 'rejected') return 'rose' as const
  if (status === 'issuing') return 'cyan' as const
  return 'amber' as const
}

const TITLE_TYPE_TEXT: Record<string, string> = {
  personal: '个人',
  company: '企业',
  enterprise: '企业',
}

const rows = ref<AdminInvoice[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref('20')
const loading = ref(true)
const errorText = ref('')
const statusFilter = ref('')

const issueOpen = ref(false)
const issuing = ref(false)
const issueError = ref('')
const issueTarget = ref<AdminInvoice | null>(null)
const issueForm = reactive({ status: 'issued', file_url: '' })

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<ApiListResponse<AdminInvoice>>('/admin/invoices', {
      status: statusFilter.value || undefined,
      page: page.value,
      page_size: Number(pageSize.value) || 20,
    })
    rows.value = payload?.data ?? []
    total.value = payload?.total ?? rows.value.length
  } catch (error) {
    rows.value = []
    total.value = 0
    errorText.value = error instanceof Error ? error.message : '发票列表加载失败'
  } finally {
    loading.value = false
  }
}

function openIssue(row: AdminInvoice) {
  issueTarget.value = row
  issueError.value = ''
  issueForm.status = row.status === 'applied' ? 'issued' : 'issued'
  issueForm.file_url = row.file_url ?? ''
  issueOpen.value = true
}

async function submitIssue() {
  if (!issueTarget.value) return
  issueError.value = ''
  const fileUrl = issueForm.file_url.trim()
  if (fileUrl && !/^https?:\/\//i.test(fileUrl)) {
    issueError.value = '发票文件地址需以 http:// 或 https:// 开头'
    return
  }
  if (issueForm.status === 'issued' && !fileUrl) {
    issueError.value = '置为「已开票」时需填写发票文件地址（file_url）'
    return
  }
  issuing.value = true
  try {
    await stepUp.run(
      headers =>
        api.post<AdminInvoice>(
          `/admin/invoices/${encodeURIComponent(String(issueTarget.value!.id))}/issue`,
          { file_url: fileUrl, status: issueForm.status },
          { headers },
        ),
      async result => {
        toast.success('发票状态已更新', `#${issueTarget.value?.id} → ${
          STATUS_TEXT[String(result?.status ?? '')] ?? result?.status ?? '—'
        }`)
        issueOpen.value = false
        await load()
      },
    )
  } catch (error) {
    issueError.value = error instanceof Error ? error.message : '开具失败'
  } finally {
    issuing.value = false
  }
}

const canIssue = (status: string) => status === 'applied' || status === 'issuing'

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
        <h1 class="text-lg font-semibold tracking-tight text-text">发票处理</h1>
        <p class="mt-1 text-xs text-text-2">
          共 <span class="font-mono tabular-nums text-text-2">{{ total }}</span> 张发票申请；开具时填写发票 PDF 地址，
          状态置为「已开票」即完成，系统会写审计日志。
        </p>
      </div>
      <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
    </header>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <UiSelect v-model="statusFilter" :options="STATUS_OPTIONS" label="发票状态" size="sm" />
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
          仅「待开票 / 开票中」可处理；已开票的记录可在表格中打开发票文件。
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
          { key: 'title', title: '抬头' },
          { key: 'tax_no', title: '税号', hideOnMobile: true },
          { key: 'amount_micro', title: '金额（元）', numeric: true },
          { key: 'email', title: '接收邮箱', hideOnMobile: true },
          { key: 'order_ids', title: '订单', hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'created_at', title: '申请时间', hideOnMobile: true },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="没有符合条件的发票申请"
        row-key="id"
        dense
      >
        <template #cell-id="{ row }"><span class="font-mono text-[11px] text-text-3">#{{ row.id }}</span></template>
        <template #cell-user_id="{ row }">
          <span class="font-mono text-[11px] text-text-2">{{ row.user_id }}</span>
        </template>
        <template #cell-title="{ row }">
          <div class="min-w-0">
            <p class="truncate text-text">{{ row.title || '—' }}</p>
            <p class="text-[11px] text-text-3">{{ TITLE_TYPE_TEXT[String(row.title_type)] ?? row.title_type }}</p>
          </div>
        </template>
        <template #cell-tax_no="{ row }">
          <span class="font-mono text-[11px] text-text-3">{{ row.tax_no || '—' }}</span>
        </template>
        <template #cell-amount_micro="{ row }">
          <span class="font-mono tabular-nums text-text">{{ formatMicro(Number(row.amount_micro)) }}</span>
        </template>
        <template #cell-email="{ row }">
          <span class="truncate text-[11px] text-text-2">{{ row.email || '—' }}</span>
        </template>
        <template #cell-order_ids="{ row }">
          <span
            class="inline-flex items-center rounded-[var(--radius-sm)] bg-surface-2 px-1.5 text-[11px] text-text-3"
            :title="Array.isArray(row.order_ids) ? (row.order_ids as string[]).join(', ') : ''"
          >
            {{ Array.isArray(row.order_ids) ? (row.order_ids as string[]).length : 0 }} 笔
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
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton
              v-if="canIssue(String(row.status))"
              size="sm"
              variant="ghost"
              @click="openIssue(row as unknown as AdminInvoice)"
            >
              开具
            </UiButton>
            <a
              v-else-if="row.file_url"
              :href="String(row.file_url)"
              target="_blank"
              rel="noopener noreferrer"
              class="text-[11px] text-primary hover:underline"
            >
              查看发票
            </a>
            <span v-else class="text-[11px] text-text-3">—</span>
          </div>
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

    <!-- 开具发票 -->
    <UiDialog
      v-model:open="issueOpen"
      title="开具发票"
      description="填写发票文件地址并选择目标状态；「已开票」需提供可访问的文件地址。"
      size="sm"
    >
      <div class="space-y-3">
        <p class="text-[11px] text-text-3">
          申请 <code class="font-mono">#{{ issueTarget?.id }}</code> · 抬头
          {{ issueTarget?.title || '—' }} · 金额
          {{ issueTarget ? formatMicro(issueTarget.amount_micro) : '—' }} 元
        </p>
        <UiSelect v-model="issueForm.status" :options="ISSUE_STATUS_OPTIONS" label="目标状态" />
        <UiInput
          v-model="issueForm.file_url"
          label="发票文件地址（file_url）"
          placeholder="https://.../invoice.pdf"
          hint="需以 http:// 或 https:// 开头；置为已开票时必填"
        />
        <p v-if="issueError" class="text-xs text-danger">{{ issueError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="issuing" @click="submitIssue">确认</UiButton>
      </template>
    </UiDialog>

    <UiStepUp
      v-model:open="stepUpOpen"
      :loading="stepUpSubmitting"
      :error="stepUpError"
      title="开具发票需要二次验证"
      description="开具发票属于敏感操作。已绑定 TOTP 的账号请输入验证器 6 位动态码；未绑定的账号留空即可。"
      @confirm="stepUp.confirm"
      @update:open="value => { if (!value) stepUp.cancel() }"
    />
  </div>
</template>
