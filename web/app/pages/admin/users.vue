<script setup lang="ts">
/**
 * 管理后台 · 用户
 * 接口：GET|POST|PATCH|DELETE /v1/admin/users
 *
 * 角色守卫：改分组 / 改额度 / 封禁 / 重置密码 需 admin；
 * 「模拟登录」与「查看完整 Key」需 root + step-up 2FA，并会写入审计日志（plan 14.7）。
 */
definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()

interface AdminUser {
  id: number | string
  email: string
  username?: string
  group_name?: string
  quota_available?: number
  status?: number
  role?: string
  created_at?: string
}

const rows = ref<AdminUser[]>([])
const loading = ref(true)
const errorText = ref('')
const keyword = ref('')
const page = ref(1)
const pageSize = 20
const total = ref(0)

const dialogOpen = ref(false)
const active = ref<AdminUser | null>(null)
const form = reactive({ group_name: 'default', quota_delta: '' })
const saving = ref(false)

const groupOptions = GROUP_RATIOS.map(g => ({ value: g.name, label: `${g.name}（×${g.ratio}）` }))

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<{ data?: AdminUser[]; total?: number }>('/v1/admin/users', {
      page: page.value,
      page_size: pageSize,
      q: keyword.value || undefined,
    })
    rows.value = payload.data ?? []
    total.value = payload.total ?? rows.value.length
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '加载失败'
    rows.value = []
    total.value = 0
  } finally {
    loading.value = false
  }
}

function openEdit(row: AdminUser) {
  active.value = row
  form.group_name = row.group_name ?? 'default'
  form.quota_delta = ''
  dialogOpen.value = true
}

async function save() {
  if (!active.value) return
  saving.value = true
  try {
    const payload: Record<string, unknown> = { group_name: form.group_name }
    if (form.quota_delta) payload.quota_delta = Math.round(Number(form.quota_delta) * 1_000_000)
    await api.patch(`/v1/admin/users/${active.value.id}`, payload)
    toast.success('已保存', '分组与额度变更立即生效')
    dialogOpen.value = false
    await load()
  } catch (error) {
    toast.error('保存失败', error instanceof Error ? error.message : undefined)
  } finally {
    saving.value = false
  }
}

async function toggleBan(row: AdminUser) {
  const next = row.status === 1 ? 0 : 1
  if (!window.confirm(`${next === 0 ? '封禁' : '解封'}用户 ${row.email}？`)) return
  try {
    await api.patch(`/v1/admin/users/${row.id}`, { status: next })
    toast.success(next === 0 ? '已封禁' : '已解封')
    await load()
  } catch (error) {
    toast.error('操作失败', error instanceof Error ? error.message : undefined)
  }
}

watch(page, load)

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">用户</h1>
        <p class="mt-1 text-xs text-text-2">
          分组与额度调整立即生效；封禁后该用户全部令牌 401。所有高权限操作都会写审计日志。
        </p>
      </div>
      <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
    </header>

    <div class="mt-4 flex flex-wrap items-end gap-3">
      <UiInput v-model="keyword" type="search" label="搜索" placeholder="邮箱 / 用户名 / 用户 ID" size="sm" class="w-64" @enter="page = 1; load()" />
      <UiButton size="sm" variant="outline" @click="page = 1; load()">查询</UiButton>
    </div>

    <div v-if="errorText" class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose">
      {{ errorText }}
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'email', title: '用户' },
          { key: 'group_name', title: '分组' },
          { key: 'quota_available', title: '可用额度（元）', numeric: true },
          { key: 'role', title: '角色', hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="没有匹配的用户"
        dense
      >
        <template #cell-email="{ row }">
          <div class="min-w-0">
            <p class="truncate text-text">{{ row.email }}</p>
            <p class="truncate text-[11px] text-text-3">{{ row.username ?? '—' }}</p>
          </div>
        </template>
        <template #cell-group_name="{ row }">
          <UiBadge :tone="String(row.group_name) === 'svip' ? 'emerald' : String(row.group_name) === 'vip' ? 'violet' : 'cyan'">
            {{ row.group_name ?? 'default' }}
          </UiBadge>
        </template>
        <template #cell-quota_available="{ row }">
          {{ formatAmount(Number(row.quota_available ?? 0) / 1_000_000) }}
        </template>
        <template #cell-status="{ row }">
          <UiBadge :tone="Number(row.status) === 1 ? 'emerald' : 'rose'" dot>
            {{ Number(row.status) === 1 ? '正常' : '封禁' }}
          </UiBadge>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton size="sm" variant="ghost" @click="openEdit(row as unknown as AdminUser)">编辑</UiButton>
            <UiButton size="sm" variant="ghost" @click="toggleBan(row as unknown as AdminUser)">
              {{ Number(row.status) === 1 ? '封禁' : '解封' }}
            </UiButton>
          </div>
        </template>
      </UiTable>
    </div>

    <div class="mt-4">
      <UiPagination :page="page" :page-size="pageSize" :total="total" @update:page="value => (page = value)" />
    </div>

    <UiDialog
      v-model:open="dialogOpen"
      title="调整用户"
      :description="active ? `${active.email} · 当前分组 ${active.group_name ?? 'default'}` : ''"
    >
      <div class="space-y-3">
        <UiSelect v-model="form.group_name" :options="groupOptions" label="分组" />
        <UiInput
          v-model="form.quota_delta"
          type="number"
          label="额度增减（元）"
          placeholder="正数增加，负数扣减"
          hint="留空表示不改额度；该字段只能通过 AddQuota 变更"
        />
        <div class="rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft p-2.5 text-[11px] text-tone-amber">
          模拟登录 / 查看完整 Key 需 root 与 step-up 2FA，本骨架未开放入口。
        </div>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="saving" @click="save">保存</UiButton>
      </template>
    </UiDialog>
  </div>
</template>