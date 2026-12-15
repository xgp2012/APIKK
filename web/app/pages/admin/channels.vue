<script setup lang="ts">
/**
 * 管理后台 · 渠道管理
 * 接口：GET|POST|PATCH|DELETE /v1/admin/channels + POST /v1/admin/channels/{id}/test
 *
 * 角色守卫：进入本页需要 admin 及以上；修改密钥（key）与权重需 root 或 step-up 2FA。
 * 密钥字段只写不读：列表只返回 key 的末 4 位，避免泄露。
 */
definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()

interface Channel {
  id: number | string
  name: string
  type?: string
  base_url?: string
  weight?: number
  max_conns?: number
  status?: number
  models?: string
  key_tail?: string
}

const channels = ref<Channel[]>([])
const loading = ref(true)
const errorText = ref('')
const dialogOpen = ref(false)
const saving = ref(false)
const form = reactive({ name: '', type: 'openai', base_url: '', key: '', weight: 100, max_conns: 32, models: '' })
const testing = ref<string | number | null>(null)

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<{ data?: Channel[] }>('/v1/admin/channels')
    channels.value = payload.data ?? []
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '加载失败'
    channels.value = []
  } finally {
    loading.value = false
  }
}

async function create() {
  if (!form.name.trim() || !form.base_url.trim() || !form.key.trim()) {
    toast.warn('名称、上游地址与密钥为必填项')
    return
  }
  saving.value = true
  try {
    await api.post('/v1/admin/channels', { ...form })
    toast.success('渠道已创建')
    dialogOpen.value = false
    form.name = ''
    form.base_url = ''
    form.key = ''
    form.models = ''
    await load()
  } catch (error) {
    toast.error('创建失败', error instanceof Error ? error.message : undefined)
  } finally {
    saving.value = false
  }
}

async function test(id: Channel['id']) {
  testing.value = id
  try {
    await api.post(`/v1/admin/channels/${id}/test`)
    toast.success('连通性测试通过')
  } catch (error) {
    toast.error('测试失败', error instanceof Error ? error.message : undefined)
  } finally {
    testing.value = null
  }
}

async function toggle(row: Channel) {
  try {
    await api.patch(`/v1/admin/channels/${row.id}`, { status: row.status === 1 ? 0 : 1 })
    toast.success('状态已更新')
    await load()
  } catch (error) {
    toast.error('更新失败', error instanceof Error ? error.message : undefined)
  }
}

const typeOptions = [
  { value: 'openai', label: 'OpenAI 兼容' },
  { value: 'anthropic', label: 'Anthropic' },
  { value: 'gemini', label: 'Gemini' },
  { value: 'azure', label: 'Azure OpenAI' },
  { value: 'custom', label: '自定义' },
]

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">渠道管理</h1>
        <p class="mt-1 text-xs text-text-2">
          渠道决定请求实际转发到哪个上游。权重用于排序，并发上限用信号量控制，熔断后自动半开。
        </p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
        <UiButton size="sm" @click="dialogOpen = true">新建渠道</UiButton>
      </div>
    </header>

    <div v-if="errorText" class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose">
      {{ errorText }}（需要 admin 角色与有效会话）
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'name', title: '渠道' },
          { key: 'type', title: '类型', hideOnMobile: true },
          { key: 'base_url', title: '上游地址', hideOnMobile: true },
          { key: 'weight', title: '权重', numeric: true },
          { key: 'max_conns', title: '并发', numeric: true, hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="channels as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="还没有渠道，先创建一个"
      >
        <template #cell-base_url="{ row }">
          <code class="font-mono text-[11px] text-text-3">{{ row.base_url ?? '—' }}</code>
        </template>
        <template #cell-status="{ row }">
          <UiBadge :tone="Number(row.status) === 1 ? 'emerald' : 'neutral'" dot>
            {{ Number(row.status) === 1 ? '启用' : '停用' }}
          </UiBadge>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton size="sm" variant="ghost" :loading="testing === row.id" @click="test(row.id as number)">
              测试
            </UiButton>
            <UiButton size="sm" variant="ghost" @click="toggle(row as unknown as Channel)">切换</UiButton>
          </div>
        </template>
      </UiTable>
    </div>

    <UiDialog v-model:open="dialogOpen" title="新建渠道" description="密钥只写不读，保存后列表仅显示末 4 位。" size="lg">
      <div class="grid gap-3 sm:grid-cols-2">
        <UiInput v-model="form.name" label="渠道名称" placeholder="例如：openai-主线路" required />
        <UiSelect v-model="form.type" :options="typeOptions" label="上游类型" />
        <UiInput v-model="form.base_url" label="上游地址" placeholder="https://api.openai.com/v1" required />
        <UiInput v-model="form.key" type="password" label="上游密钥" placeholder="sk-..." required hint="保存后不可回读" />
        <UiInput v-model="form.weight" type="number" label="权重" hint="同组内按权重排序，数值越大越优先" />
        <UiInput v-model="form.max_conns" type="number" label="最大并发" hint="超过并发上限的请求会选下一个渠道" />
        <UiInput v-model="form.models" label="模型映射" placeholder="gpt-4o=gpt-4o-2024-08-06, ..." class="sm:col-span-2" />
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="saving" @click="create">保存</UiButton>
      </template>
    </UiDialog>
  </div>
</template>