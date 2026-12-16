<script setup lang="ts">
/**
 * 管理后台 · 审计日志
 *
 * 接口（internal/httpapi/audit_handlers.go）：
 *   GET /admin/audit-logs?page=&page_size=&action=&actor_id=
 *       → { data: AuditLog[], total, page, page_size, filtered }
 *
 * 字段口径：
 * - 无 user_agent 字段；actor_id 为 null 表示系统任务（显示「系统任务」）；
 * - filtered=false 表示后端审计仓储不支持过滤，退化为全量倒序分页 —— 此时明确提示「筛选未生效」，不静默。
 */
import type { AdminAuditLog, AdminAuditLogsResponse } from '~/utils/api-types'

definePageMeta({ layout: 'admin' })

const api = useApi()
const auth = useAuth()

const ACTION_TEXT: Record<string, string> = {
  'pay.order_paid': '订单支付',
  'admin.order_credit': '人工补单',
  'admin.order_refund': '订单退款',
  'order.close': '订单关闭',
  'reconcile.usage_diff': '用量对账差异',
  'auth.step_up_issued': '二次验证签发',
  'admin.withdrawal_approve': '提现通过',
  'admin.withdrawal_reject': '提现驳回',
  'admin.invoice_issue': '发票开具',
  'admin.redemption_batch': '批量生成卡密',
  'admin.redemption_disable': '禁用卡密',
  'admin.user_delete': '删除用户',
  'admin.patch_settings': '修改系统设置',
}

const rows = ref<AdminAuditLog[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref('50')
const loading = ref(true)
const errorText = ref('')
const filteredFlag = ref(true)

const actionFilter = ref('')
const actorFilter = ref('')

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<AdminAuditLogsResponse>('/admin/audit-logs', {
      action: actionFilter.value.trim() || undefined,
      actor_id: actorFilter.value.trim() || undefined,
      page: page.value,
      page_size: Number(pageSize.value) || 50,
    })
    rows.value = payload?.data ?? []
    total.value = payload?.total ?? rows.value.length
    filteredFlag.value = payload?.filtered !== false
  } catch (error) {
    rows.value = []
    total.value = 0
    filteredFlag.value = true
    errorText.value = error instanceof Error ? error.message : '审计日志加载失败'
  } finally {
    loading.value = false
  }
}

function submitSearch() {
  const raw = actorFilter.value.trim()
  if (raw && !/^\d+$/.test(raw)) {
    errorText.value = 'actor_id 必须是数字（用户 ID）'
    return
  }
  page.value = 1
  load()
}

/** 详情是 JSON 文本：非法/过长时截断展示，完整内容放 title */
function detailText(raw: unknown): string {
  const text = String(raw ?? '')
  if (!text) return '—'
  return text.length > 90 ? `${text.slice(0, 90)}…` : text
}

watch([pageSize], () => {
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
        <h1 class="text-lg font-semibold tracking-tight text-text">审计日志</h1>
        <p class="mt-1 text-xs text-text-2">
          共 <span class="font-mono tabular-nums text-text-2">{{ total }}</span> 条审计记录，只读；系统任务（actor_id 为空）显示为「系统任务」。
        </p>
      </div>
      <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
    </header>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <div class="flex items-end gap-2 lg:col-span-2">
        <UiInput v-model="actionFilter" label="按动作过滤" size="sm" placeholder="如 admin.order_refund" @enter="submitSearch" />
        <UiButton size="sm" variant="outline" @click="submitSearch">查询</UiButton>
      </div>
      <UiInput v-model="actorFilter" label="操作者 ID" size="sm" placeholder="数字，留空为全部" @enter="submitSearch" />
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
    </div>

    <p v-if="!filteredFlag" class="mt-3 rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-xs text-tone-amber">
      筛选未生效：后端审计仓储当前不支持按动作 / 操作者过滤，已退化为全量倒序分页。接入过滤能力后本提示会消失。
    </p>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'created_at', title: '时间', hideOnMobile: true },
          { key: 'actor_id', title: '操作者' },
          { key: 'action', title: '动作' },
          { key: 'target', title: '对象', hideOnMobile: true },
          { key: 'ip', title: 'IP', hideOnMobile: true },
          { key: 'detail', title: '详情' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="没有符合条件的审计记录"
        row-key="id"
        dense
      >
        <template #cell-created_at="{ row }">
          <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
        </template>
        <template #cell-actor_id="{ row }">
          <UiBadge v-if="row.actor_id === null || row.actor_id === undefined" tone="neutral">系统任务</UiBadge>
          <span v-else class="font-mono text-[11px] text-text-2">用户 #{{ row.actor_id }}</span>
        </template>
        <template #cell-action="{ row }">
          <div class="min-w-0">
            <p class="text-xs text-text">{{ ACTION_TEXT[String(row.action)] ?? String(row.action) }}</p>
            <code class="font-mono text-[10px] text-text-3">{{ row.action }}</code>
          </div>
        </template>
        <template #cell-target="{ row }">
          <code class="block max-w-[14rem] truncate font-mono text-[11px] text-text-2" :title="String(row.target ?? '')">
            {{ row.target || '—' }}
          </code>
        </template>
        <template #cell-ip="{ row }">
          <span class="font-mono text-[11px] text-text-3">{{ row.ip || '—' }}</span>
        </template>
        <template #cell-detail="{ row }">
          <span class="block max-w-[20rem] truncate text-[11px] text-text-3" :title="String(row.detail ?? '')">
            {{ detailText(row.detail) }}
          </span>
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination
        :page="page"
        :page-size="Number(pageSize) || 50"
        :total="total"
        @update:page="value => (page = value)"
      />
    </div>
  </div>
</template>
