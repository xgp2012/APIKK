<script setup lang="ts">
/**
 * 控制台 · 令牌管理
 * 接口（internal/httpapi/token_handlers.go）：
 *   GET    /tokens                   → { data: Token[], total }
 *   POST   /tokens                   → { token, key, key_notice }（明文只出现一次）
 *   PATCH  /tokens/{id}              → Token（id 为 UUID）
 *   DELETE /tokens/{id}              → 204
 *   POST   /tokens/{id}/rotate       → { id, key, key_notice }
 *
 * 安全：创建 / 轮换返回的明文只在弹窗里展示一次，关闭后无法再取（后端只存哈希）。
 */
import type { ApiListResponse, ApiToken, TokenCreatedResponse, TokenRotatedResponse } from '~/utils/api-types'
import { formatMicro } from '~/utils/money'

definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()

const TOKEN_STATUS = {
  1: { label: '启用', tone: 'emerald' as const },
  2: { label: '已停用', tone: 'neutral' as const },
  3: { label: '已过期', tone: 'amber' as const },
  4: { label: '额度耗尽', tone: 'rose' as const },
}

const rows = ref<ApiToken[]>([])
const total = ref(0)
const loading = ref(true)
const errorText = ref('')

/** 创建 / 编辑共用表单 */
const dialogOpen = ref(false)
const editing = ref<ApiToken | null>(null)
const saving = ref(false)
const formError = ref('')
const form = reactive({
  name: '',
  quota_yuan: '',
  qps: '',
  models: '',
  expires_date: '',
})

/** 一次性明文 */
const plaintext = ref('')
const plaintextNotice = ref('')
const plaintextOpen = computed(() => Boolean(plaintext.value))

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiToken>>('/tokens')
    rows.value = payload?.data ?? []
    total.value = payload?.total ?? rows.value.length
  } catch (error) {
    rows.value = []
    total.value = 0
    errorText.value = error instanceof Error ? error.message : '令牌列表加载失败'
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editing.value = null
  formError.value = ''
  form.name = ''
  form.quota_yuan = ''
  form.qps = ''
  form.models = ''
  form.expires_date = ''
  dialogOpen.value = true
}

function openEdit(row: ApiToken) {
  editing.value = row
  formError.value = ''
  form.name = row.name
  // -1 表示无限额度，表单里留空
  form.quota_yuan = row.quota_limit >= 0 ? String(row.quota_limit / 1_000_000) : ''
  form.qps = row.rate_limit_qps ? String(row.rate_limit_qps) : ''
  form.models = (row.allowed_models ?? []).join(', ')
  form.expires_date = row.expires_at ? String(row.expires_at).slice(0, 10) : ''
  dialogOpen.value = true
}

/** 'YYYY-MM-DD' → RFC3339（UTC 当日 23:59:59）；空串表示清除过期时间 */
function toRfc3339(date: string): string {
  if (!date) return ''
  return new Date(`${date}T23:59:59Z`).toISOString()
}

function buildPayload() {
  const quotaRaw = form.quota_yuan.trim()
  if (quotaRaw && !(Number(quotaRaw) > 0)) {
    formError.value = '额度上限必须大于 0；需要不限额度请留空'
    return null
  }
  const qpsRaw = form.qps.trim()
  if (qpsRaw && !(Number(qpsRaw) >= 0)) {
    formError.value = 'QPS 需为非负整数'
    return null
  }
  return {
    name: form.name.trim(),
    // 微元整数；留空 = 不限（-1），与后端默认语义一致
    quota_limit: quotaRaw ? Math.round(Number(quotaRaw) * 1_000_000) : -1,
    rate_limit_qps: qpsRaw ? Number(qpsRaw) : 0,
    allowed_models: form.models
      .split(',')
      .map(item => item.trim())
      .filter(Boolean),
    expires_at: toRfc3339(form.expires_date),
  }
}

async function submit() {
  formError.value = ''
  if (!form.name.trim()) {
    formError.value = '请填写令牌名称'
    return
  }
  const payload = buildPayload()
  if (!payload) return

  saving.value = true
  try {
    if (editing.value) {
      await api.patch<ApiToken>(`/tokens/${editing.value.id}`, payload)
      toast.success('令牌已更新')
    } else {
      const created = await api.post<TokenCreatedResponse>('/tokens', payload)
      plaintext.value = created?.key ?? ''
      plaintextNotice.value = created?.key_notice ?? '明文密钥仅在本响应中出现一次，请立即保存'
      toast.success('令牌已创建', '明文只显示一次，请立即保存')
    }
    dialogOpen.value = false
    await load()
  } catch (error) {
    const message = error instanceof Error ? error.message : '提交失败'
    formError.value = message
    if (editing.value) toast.error('更新失败', message)
  } finally {
    saving.value = false
  }
}

async function rotate(row: ApiToken) {
  if (!window.confirm(`轮换令牌「${row.name}」？旧密钥会立即失效。`)) return
  try {
    const payload = await api.post<TokenRotatedResponse>(`/tokens/${row.id}/rotate`)
    plaintext.value = payload?.key ?? ''
    plaintextNotice.value = payload?.key_notice ?? '旧密钥已失效，新明文仅显示一次'
    toast.success('令牌已轮换', '旧令牌立即失效')
    await load()
  } catch (error) {
    toast.error('轮换失败', error instanceof Error ? error.message : undefined)
  }
}

async function toggleStatus(row: ApiToken) {
  const next = row.status === 1 ? 2 : 1
  try {
    await api.patch<ApiToken>(`/tokens/${row.id}`, { status: next })
    toast.success(next === 1 ? '已启用' : '已停用')
    await load()
  } catch (error) {
    toast.error('操作失败', error instanceof Error ? error.message : undefined)
  }
}

async function remove(row: ApiToken) {
  if (!window.confirm(`删除令牌「${row.name}」？删除后使用该令牌的请求会立即 401。`)) return
  try {
    await api.del(`/tokens/${row.id}`)
    toast.success('已删除')
    await load()
  } catch (error) {
    toast.error('删除失败', error instanceof Error ? error.message : undefined)
  }
}

const statusOf = (status: number) => TOKEN_STATUS[status as 1 | 2 | 3 | 4] ?? { label: `状态 ${status}`, tone: 'neutral' as const }

onMounted(async () => {
  await auth.restore()
  await load()
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">API 令牌</h1>
        <p class="mt-1 text-xs text-text-2">
          令牌等同于密码：明文只在创建 / 轮换时显示一次，后端仅保存 sha256(pepper‖key)，共
          <span class="font-mono tabular-nums text-text-2">{{ total }}</span> 个。
        </p>
      </div>
      <UiButton size="sm" @click="openCreate">创建令牌</UiButton>
    </header>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：列表为空，未展示伪造数据）
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'name', title: '名称' },
          { key: 'key_prefix', title: '前缀' },
          { key: 'group', title: '分组', hideOnMobile: true },
          { key: 'quota_limit', title: '额度上限（元）', numeric: true },
          { key: 'quota_used', title: '已用（元）', numeric: true, hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'accessed_at', title: '最近使用', hideOnMobile: true },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="还没有令牌，先创建一个"
        row-key="id"
      >
        <template #cell-name="{ row }">
          <span class="text-text">{{ row.name }}</span>
        </template>
        <template #cell-key_prefix="{ row }">
          <code class="font-mono text-xs text-text-2">{{ row.key_prefix ?? 'sk-gh-••••' }}…</code>
        </template>
        <template #cell-group="{ row }">
          <UiBadge tone="cyan">{{ row.group ?? '跟随账号' }}</UiBadge>
        </template>
        <template #cell-quota_limit="{ row }">
          <span v-if="Number(row.quota_limit) < 0" class="text-text-3">不限</span>
          <span v-else>{{ formatMicro(Number(row.quota_limit)) }}</span>
        </template>
        <template #cell-quota_used="{ row }">{{ formatMicro(Number(row.quota_used ?? 0)) }}</template>
        <template #cell-status="{ row }">
          <UiBadge :tone="statusOf(Number(row.status)).tone" dot>{{ statusOf(Number(row.status)).label }}</UiBadge>
        </template>
        <template #cell-accessed_at="{ row }">
          <span class="font-mono text-[11px]">
            {{ row.accessed_at ? String(row.accessed_at).slice(0, 19).replace('T', ' ') : '从未使用' }}
          </span>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton size="sm" variant="ghost" @click="openEdit(row as unknown as ApiToken)">编辑</UiButton>
            <UiButton size="sm" variant="ghost" @click="rotate(row as unknown as ApiToken)">轮换</UiButton>
            <UiButton size="sm" variant="ghost" @click="toggleStatus(row as unknown as ApiToken)">
              {{ Number(row.status) === 1 ? '停用' : '启用' }}
            </UiButton>
            <UiButton size="sm" variant="ghost" @click="remove(row as unknown as ApiToken)">删除</UiButton>
          </div>
        </template>
      </UiTable>
    </div>

    <!-- 创建 / 编辑 -->
    <UiDialog
      v-model:open="dialogOpen"
      :title="editing ? '编辑 API 令牌' : '创建 API 令牌'"
      :description="
        editing
          ? '修改立即生效；额度上限不能小于该令牌已用额度。'
          : '明文令牌只显示一次，创建后请立即保存到密码管理器。'
      "
    >
      <div class="space-y-3">
        <UiInput v-model="form.name" label="名称" placeholder="例如：生产环境-后端服务" required />
        <UiInput
          v-model="form.quota_yuan"
          type="number"
          label="额度上限（元，可选）"
          placeholder="留空表示不限额"
          hint="填 100 表示该令牌最多消耗 100 元额度（后端按微元记账）"
        />
        <UiInput
          v-model="form.qps"
          type="number"
          label="限速 QPS（可选）"
          placeholder="留空使用全局默认"
          hint="0 表示不单独限速，跟随账号 / 全局配置"
        />
        <UiInput
          v-model="form.models"
          label="模型白名单（可选）"
          placeholder="gpt-4o-mini, deepseek-chat"
          hint="逗号分隔；留空表示允许目录内全部模型"
        />
        <UiInput
          v-model="form.expires_date"
          type="text"
          label="过期时间（可选）"
          placeholder="YYYY-MM-DD"
          hint="留空表示永不过期；填写后按该日 23:59:59（UTC）过期"
        />
        <p v-if="formError" class="text-xs text-danger">{{ formError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton variant="ghost" size="sm" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="saving" @click="submit">{{ editing ? '保存' : '创建' }}</UiButton>
      </template>
    </UiDialog>

    <!-- 明文展示（一次性） -->
    <UiDialog
      :open="plaintextOpen"
      title="令牌明文（仅此一次）"
      :description="plaintextNotice"
      :dismissible="false"
    >
      <div class="rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft p-3">
        <p class="text-[11px] font-medium text-tone-amber">请立即复制保存，关闭后无法再次查看</p>
        <div class="mt-2 flex items-center gap-2 rounded-[var(--radius-sm)] border border-border bg-surface px-2 py-1.5">
          <code class="min-w-0 flex-1 break-all font-mono text-xs text-text">{{ plaintext || '（后端未返回明文，请联系支持）' }}</code>
          <UiCopyButton :text="plaintext" />
        </div>
      </div>
      <p class="mt-3 text-[11px] leading-relaxed text-text-3">
        把令牌放进服务端环境变量（如 <code class="font-mono">GATEHUB_API_KEY</code>），不要写进前端代码或提交到仓库。
      </p>
      <template #footer="{ close }">
        <UiButton size="sm" @click="plaintext = ''; close()">我已保存</UiButton>
      </template>
    </UiDialog>
  </div>
</template>