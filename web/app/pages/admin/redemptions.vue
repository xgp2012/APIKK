<script setup lang="ts">
/**
 * 管理后台 · 卡密
 *
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET  /admin/redemptions?batch_no=&status=&page=&page_size=   → { data: Redemption[], total }
 *   GET  /admin/redemptions/batch                                → { data: 批次聚合[], total, truncated }
 *   POST /admin/redemptions/batch                                → { batch_no, count, credit_yuan, codes[], codes_notice }
 *   POST /admin/redemptions/{id}/disable                         → Redemption（仅 unused 可禁用）
 *
 * 安全要点：
 * - 库中只存哈希，批量生成的明文 codes 仅在创建响应中出现一次；
 *   页面必须「弹窗展示 + 复制全部 + 下载 .txt」，并明确「仅本次可见」。
 * - 金额字段 credit_micro 为微元，展示统一走 formatMicro；生成时以元文本提交。
 */
import type {
  AdminRedemption,
  AdminRedemptionBatch,
  AdminRedemptionBatchResponse,
  ApiListResponse,
  RedemptionBatchCreatedResponse,
} from '~/utils/api-types'
import { formatMicro, normalizeYuanInput } from '~/utils/money'

definePageMeta({ layout: 'admin' })

const api = useApi()
const auth = useAuth()
const toast = useToast()
const stepUp = useStepUp()
const { open: stepUpOpen, submitting: stepUpSubmitting, errorText: stepUpError } = stepUp

const REDEEM_STATUS_TEXT: Record<string, string> = {
  unused: '未使用',
  used: '已使用',
  disabled: '已禁用',
  expired: '已过期',
}

const redeemTone = (status?: string) => {
  if (status === 'unused') return 'cyan' as const
  if (status === 'used') return 'neutral' as const
  if (status === 'disabled') return 'rose' as const
  return 'amber' as const
}

const CODE_STATUS_OPTIONS = [
  { value: '', label: '全部状态' },
  { value: 'unused', label: '未使用' },
  { value: 'used', label: '已使用' },
  { value: 'disabled', label: '已禁用' },
  { value: 'expired', label: '已过期' },
]

const tab = ref('batch')

/* ---------------- 批次视图 ---------------- */
const batches = ref<AdminRedemptionBatch[]>([])
const batchesTotal = ref(0)
const batchesTruncated = ref(false)
const batchesLoading = ref(true)
const batchesError = ref('')

async function loadBatches() {
  batchesLoading.value = true
  batchesError.value = ''
  try {
    const payload = await api.get<AdminRedemptionBatchResponse>('/admin/redemptions/batch')
    batches.value = payload?.data ?? []
    batchesTotal.value = payload?.total ?? batches.value.length
    batchesTruncated.value = Boolean(payload?.truncated)
  } catch (error) {
    batches.value = []
    batchesTotal.value = 0
    batchesTruncated.value = false
    batchesError.value = error instanceof Error ? error.message : '卡密批次加载失败'
  } finally {
    batchesLoading.value = false
  }
}

/* ---------------- 卡密明细 ---------------- */
const codes = ref<AdminRedemption[]>([])
const codesTotal = ref(0)
const codePage = ref(1)
const codePageSize = ref('20')
const codesLoading = ref(true)
const codesError = ref('')
const codeBatchFilter = ref('')
const codeStatusFilter = ref('')

async function loadCodes() {
  codesLoading.value = true
  codesError.value = ''
  try {
    const payload = await api.get<ApiListResponse<AdminRedemption>>('/admin/redemptions', {
      batch_no: codeBatchFilter.value.trim() || undefined,
      status: codeStatusFilter.value || undefined,
      page: codePage.value,
      page_size: Number(codePageSize.value) || 20,
    })
    codes.value = payload?.data ?? []
    codesTotal.value = payload?.total ?? codes.value.length
  } catch (error) {
    codes.value = []
    codesTotal.value = 0
    codesError.value = error instanceof Error ? error.message : '卡密明细加载失败'
  } finally {
    codesLoading.value = false
  }
}

function submitCodeSearch() {
  codePage.value = 1
  loadCodes()
}

/** 从批次视图跳到明细视图并按批次过滤 */
function viewBatchCodes(batchNo: string) {
  codeBatchFilter.value = batchNo
  codeStatusFilter.value = ''
  codePage.value = 1
  tab.value = 'codes'
  loadCodes()
}

/* ---------------- 生成卡密 ---------------- */
const createOpen = ref(false)
const creating = ref(false)
const createError = ref('')
const createForm = reactive({
  count: '100',
  credit_yuan: '5.00',
  batch_no: '',
  expires_at: '',
})

const created = ref<RedemptionBatchCreatedResponse | null>(null)
const resultOpen = ref(false)

const codesText = computed(() => (created.value?.codes ?? []).join('\n'))

function openCreate() {
  createError.value = ''
  createForm.count = '100'
  createForm.credit_yuan = '5.00'
  createForm.batch_no = ''
  createForm.expires_at = ''
  createOpen.value = true
}

/** 接受 RFC3339 或 datetime-local；非法返回 null，空返回空串 */
function normalizeExpiresAt(raw: string): { ok: boolean; value: string } {
  const v = raw.trim()
  if (!v) return { ok: true, value: '' }
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return { ok: false, value: '' }
  return { ok: true, value: d.toISOString() }
}

async function submitCreate() {
  createError.value = ''
  const count = Number(createForm.count)
  if (!Number.isInteger(count) || count < 1 || count > 5000) {
    createError.value = '数量需为 1–5000 的整数'
    return
  }
  const credit = normalizeYuanInput(createForm.credit_yuan)
  if (!credit) {
    createError.value = '请输入有效的单张面额（元，正数）'
    return
  }
  const expires = normalizeExpiresAt(createForm.expires_at)
  if (!expires.ok) {
    createError.value = '过期时间格式非法（可用 RFC3339，如 2026-12-31T00:00:00Z）'
    return
  }
  creating.value = true
  const body: Record<string, unknown> = { count, credit_yuan: credit }
  if (createForm.batch_no.trim()) body.batch_no = createForm.batch_no.trim()
  if (expires.value) body.expires_at = expires.value
  try {
    await stepUp.run(
      headers => api.post<RedemptionBatchCreatedResponse>('/admin/redemptions/batch', body, { headers }),
      async result => {
        createOpen.value = false
        created.value = result
        resultOpen.value = true
        toast.success('卡密已生成', `批次 ${result?.batch_no ?? '—'} · 共 ${result?.count ?? 0} 张`)
        await loadBatches()
        await loadCodes()
      },
    )
  } catch (error) {
    createError.value = error instanceof Error ? error.message : '生成失败'
  } finally {
    creating.value = false
  }
}

/** 下载明文卡密为 .txt（Blob + URL.createObjectURL，不引入依赖） */
function downloadCodes() {
  const text = codesText.value
  if (!text) return
  const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `卡密-${created.value?.batch_no ?? 'batch'}.txt`
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
  toast.success('已下载卡密文件')
}

/* ---------------- 禁用卡密 ---------------- */
const disabling = ref(0)

async function disableCode(row: AdminRedemption) {
  if (!window.confirm(`禁用卡密 ${row.code_prefix}…（批次 ${row.batch_no}）？此操作不可撤销。`)) return
  disabling.value = row.id
  try {
    await stepUp.run(
      headers =>
        api.post<AdminRedemption>(
          `/admin/redemptions/${encodeURIComponent(String(row.id))}/disable`,
          {},
          { headers },
        ),
      async () => {
        toast.success('卡密已禁用', row.code_prefix)
        await loadCodes()
        await loadBatches()
      },
    )
  } catch (error) {
    toast.error('禁用失败', error instanceof Error ? error.message : undefined)
  } finally {
    disabling.value = 0
  }
}

watch([codeStatusFilter, codePageSize], () => {
  codePage.value = 1
  loadCodes()
})
watch(codePage, () => loadCodes())

onMounted(async () => {
  await auth.restore()
  await Promise.all([loadBatches(), loadCodes()])
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">卡密管理</h1>
        <p class="mt-1 text-xs text-text-2">
          批次视图按批次聚合计 <span class="font-mono tabular-nums text-text-2">{{ batchesTotal }}</span> 个批次；
          生成后明文卡密仅本次可见，请立即下载保存（库中只存哈希）。
        </p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="outline" @click="openCreate">生成卡密</UiButton>
        <UiButton
          size="sm"
          variant="ghost"
          :loading="tab === 'batch' ? batchesLoading : codesLoading"
          @click="tab === 'batch' ? loadBatches() : loadCodes()"
        >
          刷新
        </UiButton>
      </div>
    </header>

    <div class="mt-4">
      <UiTabs
        v-model="tab"
        :items="[
          { value: 'batch', label: '批次视图' },
          { value: 'codes', label: '卡密明细' },
        ]"
      >
        <!-- 批次视图 -->
        <template #panel-batch>
          <div
            v-if="batchesError"
            class="mb-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
          >
            {{ batchesError }}（未展示伪造数据）
          </div>
          <p v-if="batchesTruncated" class="mb-3 text-[11px] text-tone-amber">
            批次聚合仅扫描最近 2000 条卡密，较早批次可能未在此列出；可按批次号在「卡密明细」中检索。
          </p>
          <UiTable
            :columns="[
              { key: 'batch_no', title: '批次号' },
              { key: 'total', title: '总数', numeric: true },
              { key: 'unused', title: '未用', numeric: true },
              { key: 'used', title: '已用', numeric: true },
              { key: 'disabled', title: '禁用', numeric: true, hideOnMobile: true },
              { key: 'credit_yuan', title: '单张面额（元）', numeric: true },
              { key: 'created_at', title: '创建时间', hideOnMobile: true },
              { key: 'actions', title: '操作', align: 'right' },
            ]"
            :rows="batches as unknown as Record<string, unknown>[]"
            :loading="batchesLoading"
            empty-text="还没有生成过卡密批次"
            row-key="batch_no"
            dense
          >
            <template #cell-batch_no="{ row }">
              <code class="font-mono text-xs text-text-2">{{ row.batch_no }}</code>
            </template>
            <template #cell-credit_yuan="{ row }">
              <span class="font-mono tabular-nums text-text">{{ row.credit_yuan }}</span>
            </template>
            <template #cell-created_at="{ row }">
              <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
            </template>
            <template #cell-actions="{ row }">
              <div class="flex justify-end">
                <UiButton size="sm" variant="ghost" @click="viewBatchCodes(String(row.batch_no))">明细</UiButton>
              </div>
            </template>
          </UiTable>
        </template>

        <!-- 卡密明细 -->
        <template #panel-codes>
          <div class="mb-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div class="flex items-end gap-2">
              <UiInput v-model="codeBatchFilter" label="批次号" size="sm" placeholder="按批次号检索" @enter="submitCodeSearch" />
              <UiButton size="sm" variant="outline" @click="submitCodeSearch">查询</UiButton>
            </div>
            <UiSelect v-model="codeStatusFilter" :options="CODE_STATUS_OPTIONS" label="状态" size="sm" />
            <UiSelect
              v-model="codePageSize"
              :options="[
                { value: '20', label: '每页 20' },
                { value: '50', label: '每页 50' },
                { value: '100', label: '每页 100' },
              ]"
              label="每页条数"
              size="sm"
            />
            <div class="flex items-end">
              <p class="text-[11px] leading-relaxed text-text-3">仅「未使用」的卡密可禁用。</p>
            </div>
          </div>

          <div
            v-if="codesError"
            class="mb-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
          >
            {{ codesError }}（未展示伪造数据）
          </div>

          <UiTable
            :columns="[
              { key: 'id', title: '编号', width: '72px' },
              { key: 'code_prefix', title: '卡密前缀' },
              { key: 'batch_no', title: '批次号', hideOnMobile: true },
              { key: 'credit_micro', title: '面额（元）', numeric: true },
              { key: 'status', title: '状态' },
              { key: 'used_at', title: '使用时间', hideOnMobile: true },
              { key: 'expires_at', title: '过期时间', hideOnMobile: true },
              { key: 'created_at', title: '创建时间', hideOnMobile: true },
              { key: 'actions', title: '操作', align: 'right' },
            ]"
            :rows="codes as unknown as Record<string, unknown>[]"
            :loading="codesLoading"
            empty-text="没有符合条件的卡密"
            row-key="id"
            dense
          >
            <template #cell-id="{ row }"><span class="font-mono text-[11px] text-text-3">#{{ row.id }}</span></template>
            <template #cell-code_prefix="{ row }">
              <code class="font-mono text-xs text-text">{{ row.code_prefix }}…</code>
            </template>
            <template #cell-batch_no="{ row }">
              <code class="font-mono text-[11px] text-text-3">{{ row.batch_no }}</code>
            </template>
            <template #cell-credit_micro="{ row }">
              <span class="font-mono tabular-nums text-text">{{ formatMicro(Number(row.credit_micro)) }}</span>
            </template>
            <template #cell-status="{ row }">
              <UiBadge :tone="redeemTone(String(row.status))">
                {{ REDEEM_STATUS_TEXT[String(row.status)] ?? row.status }}
              </UiBadge>
            </template>
            <template #cell-used_at="{ row }">
              <span class="font-mono text-[11px] text-text-3">
                {{ row.used_at ? String(row.used_at).slice(0, 19).replace('T', ' ') : '—' }}
              </span>
            </template>
            <template #cell-expires_at="{ row }">
              <span class="font-mono text-[11px] text-text-3">
                {{ row.expires_at ? String(row.expires_at).slice(0, 19).replace('T', ' ') : '长期有效' }}
              </span>
            </template>
            <template #cell-created_at="{ row }">
              <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
            </template>
            <template #cell-actions="{ row }">
              <div class="flex justify-end">
                <UiButton
                  v-if="String(row.status) === 'unused'"
                  size="sm"
                  variant="ghost"
                  :loading="disabling === Number(row.id)"
                  @click="disableCode(row as unknown as AdminRedemption)"
                >
                  禁用
                </UiButton>
                <span v-else class="text-[11px] text-text-3">—</span>
              </div>
            </template>
          </UiTable>

          <div class="mt-4">
            <UiPagination
              :page="codePage"
              :page-size="Number(codePageSize) || 20"
              :total="codesTotal"
              @update:page="value => (codePage = value)"
            />
          </div>
        </template>
      </UiTabs>
    </div>

    <!-- 生成卡密 -->
    <UiDialog
      v-model:open="createOpen"
      title="批量生成卡密"
      description="生成后明文卡密仅在结果弹窗中出现一次，库中只保存哈希；请立即复制或下载保存。"
      size="sm"
    >
      <div class="space-y-3">
        <UiInput v-model="createForm.count" type="number" label="数量（1–5000）" placeholder="100" />
        <UiInput v-model="createForm.credit_yuan" label="单张面额（元）" placeholder="5.00" hint="提交为 credit_yuan 文本，后端换算微元记账" />
        <UiInput v-model="createForm.batch_no" label="批次号（可选）" placeholder="留空则后端自动生成" />
        <UiInput
          v-model="createForm.expires_at"
          label="过期时间（可选）"
          placeholder="2026-12-31T00:00:00Z"
          hint="RFC3339 或 2026-12-31T00:00；留空表示长期有效"
        />
        <p v-if="createError" class="text-xs text-danger">{{ createError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="creating" @click="submitCreate">生成</UiButton>
      </template>
    </UiDialog>

    <!-- 明文卡密结果 -->
    <UiDialog
      v-model:open="resultOpen"
      title="卡密已生成（仅本次可见）"
      description="请立即复制或下载保存；关闭后无法再次查看明文，库中只保存哈希。"
      size="lg"
    >
      <div class="space-y-3">
        <div class="grid gap-2 sm:grid-cols-3">
          <div class="rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <p class="text-[11px] text-text-3">批次号</p>
            <p class="mt-1 font-mono text-xs text-text">{{ created?.batch_no ?? '—' }}</p>
          </div>
          <div class="rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <p class="text-[11px] text-text-3">数量</p>
            <p class="mt-1 font-mono text-sm text-text">{{ created?.count ?? 0 }} 张</p>
          </div>
          <div class="rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <p class="text-[11px] text-text-3">单张面额（元）</p>
            <p class="mt-1 font-mono text-sm text-text">{{ created?.credit_yuan ?? '—' }}</p>
          </div>
        </div>

        <div class="rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-[11px] text-tone-amber">
          {{ created?.codes_notice || '明文卡密仅在本响应中出现一次，请立即导出保存。' }}
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <UiCopyButton :text="codesText" label="复制全部" size="md" />
          <UiButton size="sm" variant="outline" @click="downloadCodes">下载 .txt</UiButton>
        </div>

        <textarea
          readonly
          :value="codesText"
          rows="10"
          class="w-full resize-y rounded-[var(--radius)] border border-border bg-surface-2 p-3 font-mono text-[12px] leading-relaxed text-text-2 focus:outline-none"
          aria-label="明文卡密列表"
        />
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" @click="close">我已保存</UiButton>
      </template>
    </UiDialog>

    <UiStepUp
      v-model:open="stepUpOpen"
      :loading="stepUpSubmitting"
      :error="stepUpError"
      title="敏感操作二次验证"
      description="批量生成 / 禁用卡密属于敏感操作。已绑定 TOTP 的账号请输入验证器 6 位动态码；未绑定的账号留空即可。"
      @confirm="stepUp.confirm"
      @update:open="value => { if (!value) stepUp.cancel() }"
    />
  </div>
</template>
