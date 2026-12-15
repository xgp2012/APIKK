<script setup lang="ts">
/**
 * 用量明细
 * 接口：GET /v1/usage/logs（分页）、GET /v1/usage/summary
 *
 * 表格列与 usage_logs 字段对应；金额单位为微元，展示时换算为元。
 */
definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()

interface UsageLog {
  id: number | string
  request_id: string
  model_slug: string
  group_name?: string
  is_stream?: number | boolean
  prompt_tokens?: number
  completion_tokens?: number
  cache_read_tokens?: number
  cost?: number
  latency_ms?: number
  created_at?: string
  status?: number
}

const logs = ref<UsageLog[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = 20
const loading = ref(true)
const errorText = ref('')

const summary = ref<{ requests?: number; tokens?: number; cost?: number } | null>(null)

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

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<{ data?: UsageLog[]; total?: number }>('/v1/usage/logs', {
      page: page.value,
      page_size: pageSize,
      range: range.value,
      model: modelFilter.value === 'all' ? undefined : modelFilter.value,
    })
    logs.value = payload.data ?? []
    total.value = payload.total ?? logs.value.length
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '用量数据加载失败'
    logs.value = []
    total.value = 0
  } finally {
    loading.value = false
  }
}

async function loadSummary() {
  try {
    summary.value = await api.get<{ requests?: number; tokens?: number; cost?: number }>('/v1/usage/summary', {
      range: range.value,
    })
  } catch {
    summary.value = null
  }
}

/** 导出：后端生成文件后返回下载地址（异步任务） */
async function exportCsv() {
  try {
    const payload = await api.post<{ url?: string; data?: { url?: string } }>('/v1/usage/logs', {
      format: 'csv',
      range: range.value,
    })
    const url = payload.url ?? payload.data?.url
    if (url) window.open(url, '_blank')
  } catch {
    /* 导出失败静默，用户可重试 */
  }
}

watch([range, modelFilter], () => {
  page.value = 1
  load()
  loadSummary()
})

watch(page, () => load())

onMounted(() => {
  auth.restore().then(() => {
    load()
    loadSummary()
  })
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">用量明细</h1>
        <p class="mt-1 text-xs text-text-2">每条记录对应一次请求，金额为结算后的实际扣费。</p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="outline" @click="exportCsv">导出 CSV</UiButton>
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
      </div>
    </header>

    <!-- 汇总 -->
    <div class="mt-4 grid gap-3 sm:grid-cols-3">
      <UiCard padding="md">
        <p class="text-xs text-text-3">请求数</p>
        <p class="mt-1.5 font-mono text-lg font-semibold tabular-nums text-text">
          {{ (summary?.requests ?? total).toLocaleString('zh-CN') }}
        </p>
      </UiCard>
      <UiCard padding="md">
        <p class="text-xs text-text-3">token 合计</p>
        <p class="mt-1.5 font-mono text-lg font-semibold tabular-nums text-text">
          {{ (summary?.tokens ?? 0).toLocaleString('zh-CN') }}
        </p>
      </UiCard>
      <UiCard padding="md">
        <p class="text-xs text-text-3">费用合计（元）</p>
        <p class="mt-1.5 font-mono text-lg font-semibold tabular-nums text-text">
          {{ formatAmount((summary?.cost ?? 0) / 1_000_000) }}
        </p>
      </UiCard>
    </div>

    <!-- 筛选 -->
    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
      <UiSelect v-model="range" :options="rangeOptions" size="sm" label="时间范围" />
      <UiSelect v-model="modelFilter" :options="modelOptions" size="sm" label="模型" />
      <div class="flex items-end">
        <p class="text-[11px] text-text-3">
          {{ errorText || '筛选条件变化会立即重新查询；分页参数 page / page_size。' }}
        </p>
      </div>
    </div>

    <!-- 明细表 -->
    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'created_at', title: '时间', hideOnMobile: true },
          { key: 'model_slug', title: '模型' },
          { key: 'request_id', title: '请求 ID', hideOnMobile: true },
          { key: 'prompt_tokens', title: '输入', numeric: true },
          { key: 'completion_tokens', title: '输出', numeric: true },
          { key: 'cost', title: '费用（元）', numeric: true },
          { key: 'latency_ms', title: '耗时', numeric: true, hideOnMobile: true },
        ]"
        :rows="logs as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="该时间范围内没有请求"
        dense
      >
        <template #cell-model_slug="{ row }">
          <NuxtLink :to="`/models/${row.model_slug}`" class="font-medium text-text hover:text-primary">
            {{ row.model_slug }}
          </NuxtLink>
        </template>
        <template #cell-request_id="{ row }">
          <code class="font-mono text-[11px] text-text-3">{{ String(row.request_id ?? '').slice(0, 12) }}…</code>
        </template>
        <template #cell-cost="{ row }">
          {{ formatAmount(Number(row.cost ?? 0) / 1_000_000) }}
        </template>
        <template #cell-latency_ms="{ row }">
          {{ row.latency_ms ? `${row.latency_ms} ms` : '—' }}
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination
        :page="page"
        :page-size="pageSize"
        :total="total"
        @update:page="value => (page = value)"
      />
    </div>
  </div>
</template>