<script setup lang="ts">
/**
 * 管理后台 · 渠道管理
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET    /admin/channels            ?include_disabled=1 → { data: Channel[], total }
 *   GET    /admin/channels/{id}       → { channel, api_key_masked, abilities }
 *   POST   /admin/channels            { name, type, base_url, api_key, groups, priority, weight, status, max_conns, timeout_ms, proxy_url, models[] }
 *   PATCH  /admin/channels/{id}       同上（api_key 留空表示不轮换）
 *   DELETE /admin/channels/{id}       → 204
 *   POST   /admin/channels/{id}/test  → { ok, latency_ms, tested_at, error? }（失败也是 200，必须读 ok）
 *
 * 关键：后端 Channel 结构体把自增 id 标成 `json:"-"`，列表里拿不到数字 id；
 * loadChannel 支持「用名称定位」（精确匹配），因此这里统一用 encodeURIComponent(name) 作为路径参数。
 * 密钥只写不读：列表不含任何密钥字段，编辑时也只能看到掩码。
 */
import type {
  ApiChannel,
  ApiChannelPrice,
  ApiListResponse,
  ApiModelInfo,
  ChannelCreatedResponse,
  ChannelDetailResponse,
  ChannelTestResponse,
} from '~/utils/api-types'
import { formatYuanPerMillion } from '~/utils/catalog'

definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()

const CHANNEL_STATUS: Record<number, { label: string; tone: 'emerald' | 'neutral' | 'rose' }> = {
  1: { label: '启用', tone: 'emerald' },
  2: { label: '已停用', tone: 'neutral' },
  3: { label: '已熔断', tone: 'rose' },
}

const TYPE_OPTIONS = [
  { value: 'openai', label: 'OpenAI（官方 /v1/chat/completions）' },
  { value: 'openai_compatible', label: 'OpenAI 兼容（one-api / new-api / vLLM）' },
  { value: 'anthropic', label: 'Anthropic（Claude）' },
  { value: 'gemini', label: 'Google Gemini' },
  { value: 'azure', label: 'Azure OpenAI' },
  { value: 'custom', label: '自定义（generic 转发）' },
]

const channels = ref<ApiChannel[]>([])
const loading = ref(true)
const errorText = ref('')

const dialogOpen = ref(false)
const editingName = ref('')
const saving = ref(false)
const formError = ref('')
const apiKeyMasked = ref('')
const detailLoading = ref(false)

const form = reactive({
  name: '',
  type: 'openai',
  base_url: '',
  api_key: '',
  groups: '',
  priority: '0',
  weight: '1',
  max_conns: '64',
  timeout_ms: '120000',
  proxy_url: '',
  models: '',
})

const testing = ref('')

/**
 * 渠道模型显式价（渠道 × 模型 × 单一分组）。
 * 语义：命中后最终扣费 = 这里的单价，**不乘**分组/模型/时段倍率；
 * 未配置的 (渠道, 模型) 仍走全局定价 × 倍率。
 * 后端写入时会校验「该分组必须已在此渠道的 groups 里」，否则价格永远不会命中。
 */
const priceRows = ref<ApiChannelPrice[]>([])
const priceLoading = ref(false)
const priceError = ref('')
const priceSaving = ref(false)
const models = ref<ApiModelInfo[]>([])
const editingGroups = ref<string[]>([])
const priceForm = reactive({ model_slug: '', group: 'default', input: '', output: '', cache_read: '' })

const modelOptions = computed(() =>
  models.value.map(item => ({ value: item.slug, label: `${item.display_name || item.slug}（${item.slug}）` })),
)
const priceGroupOptions = computed(() => {
  const groups = editingGroups.value.length > 0 ? editingGroups.value : ['default']
  return groups.map(g => ({ value: g, label: g }))
})
/** 元 / 百万 tokens → 微元 / 1K tokens（1 元/百万 = 1000 微元/千） */
function yuanPerMillionToMicro(raw: string): number {
  const value = Number(raw)
  if (!Number.isFinite(value) || value < 0) return -1
  return Math.round(value * 1000)
}

async function loadModels() {
  try {
    const payload = await api.get<ApiListResponse<ApiModelInfo>>('/admin/models')
    models.value = payload?.data ?? []
  } catch {
    models.value = []
  }
}

async function loadPrices() {
  if (!editingName.value) return
  priceLoading.value = true
  priceError.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiChannelPrice>>(
      `/admin/channels/${encodeURIComponent(editingName.value)}/prices`,
    )
    priceRows.value = payload?.data ?? []
  } catch (error) {
    priceRows.value = []
    priceError.value = error instanceof Error ? error.message : '渠道价格加载失败'
  } finally {
    priceLoading.value = false
  }
}

function resetPriceForm() {
  priceForm.model_slug = ''
  priceForm.group = priceGroupOptions.value[0]?.value ?? 'default'
  priceForm.input = ''
  priceForm.output = ''
  priceForm.cache_read = ''
}

async function addPrice() {
  priceError.value = ''
  if (!editingName.value) {
    priceError.value = '请先保存渠道，再配置渠道价格'
    return
  }
  if (!priceForm.model_slug) {
    priceError.value = '请选择模型'
    return
  }
  const input = yuanPerMillionToMicro(priceForm.input || '0')
  const output = yuanPerMillionToMicro(priceForm.output || '0')
  const cacheRead = priceForm.cache_read ? yuanPerMillionToMicro(priceForm.cache_read) : 0
  if (input < 0 || output < 0 || cacheRead < 0) {
    priceError.value = '价格必须是非负数字（单位：元 / 百万 tokens）'
    return
  }
  priceSaving.value = true
  try {
    await api.post('/admin/channel-prices', {
      channel_name: editingName.value,
      model_slug: priceForm.model_slug,
      group: priceForm.group,
      price_input: input,
      price_output: output,
      price_cache_read: cacheRead,
    })
    toast.success('渠道价格已保存', `${priceForm.model_slug} × ${priceForm.group}`)
    resetPriceForm()
    await loadPrices()
  } catch (error) {
    const message = error instanceof Error ? error.message : '保存失败'
    priceError.value = message
    toast.error('渠道价格保存失败', message)
  } finally {
    priceSaving.value = false
  }
}

async function removePrice(row: ApiChannelPrice) {
  if (!window.confirm(`删除 ${row.model_slug} × ${row.group} 的渠道价？删除后该组合回落到全局价 × 倍率。`)) return
  try {
    await api.del(`/admin/channel-prices/${row.id}`)
    toast.success('已删除渠道价')
    await loadPrices()
  } catch (error) {
    toast.error('删除失败', error instanceof Error ? error.message : undefined)
  }
}

function statusOf(status: number) {
  return CHANNEL_STATUS[status] ?? { label: `状态 ${status}`, tone: 'neutral' as const }
}

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    // include_disabled 默认 1；显式传 1 便于阅读
    const payload = await api.get<ApiListResponse<ApiChannel>>('/admin/channels', { include_disabled: 1 })
    channels.value = payload?.data ?? []
  } catch (error) {
    channels.value = []
    errorText.value = error instanceof Error ? error.message : '渠道加载失败'
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editingName.value = ''
  apiKeyMasked.value = ''
  formError.value = ''
  form.name = ''
  form.type = 'openai'
  form.base_url = ''
  form.api_key = ''
  form.groups = 'default'
  form.priority = '0'
  form.weight = '1'
  form.max_conns = '64'
  form.timeout_ms = '120000'
  form.proxy_url = ''
  form.models = ''
  editingGroups.value = ['default']
  priceRows.value = []
  priceError.value = ''
  resetPriceForm()
  dialogOpen.value = true
}

async function openEdit(row: ApiChannel) {
  editingName.value = row.name
  formError.value = ''
  apiKeyMasked.value = ''
  form.name = row.name
  form.type = row.type
  form.base_url = row.base_url
  form.api_key = ''
  form.groups = (row.groups ?? []).join(', ')
  editingGroups.value = row.groups ?? []
  priceRows.value = []
  priceError.value = ''
  resetPriceForm()
  form.priority = String(row.priority ?? 0)
  form.weight = String(row.weight ?? 1)
  form.max_conns = String(row.max_conns ?? 64)
  form.timeout_ms = String(row.timeout_ms ?? 120000)
  form.proxy_url = row.proxy_url ?? ''
  form.models = ''
  dialogOpen.value = true

  // 详情接口能拿到密钥掩码与已绑定模型（列表不含这两项）
  detailLoading.value = true
  try {
    const detail = await api.get<ChannelDetailResponse>(`/admin/channels/${encodeURIComponent(row.name)}`)
    apiKeyMasked.value = detail?.api_key_masked ?? ''
    form.models = (detail?.abilities ?? []).map(item => item.model_name).join(', ')
  } catch {
    /* 详情失败不阻断编辑（abilities 留空即表示不改动） */
  } finally {
    detailLoading.value = false
  }
  // 渠道价格单独拉取（详情接口不含价格；价格按渠道名称定位）
  await loadPrices()
}

function buildPayload() {
  const weight = Number(form.weight)
  if (!(weight > 0)) {
    formError.value = '权重必须大于 0'
    return null
  }
  return {
    name: form.name.trim(),
    type: form.type,
    base_url: form.base_url.trim(),
    // 编辑时留空表示不改密钥（后端仅当非空才轮换，并自增 key_version）
    api_key: form.api_key.trim(),
    groups: form.groups
      .split(',')
      .map(item => item.trim())
      .filter(Boolean),
    priority: Number(form.priority || 0),
    weight,
    max_conns: Number(form.max_conns || 64),
    timeout_ms: Number(form.timeout_ms || 120000),
    proxy_url: form.proxy_url.trim() || null,
    models: form.models
      .split(',')
      .map(item => item.trim())
      .filter(Boolean),
  }
}

async function submit() {
  formError.value = ''
  if (!form.name.trim()) {
    formError.value = '渠道名称不能为空'
    return
  }
  if (!form.base_url.trim()) {
    formError.value = '上游地址不能为空（后端会校验 URL 合法性）'
    return
  }
  if (!editingName.value && !form.api_key.trim()) {
    formError.value = '新建渠道必须填写上游密钥'
    return
  }
  const payload = buildPayload()
  if (!payload) return
  // 编辑时若模型列表为空（含详情读取失败的情况），不提交 models，
  // 否则后端会把它当成「清空绑定」——避免误删渠道能力。
  const body: Record<string, unknown> = { ...payload }
  if (editingName.value && (payload.models as string[]).length === 0) delete body.models

  saving.value = true
  try {
    if (editingName.value) {
      await api.patch<ApiChannel>(`/admin/channels/${encodeURIComponent(editingName.value)}`, body)
      toast.success('渠道已更新')
    } else {
      const created = await api.post<ChannelCreatedResponse>('/admin/channels', body)
      toast.success('渠道已创建', created?.api_key_masked ? `密钥掩码 ${created.api_key_masked}` : undefined)
    }
    dialogOpen.value = false
    await load()
  } catch (error) {
    const message = error instanceof Error ? error.message : '保存失败'
    formError.value = message
    toast.error('保存失败', message)
  } finally {
    saving.value = false
  }
}

async function testChannel(row: ApiChannel) {
  testing.value = row.name
  try {
    // 注意：探测失败时后端仍返回 200 + { ok: false, error }
    const result = await api.post<ChannelTestResponse>(`/admin/channels/${encodeURIComponent(row.name)}/test`)
    if (result?.ok) toast.success('连通性测试通过', `延迟 ${result.latency_ms} ms`)
    else toast.error('连通性测试失败', result?.error ?? '上游未返回预期响应')
    await load()
  } catch (error) {
    toast.error('测试失败', error instanceof Error ? error.message : undefined)
  } finally {
    testing.value = ''
  }
}

async function toggleStatus(row: ApiChannel) {
  const next = row.status === 1 ? 2 : 1
  try {
    await api.patch<ApiChannel>(`/admin/channels/${encodeURIComponent(row.name)}`, { status: next })
    toast.success(next === 1 ? '已启用' : '已停用')
    await load()
  } catch (error) {
    toast.error('状态更新失败', error instanceof Error ? error.message : undefined)
  }
}

async function remove(row: ApiChannel) {
  if (!window.confirm(`删除渠道「${row.name}」？该操作为软删，会写审计日志。`)) return
  try {
    await api.del(`/admin/channels/${encodeURIComponent(row.name)}`)
    toast.success('渠道已删除')
    await load()
  } catch (error) {
    toast.error('删除失败', error instanceof Error ? error.message : undefined)
  }
}

onMounted(async () => {
  await Promise.all([load(), loadModels()])
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">渠道管理</h1>
        <p class="mt-1 text-xs text-text-2">
          渠道决定请求转发到哪个上游；权重用于排序，并发上限用信号量控制，熔断后自动半开。
          列表用渠道名称定位（后端不透出自增 id）。
        </p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
        <UiButton size="sm" @click="openCreate">新建渠道</UiButton>
      </div>
    </header>

    <div
      v-if="errorText"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：未展示伪造数据；需要 admin 角色与有效会话）
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'name', title: '渠道' },
          { key: 'type', title: '类型', hideOnMobile: true },
          { key: 'base_url', title: '上游地址', hideOnMobile: true },
          { key: 'groups', title: '分组', hideOnMobile: true },
          { key: 'weight', title: '权重', numeric: true },
          { key: 'max_conns', title: '并发', numeric: true, hideOnMobile: true },
          { key: 'status', title: '状态' },
          { key: 'last_tested_at', title: '最近测试', hideOnMobile: true },
          { key: 'actions', title: '操作', align: 'right' },
        ]"
        :rows="channels as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="还没有渠道，先创建一个"
        row-key="name"
      >
        <template #cell-name="{ row }">
          <div class="min-w-0">
            <p class="truncate text-text">{{ row.name }}</p>
            <p v-if="row.last_error" class="truncate text-[11px] text-tone-rose" :title="String(row.last_error)">
              {{ String(row.last_error).slice(0, 40) }}
            </p>
          </div>
        </template>
        <template #cell-type="{ row }">
          <code class="font-mono text-[11px] text-text-2">{{ row.type }}</code>
        </template>
        <template #cell-base_url="{ row }">
          <code class="font-mono text-[11px] text-text-3">{{ row.base_url ?? '—' }}</code>
        </template>
        <template #cell-groups="{ row }">
          <span class="text-[11px] text-text-2">{{ (row.groups as string[] | null)?.join(' / ') || '—' }}</span>
        </template>
        <template #cell-status="{ row }">
          <UiBadge :tone="statusOf(Number(row.status)).tone" dot>{{ statusOf(Number(row.status)).label }}</UiBadge>
        </template>
        <template #cell-last_tested_at="{ row }">
          <span class="font-mono text-[11px] text-text-3">
            {{ row.last_tested_at ? String(row.last_tested_at).slice(0, 19).replace('T', ' ') : '未测试' }}
          </span>
        </template>
        <template #cell-actions="{ row }">
          <div class="flex justify-end gap-1">
            <UiButton
              size="sm"
              variant="ghost"
              :loading="testing === row.name"
              @click="testChannel(row as unknown as ApiChannel)"
            >
              测试
            </UiButton>
            <UiButton size="sm" variant="ghost" @click="openEdit(row as unknown as ApiChannel)">编辑</UiButton>
            <UiButton size="sm" variant="ghost" @click="toggleStatus(row as unknown as ApiChannel)">
              {{ Number(row.status) === 1 ? '停用' : '启用' }}
            </UiButton>
            <UiButton size="sm" variant="ghost" @click="remove(row as unknown as ApiChannel)">删除</UiButton>
          </div>
        </template>
      </UiTable>
    </div>

    <UiDialog
      v-model:open="dialogOpen"
      :title="editingName ? `编辑渠道：${editingName}` : '新建渠道'"
      description="密钥只写不读：保存后列表与详情只显示掩码，留空表示保持原密钥不变。"
      size="lg"
    >
      <div class="grid gap-3 sm:grid-cols-2">
        <UiInput v-model="form.name" label="渠道名称" placeholder="例如：openai-主线路" required />
        <UiSelect v-model="form.type" :options="TYPE_OPTIONS" label="上游类型" />
        <UiInput v-model="form.base_url" label="上游地址" placeholder="https://api.openai.com/v1" required />
        <UiInput
          v-model="form.api_key"
          type="password"
          :label="editingName ? '轮换上游密钥（可选）' : '上游密钥'"
          :placeholder="apiKeyMasked || 'sk-...'"
          :hint="editingName ? `当前掩码 ${apiKeyMasked || '（未返回）'}；留空不轮换` : '保存后不可回读'"
          :required="!editingName"
        />
        <UiInput v-model="form.groups" label="渠道分组" placeholder="default, vip" hint="逗号分隔；用于按分组路由" />
        <UiInput v-model="form.priority" type="number" label="优先级" hint="数值越大越优先被选中" />
        <UiInput v-model="form.weight" type="number" label="权重" hint="同优先级内按权重加权" />
        <UiInput v-model="form.max_conns" type="number" label="最大并发" hint="超过并发上限的请求会选下一个渠道" />
        <UiInput v-model="form.timeout_ms" type="number" label="超时（毫秒）" hint="后端限制在 1000–600000 之间" />
        <UiInput v-model="form.proxy_url" label="代理地址（可选）" placeholder="http://127.0.0.1:7890" />
        <UiInput
          v-model="form.models"
          label="绑定模型（可选）"
          placeholder="gpt-4o-mini, deepseek-chat"
          class="sm:col-span-2"
          :hint="detailLoading ? '正在读取已绑定模型…' : '逗号分隔；留空表示保持原绑定（新建时置空则不绑定）'"
        />
        <p v-if="formError" class="text-xs text-danger sm:col-span-2">{{ formError }}</p>
      </div>

      <!-- 渠道价格：渠道 × 模型 × 单一分组，命中后不乘任何倍率 -->
      <section v-if="editingName" class="mt-5 border-t border-line pt-4">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
          <h3 class="text-[13px] font-semibold text-text">渠道价格（按分组单独定价）</h3>
          <span class="font-mono text-[11px] text-text-3">命中后不乘倍率</span>
        </div>
        <p class="mt-1.5 text-[11px] leading-relaxed text-text-2">
          给「本渠道 × 某模型 × 某一个分组」写一条单价（单位：元 / 百万 tokens）。请求命中这条组合时，
          最终扣费就是这条价格，分组倍率、模型倍率、时段倍率一律不再参与；未配置的模型仍按全局价 × 倍率。
          分组只能从本渠道已包含的分组里选——否则请求路由不到该渠道，价格永远不会命中。
        </p>

        <div
          v-if="priceError"
          class="mt-2 border border-danger bg-danger-soft px-2.5 py-1.5 text-[11px] text-danger"
        >
          {{ priceError }}
        </div>

        <div class="mt-3 grid gap-2 sm:grid-cols-2">
          <UiSelect v-model="priceForm.model_slug" :options="modelOptions" label="模型" />
          <UiSelect v-model="priceForm.group" :options="priceGroupOptions" label="分组（单一）" />
          <UiInput v-model="priceForm.input" type="number" label="输入价（元 / 百万 tokens）" placeholder="4" />
          <UiInput v-model="priceForm.output" type="number" label="输出价（元 / 百万 tokens）" placeholder="16" />
          <UiInput
            v-model="priceForm.cache_read"
            type="number"
            label="缓存命中输入价（可选）"
            placeholder="留空按 0"
            class="sm:col-span-2"
          />
        </div>
        <div class="mt-2 flex items-center justify-between gap-2">
          <span class="text-[11px] text-text-3">
            保存后立即生效（数据面有 30 秒进程内缓存，写入会计入审计日志）。
          </span>
          <UiButton size="sm" :loading="priceSaving" @click="addPrice">写入价格</UiButton>
        </div>

        <div class="mt-3 overflow-x-auto">
          <table class="w-full border-collapse text-left text-[11px]">
            <thead>
              <tr class="border-b border-line text-text-3">
                <th class="py-1.5 pr-2 font-medium">模型</th>
                <th class="py-1.5 pr-2 font-medium">分组</th>
                <th class="py-1.5 pr-2 text-right font-medium">输入</th>
                <th class="py-1.5 pr-2 text-right font-medium">输出</th>
                <th class="py-1.5 pr-2 text-right font-medium">缓存读</th>
                <th class="py-1.5 pr-2 font-medium">生效时间（UTC）</th>
                <th class="py-1.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-if="priceLoading">
                <td colspan="7" class="py-3 text-text-3">正在读取渠道价格…</td>
              </tr>
              <tr v-else-if="priceRows.length === 0">
                <td colspan="7" class="py-3 text-text-3">
                  还没有渠道价格：本渠道的全部模型都按全局价 × 倍率计费。
                </td>
              </tr>
              <template v-else>
                <tr v-for="row in priceRows" :key="row.id" class="border-b border-line/60">
                  <td class="py-1.5 pr-2 font-mono text-text">{{ row.model_slug }}</td>
                  <td class="py-1.5 pr-2 text-text-2">{{ row.group }}</td>
                  <td class="py-1.5 pr-2 text-right font-mono text-text-2">
                    {{ formatYuanPerMillion(row.price_input) }}
                  </td>
                  <td class="py-1.5 pr-2 text-right font-mono text-text-2">
                    {{ formatYuanPerMillion(row.price_output) }}
                  </td>
                  <td class="py-1.5 pr-2 text-right font-mono text-text-3">
                    {{ formatYuanPerMillion(row.price_cache_read) }}
                  </td>
                  <td class="py-1.5 pr-2 font-mono text-text-3">
                    {{ row.effective_from.slice(0, 19).replace('T', ' ') }}
                  </td>
                  <td class="py-1.5 text-right">
                    <UiButton size="sm" variant="ghost" @click="removePrice(row)">删除</UiButton>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>
      </section>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="saving" @click="submit">保存</UiButton>
      </template>
    </UiDialog>
  </div>
</template>