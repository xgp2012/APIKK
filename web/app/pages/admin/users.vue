<script setup lang="ts">
/**
 * 管理后台 · 用户管理
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET   /admin/users              ?keyword&role&group&status&page&page_size → { data: User[], total }
 *   GET   /admin/users/{id}         → { user, tokens, recent_orders, orders_total }（id 为用户 UUID）
 *   PATCH /admin/users/{id}         { status?, group?, role?, quota_delta_yuan? } → User
 *   DELETE /admin/users/{id}        → 204（软删，前端暂不提供入口）
 *
 * 字段注意：
 * - 余额 / 消耗都是微元（quota_available / quota_consumed）；
 * - 额度调整用 quota_delta_yuan（元，字符串或数字，正数加、负数扣），不是旧的 quota_delta；
 * - role 变更仅 root 可做（后端对 admin 直接 403）。
 */
import type { AdminUserDetailResponse, ApiListResponse, ApiUser } from '~/utils/api-types'
import { formatMicro } from '~/utils/money'

definePageMeta({ layout: 'admin' })

const api = useApi()
const auth = useAuth()
const toast = useToast()

const USER_STATUS: Record<number, { label: string; tone: 'emerald' | 'amber' | 'rose' }> = {
  1: { label: '正常', tone: 'emerald' },
  2: { label: '已封禁', tone: 'rose' },
  3: { label: '欠费', tone: 'amber' },
  9: { label: '已删除', tone: 'rose' },
}

const STATUS_OPTIONS = [
  { value: '', label: '全部状态' },
  { value: '1', label: '正常' },
  { value: '2', label: '已封禁' },
  { value: '3', label: '欠费' },
  { value: '9', label: '已删除' },
]

const ROLE_OPTIONS = [
  { value: '', label: '全部角色' },
  { value: 'user', label: 'user' },
  { value: 'admin', label: 'admin' },
  { value: 'root', label: 'root' },
]

const EDIT_STATUS_OPTIONS = [
  { value: '1', label: '正常' },
  { value: '2', label: '封禁' },
  { value: '3', label: '欠费' },
]

const EDIT_ROLE_OPTIONS = [
  { value: 'user', label: 'user（普通用户）' },
  { value: 'admin', label: 'admin（管理后台）' },
  { value: 'root', label: 'root（全部权限）' },
]

const rows = ref<ApiUser[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref('20')
const loading = ref(true)
const errorText = ref('')

const keyword = ref('')
const statusFilter = ref('')
const roleFilter = ref('')

const dialogOpen = ref(false)
const saving = ref(false)
const formError = ref('')
const target = ref<ApiUser | null>(null)
const detailLoading = ref(false)
const detailOrders = ref(0)

const origin = reactive({ status: 1, group: '', role: 'user' })
const form = reactive({ status: '1', group: '', role: 'user', delta: '' })

const statusOf = (status: number) => USER_STATUS[status] ?? { label: `状态 ${status}`, tone: 'neutral' as const }

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiUser>>('/admin/users', {
      keyword: keyword.value.trim() || undefined,
      status: statusFilter.value || undefined,
      role: roleFilter.value || undefined,
      page: page.value,
      page_size: Number(pageSize.value) || 20,
    })
    rows.value = payload?.data ?? []
    total.value = payload?.total ?? rows.value.length
  } catch (error) {
    rows.value = []
    total.value = 0
    errorText.value = error instanceof Error ? error.message : '用户列表加载失败'
  } finally {
    loading.value = false
  }
}

async function openDialog(row: ApiUser) {
  target.value = row
  formError.value = ''
  detailOrders.value = 0
  origin.status = row.status
  origin.group = row.group
  origin.role = String(row.role)
  form.status = String(row.status)
  form.group = row.group
  form.role = String(row.role)
  form.delta = ''
  dialogOpen.value = true

  detailLoading.value = true
  try {
    const detail = await api.get<AdminUserDetailResponse>(`/admin/users/${encodeURIComponent(row.id)}`)
    detailOrders.value = detail?.orders_total ?? 0
    if (detail?.user) {
      form.group = detail.user.group
      origin.group = detail.user.group
      form.status = String(detail.user.status)
      origin.status = detail.user.status
    }
  } catch {
    /* 详情失败不影响调整（列表数据已够用） */
  } finally {
    detailLoading.value = false
  }
}

async function submit() {
  if (!target.value) return
  formError.value = ''
  const payload: Record<string, unknown> = {}
  if (Number(form.status) !== Number(origin.status)) payload.status = Number(form.status)
  if (form.group.trim() !== origin.group) payload.group = form.group.trim()
  if (form.role !== origin.role) payload.role = form.role
  if (form.delta.trim()) {
    const raw = form.delta.trim()
    // 允许负数（扣减额度）；normalizeYuanInput 只收正数，这里单独校验
    if (!/^-?\d+(?:\.\d{1,6})?$/.test(raw) || Number(raw) === 0) {
      formError.value = '额度调整需为数字（元，可填负数表示扣减，不能为 0）'
      return
    }
    payload.quota_delta_yuan = raw
  }
  if (!Object.keys(payload).length) {
    formError.value = '没有检测到任何修改'
    return
  }
  if (payload.role && !auth.isRoot) {
    formError.value = '仅 root 可变更用户角色（后端会返回 403）'
    return
  }

  saving.value = true
  try {
    const updated = await api.patch<ApiUser>(`/admin/users/${encodeURIComponent(target.value.id)}`, payload)
    toast.success('用户已更新', payload.quota_delta_yuan ? `额度变动 ${payload.quota_delta_yuan} 元` : undefined)
    if (updated?.id && updated.id === auth.user?.id) auth.applyUser(updated)
    dialogOpen.value = false
    await load()
  } catch (error) {
    formError.value = error instanceof Error ? error.message : '更新失败'
  } finally {
    saving.value = false
  }
}

async function toggleBan(row: ApiUser) {
  const next = row.status === 1 ? 2 : 1
  const verb = next === 2 ? '封禁' : '解封'
  if (!window.confirm(`${verb}用户「${row.username || row.email || row.id}」？`)) return
  try {
    await api.patch<ApiUser>(`/admin/users/${encodeURIComponent(row.id)}`, { status: next })
    toast.success(`已${verb}`)
    await load()
  } catch (error) {
    toast.error(`${verb}失败`, error instanceof Error ? error.message : undefined)
  }
}

const submitSearch = () => {
  page.value = 1
  load()
}

watch([statusFilter, roleFilter, pageSize], () => {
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
        <h1 class="text-lg font-semibold tracking-tight text-text">用户管理</h1>
        <p class="mt-1 text-xs text-text-2">
          共 <span class="font-mono tabular-nums text-text-2">{{ total }}</span> 个账号；余额与消耗均为微元记账，
          额度调整以「元」为单位提交（quota_delta_yuan）。
        </p>
      </div>
      <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
    </header>

    <div class="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <div class="flex items-end gap-2">
        <UiInput v-model="keyword" label="搜索" size="sm" placeholder="邮箱 / 用户名 / UUID" @enter="submitSearch" />
        <UiButton size="sm" variant="outline" @click="submitSearch">查询</UiButton>
      </div>
      <UiSelect v-model="statusFilter" :options="STATUS_OPTIONS" label="状态" size="sm" />
      <UiSelect v-model="roleFilter" :options="ROLE_OPTIONS" label="角色" size="sm" />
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

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：未展示伪造数据）
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'username', title: '用户' },
          { key: 'group', title: '分组' },
          { key: 'role', title: '角色', hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'quota_available', title: '余额（元）', numeric: true },
          { key: 'quota_consumed', title: '累计消耗（元）', numeric: true, hideOnMobile: true },
          { key: 'last_login_at', title: '最近登录', hideOnMobile: true },
          { key: 'created_at', title: '注册时间', hideOnMobile: true },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="没有符合条件的用户"
        row-key="id"
        dense
      >
        <template #cell-username="{ row }">
          <div class="min-w-0">
            <p class="truncate text-text">{{ row.username || '（未设置用户名）' }}</p>
            <p class="truncate text-[11px] text-text-3">{{ row.email || '未绑定邮箱' }}</p>
          </div>
        </template>
        <template #cell-group="{ row }">
          <UiBadge tone="cyan">{{ row.group ?? '—' }}</UiBadge>
        </template>
        <template #cell-role="{ row }">
          <UiBadge :tone="String(row.role) === 'root' ? 'rose' : String(row.role) === 'admin' ? 'violet' : 'neutral'">
            {{ row.role }}
          </UiBadge>
        </template>
        <template #cell-status="{ row }">
          <UiBadge :tone="statusOf(Number(row.status)).tone" dot>{{ statusOf(Number(row.status)).label }}</UiBadge>
        </template>
        <template #cell-quota_available="{ row }">{{ formatMicro(Number(row.quota_available)) }}</template>
        <template #cell-quota_consumed="{ row }">{{ formatMicro(Number(row.quota_consumed)) }}</template>
        <template #cell-last_login_at="{ row }">
          <span class="font-mono text-[11px] text-text-3">
            {{ row.last_login_at ? String(row.last_login_at).slice(0, 19).replace('T', ' ') : '从未登录' }}
          </span>
        </template>
        <template #cell-created_at="{ row }">
          <span class="font-mono text-[11px] text-text-3">{{ String(row.created_at ?? '').slice(0, 10) }}</span>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton size="sm" variant="ghost" @click="openDialog(row as unknown as ApiUser)">调整</UiButton>
            <UiButton size="sm" variant="ghost" @click="toggleBan(row as unknown as ApiUser)">
              {{ Number(row.status) === 1 ? '封禁' : '解封' }}
            </UiButton>
          </div>
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination :page="page" :page-size="Number(pageSize) || 20" :total="total" @update:page="value => (page = value)" />
    </div>

    <!-- 用户调整 -->
    <UiDialog
      v-model:open="dialogOpen"
      :title="target ? `调整用户：${target.username || target.email || target.id}` : '调整用户'"
      description="只提交改动过的字段；额度调整会在后端累加到余额并写审计。"
      size="lg"
    >
      <div v-if="target" class="space-y-4">
        <div class="grid gap-3 sm:grid-cols-3">
          <div class="rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <p class="text-[11px] text-text-3">当前余额</p>
            <p class="mt-1 font-mono text-sm text-text">{{ formatMicro(target.quota_available) }} 元</p>
          </div>
          <div class="rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <p class="text-[11px] text-text-3">累计消耗</p>
            <p class="mt-1 font-mono text-sm text-text">{{ formatMicro(target.quota_consumed) }} 元</p>
          </div>
          <div class="rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <p class="text-[11px] text-text-3">订单数</p>
            <p class="mt-1 font-mono text-sm text-text">{{ detailLoading ? '读取中…' : detailOrders }}</p>
          </div>
        </div>

        <div class="grid gap-3 sm:grid-cols-2">
          <UiSelect v-model="form.status" :options="EDIT_STATUS_OPTIONS" label="账号状态" />
          <UiInput v-model="form.group" label="分组" hint="决定计费倍率与限速（如 default / vip）" />
          <UiSelect
            v-model="form.role"
            :options="EDIT_ROLE_OPTIONS"
            label="角色"
            :disabled="!auth.isRoot"
          />
          <p class="text-[11px] text-text-3 sm:col-span-2">
            {{ auth.isRoot ? 'root 可提权 / 降权；但不能把自己的 root 降级。' : '仅 root 可变更角色，当前账号为 admin，修改角色会被后端拒绝。' }}
          </p>
          <UiInput
            v-model="form.delta"
            type="number"
            label="额度调整（元，可负）"
            placeholder="例如 100 或 -20"
            hint="正数增加余额，负数扣减；0 表示不调整"
          />
        </div>

        <p v-if="formError" class="text-xs text-danger">{{ formError }}</p>
        <p class="text-[11px] leading-relaxed text-text-3">
          用户 ID：<code class="font-mono">{{ target.id }}</code> · 注册于
          {{ String(target.created_at ?? '').slice(0, 10) }} · 邀请码
          <code class="font-mono">{{ target.invite_code }}</code>
        </p>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="saving" @click="submit">保存</UiButton>
      </template>
    </UiDialog>
  </div>
</template>