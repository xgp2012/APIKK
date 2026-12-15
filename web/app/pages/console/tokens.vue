<script setup lang="ts">
/**
 * 令牌管理
 * 接口：GET|POST /v1/tokens，PATCH|DELETE /v1/tokens/{id}，POST /v1/tokens/{id}/rotate
 *
 * 安全要点：创建 / 轮换后返回的明文只在这里显示一次，关闭弹窗后不再可获取。
 */
definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()

interface TokenRow {
  id: number | string
  name: string
  key_prefix?: string
  quota_limit?: number
  used_quota?: number
  status?: number | string
  last_used_at?: string
  created_at?: string
  models?: string[]
}

const rows = ref<TokenRow[]>([])
const loading = ref(true)
const errorText = ref('')

/** 创建弹窗状态 */
const createOpen = ref(false)
const creating = ref(false)
const form = reactive({ name: '', quota_limit: '', models: '' })
const createError = ref('')

/** 明文令牌（只显示一次） */
const plaintext = ref('')
const plaintextOpen = computed(() => Boolean(plaintext.value))

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<{ data?: TokenRow[]; total?: number } | TokenRow[]>('/v1/tokens')
    rows.value = Array.isArray(payload) ? payload : (payload.data ?? [])
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '令牌列表加载失败'
    rows.value = []
  } finally {
    loading.value = false
  }
}

async function submitCreate() {
  createError.value = ''
  if (!form.name.trim()) {
    createError.value = '请填写令牌名称'
    return
  }
  creating.value = true
  try {
    const payload = await api.post<{ key?: string; plaintext?: string; data?: { key?: string; plaintext?: string } }>(
      '/v1/tokens',
      {
        name: form.name.trim(),
        // 额度上限单位：微元；留空表示不限
        quota_limit: form.quota_limit ? Number(form.quota_limit) * 1_000_000 : 0,
        models: form.models
          .split(',')
          .map(item => item.trim())
          .filter(Boolean),
      },
      { headers: { 'X-CSRF-Token': 'placeholder' } },
    )
    plaintext.value = payload.key ?? payload.plaintext ?? payload.data?.key ?? payload.data?.plaintext ?? ''
    createOpen.value = false
    form.name = ''
    form.quota_limit = ''
    form.models = ''
    toast.success('令牌已创建', '明文只显示一次，请立即保存')
    await load()
  } catch (error) {
    createError.value = error instanceof Error ? error.message : '创建失败'
  } finally {
    creating.value = false
  }
}

async function rotate(row: TokenRow) {
  try {
    const payload = await api.post<{ key?: string; data?: { key?: string } }>(`/v1/tokens/${row.id}/rotate`)
    plaintext.value = payload.key ?? payload.data?.key ?? ''
    toast.success('令牌已轮换', '旧令牌立即失效')
    await load()
  } catch (error) {
    toast.error('轮换失败', error instanceof Error ? error.message : undefined)
  }
}

async function remove(row: TokenRow) {
  if (!window.confirm(`删除令牌「${row.name}」？删除后使用该令牌的请求会立即 401。`)) return
  try {
    await api.del(`/v1/tokens/${row.id}`)
    toast.success('已删除')
    await load()
  } catch (error) {
    toast.error('删除失败', error instanceof Error ? error.message : undefined)
  }
}

const statusText = (status: TokenRow['status']) => {
  if (status === 1 || status === 'active' || status === undefined) return { label: '启用', tone: 'emerald' as const }
  return { label: '已停用', tone: 'neutral' as const }
}

onMounted(() => {
  auth.restore().then(load)
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">API 令牌</h1>
        <p class="mt-1 text-xs text-text-2">
          令牌等同于密码：明文只在创建 / 轮换时显示一次，后端仅保存 sha256(pepper‖key)。
        </p>
      </div>
      <UiButton size="sm" @click="createOpen = true">创建令牌</UiButton>
    </header>

    <div v-if="errorText" class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose">
      {{ errorText }}
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'name', title: '名称' },
          { key: 'key_prefix', title: '前缀' },
          { key: 'quota_limit', title: '额度上限（元）', numeric: true },
          { key: 'used_quota', title: '已用（元）', numeric: true, hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="还没有令牌，先创建一个"
      >
        <template #cell-key_prefix="{ row }">
          <code class="font-mono text-xs text-text-2">{{ row.key_prefix ?? 'sk-gh-••••' }}</code>
        </template>
        <template #cell-quota_limit="{ row }">
          {{ row.quota_limit ? formatAmount(Number(row.quota_limit) / 1_000_000) : '不限' }}
        </template>
        <template #cell-used_quota="{ row }">
          {{ formatAmount(Number(row.used_quota ?? 0) / 1_000_000) }}
        </template>
        <template #cell-status="{ row }">
          <UiBadge :tone="statusText(row.status).tone" dot>{{ statusText(row.status).label }}</UiBadge>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton size="sm" variant="ghost" @click="rotate(row as unknown as TokenRow)">轮换</UiButton>
            <UiButton size="sm" variant="ghost" @click="remove(row as unknown as TokenRow)">删除</UiButton>
          </div>
        </template>
      </UiTable>
    </div>

    <!-- 创建弹窗 -->
    <UiDialog v-model:open="createOpen" title="创建 API 令牌" description="明文令牌只显示一次，创建后请立即保存到密码管理器。">
      <div class="space-y-3">
        <UiInput v-model="form.name" label="名称" placeholder="例如：生产环境-后端服务" required />
        <UiInput
          v-model="form.quota_limit"
          label="额度上限（元，可选）"
          type="number"
          placeholder="留空表示不限额"
          hint="填 100 表示该令牌最多消耗 100 元额度"
        />
        <UiInput
          v-model="form.models"
          label="模型白名单（可选）"
          placeholder="gpt-4o-mini, deepseek-chat"
          hint="逗号分隔；留空表示允许目录内全部模型"
        />
        <p v-if="createError" class="text-xs text-danger">{{ createError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton variant="ghost" size="sm" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="creating" @click="submitCreate">创建</UiButton>
      </template>
    </UiDialog>

    <!-- 明文展示（一次性） -->
    <UiDialog :open="plaintextOpen" title="令牌已创建" description="请立即复制保存。关闭后无法再次查看，只能轮换。" :dismissible="false">
      <div class="rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft p-3">
        <p class="text-[11px] font-medium text-tone-amber">明文只显示这一次</p>
        <div class="mt-2 flex items-center gap-2 rounded-[var(--radius-sm)] border border-border bg-surface px-2 py-1.5">
          <code class="min-w-0 flex-1 truncate font-mono text-xs text-text">{{ plaintext || '（后端未返回明文，请联系支持）' }}</code>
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