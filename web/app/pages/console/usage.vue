<script setup lang="ts">
/**
 * 控制台 · 用量明细
 * 接口（internal/httpapi/usage_handlers.go）：
 *   GET /usage/logs    ?page&page_size&from&to&model&token_id&only_error → { data: UsageLog[], total }
 *   GET /usage/summary ?from&to&model&token_id                            → { summary, from, to, cost_yuan, micro_per_yuan }
 *
 * 金额一律微元（cost_micro），展示时换算成元。
 * 时间参数后端接受 RFC3339 或 YYYY-MM-DD（按 UTC 日界解析）。
 */
import type { ApiListResponse, UsageLog, UsageSummary, UsageSummaryResponse } from '~/utils/api-types'
import { formatCount, formatMicro } from '~/utils/money'

definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()
const config = useRuntimeConfig()

const logs = ref<UsageLog[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = 20
const loading = ref(true)
const errorText = ref('')

const summary = ref<UsageSummary | null>(null)
const summaryError = ref('')

const range = ref('7d')
const modelFilter = ref('all')

const rangeOptions = [
  { value: '1d', label: '今天' },
  { value: '7d', label: '近 7 天' },
  { value: '30d', label: '近 30 天' },
  { value: 'all', label: '全部' },
]

const modelOptions = computed(() => [
  { value: 'all', label: '全部模型' },
  ...CATALOG.map(m => ({ value: m.slug, label: m.name })),
])

/** 日期 → 'YYYY-MM-DD'（后端按 UTC 日界解析，避免时区偏移） */
function dateOffset(daysAgo: number): string {
  const d = new Date()
  d.setDate(d.getDate() - daysAgo)
  return d.toISOString().slice(0, 10)
}

/** 把时间范围下拉框翻译成后端接受的 from */
function rangeFrom(value: string): string | undefined {
  if (value === '1d') return dateOffset(0)
  if (value === '7d') return dateOffset(6)
  if (value === '30d') return dateOffset(29)
  return undefined
}

function queryParams() {
  return {
    from: rangeFrom(range.value),
    model: modelFilter.value === 'all' ? undefined : modelFilter.value,
  }
}

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<ApiListResponse<UsageLog>>('/usage/logs', {
      ...queryParams(),
      page: page.value,
      page_size: pageSize,
    })
    logs.value = payload?.data ?? []
    total.value = payload?.total ?? logs.value.length
  } catch (error) {
    logs.value = []
    total.value = 0
    errorText.value = error instanceof Error ? error.message : '用量数据加载失败'
  } finally {
    loading.value = false
  }
}

async function loadSummary() {
  summaryError.value = ''
  try {
    const payload = await api.get<UsageSummaryResponse>('/usage/summary', queryParams())
    summary.value = payload?.summary ?? null
  } catch (error) {
    summary.value = null
    summaryError.value = error instanceof Error ? error.message : '用量汇总加载失败'
  }
}

/** 导出中状态（按钮 loading） */
const exporting = ref(false)

/** 从 Content-Disposition 解析文件名；解析不到返回空串 */
function filenameFromDisposition(disposition: string | null): string {
  if (!disposition) return ''
  // 优先 filename*=UTF-8''xxx，其次 filename="xxx"
  const star = /filename\*=(?:UTF-8'')?"?([^";]+)"?/i.exec(disposition)
  if (star?.[1]) {
    try {
      return decodeURIComponent(star[1].trim())
    } catch {
      return star[1].trim()
    }
  }
  const plain = /filename="?([^";]+)"?/i.exec(disposition)
  return plain?.[1]?.trim() ?? ''
}

/** 按 HTTP 状态码给出中文 Toast 提示 */
function exportStatusMessage(status: number): string {
  if (status === 400) return '导出参数无效，请调整时间范围或模型后重试'
  if (status === 401) return '登录已失效，请重新登录后再导出'
  if (status === 403) return '没有导出权限'
  if (status === 404) return '导出接口不可用'
  if (status === 429) return '导出过于频繁，请稍后再试'
  if (status >= 500) return '服务端导出失败，请稍后重试'
  return `导出失败（HTTP ${status}）`
}

/**
 * 导出 CSV：GET /usage/export?from=&to=&model= 返回 text/csv 附件流。
 * 用原生 fetch 带 Bearer 访问（不走 useApi 的 JSON 解析），res.blob() → createObjectURL 触发下载。
 */
async function exportCsv() {
  if (exporting.value) return
  exporting.value = true
  try {
    const params = new URLSearchParams()
    const from = rangeFrom(range.value)
    if (from) params.set('from', from)
    const model = modelFilter.value === 'all' ? '' : modelFilter.value
    if (model) params.set('model', model)

    const token = await auth.ensureAccessToken()
    const base = String(config.public.apiBase || '/api/v1').replace(/\/+$/, '')
    const res = await fetch(`${base}/usage/export?${params.toString()}`, {
      method: 'GET',
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })

    if (!res.ok) {
      toast.error('导出失败', exportStatusMessage(res.status))
      return
    }

    const blob = await res.blob()
    const stamp = new Date().toISOString().slice(0, 10)
    const filename = filenameFromDisposition(res.headers.get('content-disposition')) || `gatehub-usage-${stamp}.csv`
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = filename
    document.body.appendChild(link)
    link.click()
    link.remove()
    URL.revokeObjectURL(url)
    toast.success('已开始下载', filename)
  } catch (error) {
    toast.error('导出失败', error instanceof Error ? error.message : '网络异常，请稍后重试')
  } finally {
    exporting.value = false
  }
}

const statusCell = (row: Record<string, unknown>) => {
  const code = Number(row.status_code ?? 0)
  if (code && code >= 200 && code < 400) return { label: String(code), tone: 'emerald' as const }
  if (row.error_code) return { label: String(row.error_code), tone: 'rose' as const }
  if (code) return { label: String(code), tone: 'amber' as const }
  return { label: '—', tone: 'neutral' as const }
}

watch([range, modelFilter], () => {
  page.value = 1
  load()
  loadSummary()
})

watch(page, () => load())

onMounted(async () => {
  await auth.restore()
  await Promise.all([load(), loadSummary()])
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">用量明细</h1>
        <p class="mt-1 text-xs text-text-2">每条记录对应一次请求；金额为结算后的实际扣费（微元记账）。</p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="outline" :loading="exporting" @click="exportCsv">导出 CSV</UiButton>
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load(); loadSummary()">刷新</UiButton>
      </div>
    </header>

    <!-- 汇总 -->
    <div class="mt-4 grid gap-3 sm:grid-cols-4">
      <UiCard padding="md">
        <p class="text-xs text-text-3">请求数</p>
        <p class="mt-1.5 font-mono text-lg font-semibold tabular-nums text-text">
          <UiSkeleton v-if="loading" width="70px" height="20px" />
          <span v-else>{{ summary ? formatCount(summary.requests) : '—' }}</span>
        </p>
      </UiCard>
      <UiCard padding="md">
        <p class="text-xs text-text-3">token 合计</p>
        <p class="mt-1.5 font-mono text-lg font-semibold tabular-nums text-text">
          <UiSkeleton v-if="loading" width="70px" height="20px" />
          <span v-else>{{ summary ? formatCount(summary.total_tokens) : '—' }}</span>
        </p>
        <p v-if="summary" class="mt-1 text-[11px] text-text-3">
          输入 {{ formatCount(summary.prompt_tokens) }} / 输出 {{ formatCount(summary.completion_tokens) }}
        </p>
      </UiCard>
      <UiCard padding="md">
        <p class="text-xs text-text-3">费用合计（元）</p>
        <p class="mt-1.5 font-mono text-lg font-semibold tabular-nums text-text">
          <UiSkeleton v-if="loading" width="70px" height="20px" />
          <span v-else>{{ summary ? formatMicro(summary.cost_micro) : '—' }}</span>
        </p>
      </UiCard>
      <UiCard padding="md">
        <p class="text-xs text-text-3">失败请求</p>
        <p class="mt-1.5 font-mono text-lg font-semibold tabular-nums text-text">
          <UiSkeleton v-if="loading" width="70px" height="20px" />
          <span v-else>{{ summary ? formatCount(summary.errors) : '—' }}</span>
        </p>
        <p class="mt-1 text-[11px] text-text-3">5xx / 上游错误计入</p>
      </UiCard>
    </div>

    <p v-if="summaryError" class="mt-2 text-[11px] text-tone-amber">用量汇总不可用：{{ summaryError }}</p>

    <!-- 筛选 -->
    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
      <UiSelect v-model="range" :options="rangeOptions" size="sm" label="时间范围" />
      <UiSelect v-model="modelFilter" :options="modelOptions" size="sm" label="模型" />
      <div class="flex items-end">
        <p class="text-[11px] text-text-3">
          {{ errorText || '筛选变化立即重新查询；分页参数 page / page_size（每页 20 条）。' }}
        </p>
      </div>
    </div>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：表格为空，未展示伪造数据）
    </div>

    <!-- 明细表 -->
    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'created_at', title: '时间', hideOnMobile: true },
          { key: 'model_slug', title: '模型' },
          { key: 'group', title: '分组', hideOnMobile: true },
          { key: 'request_id', title: '请求 ID', hideOnMobile: true },
          { key: 'prompt_tokens', title: '输入', numeric: true },
          { key: 'completion_tokens', title: '输出', numeric: true },
          { key: 'cost_micro', title: '费用（元）', numeric: true },
          { key: 'status', title: '状态' },
          { key: 'latency_ms', title: '耗时', numeric: true, hideOnMobile: true },
        ]"
        :rows="logs as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="该时间范围内没有请求"
        row-key="request_id"
        dense
      >
        <template #cell-created_at="{ row }">
          <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
        </template>
        <template #cell-model_slug="{ row }">
          <code class="font-mono text-xs text-text">{{ row.model_slug }}</code>
        </template>
        <template #cell-request_id="{ row }">
          <code class="font-mono text-[11px] text-text-3" :title="String(row.request_id ?? '')">
            {{ String(row.request_id ?? '').slice(0, 12) }}…
          </code>
        </template>
        <template #cell-cost_micro="{ row }">{{ formatMicro(Number(row.cost_micro ?? 0)) }}</template>
        <template #cell-status="{ row }">
          <UiBadge :tone="statusCell(row).tone">{{ statusCell(row).label }}</UiBadge>
        </template>
        <template #cell-latency_ms="{ row }">
          {{ Number(row.latency_ms) ? `${row.latency_ms} ms` : '—' }}
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination :page="page" :page-size="pageSize" :total="total" @update:page="value => (page = value)" />
    </div>
  </div>
</template>