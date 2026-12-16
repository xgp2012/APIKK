<script setup lang="ts">
/**
 * 管理后台 · 模型目录与定价
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET    /admin/models                 → { data: ModelInfo[], total }（含未公开条目）
 *   POST   /admin/models                 { slug, display_name, provider, modality, context_len, max_output,
 *                                          description, features[], is_public, seo_title, seo_desc, sort_order }
 *   PATCH  /admin/models/{slug}          同上（未提交字段保留原值）
 *   DELETE /admin/models/{slug}          → 204
 *   GET    /admin/pricing                ?model_slug → { data: ModelPricing[], total }
 *   POST   /admin/pricing                按 (model_slug, group, effective_from) 追加一条生效价
 *   DELETE /admin/pricing/{id}           → 204（后端列表不回显 id，故界面暂不提供行内删除）
 *
 * 价格单位：price_* 均为「微元 / 1K tokens」；展示为「元 / 百万 tokens」= micro / 1000。
 */
import type {
  ApiListResponse,
  ApiModelInfo,
  ApiPricing,
} from '~/utils/api-types'
import { formatAmount, yuanPerMillion } from '~/utils/pricing'

definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()

const MODE_OPTIONS = [
  { value: 'per_token', label: '按 token（per_token）' },
  { value: 'per_call', label: '按次（per_call）' },
  { value: 'per_second', label: '按秒（per_second）' },
  { value: 'tiered', label: '阶梯（tiered）' },
]

/* ---------------------------------------------------------------- 定价 */

const pricing = ref<ApiPricing[]>([])
const pricingLoading = ref(true)
const pricingError = ref('')
const pricingDialogOpen = ref(false)
const pricingSaving = ref(false)
const pricingFormError = ref('')

// 分组下拉：真实分组（/api/v1/site）+ 定价表里已出现过的分组，避免写死倍率
const { facts } = useSiteFacts()
const groupOptions = computed(() => {
  const names = new Set<string>((facts.value?.groups ?? []).map(g => g.name))
  for (const p of pricing.value) names.add(p.group)
  return Array.from(names)
    .sort()
    .map((name) => {
      const ratio = facts.value?.groups.find(g => g.name === name)?.ratio
      return { value: name, label: ratio === undefined ? name : `${name}（×${ratio}）` }
    })
})

const pricingForm = reactive({
  model_slug: '',
  group: 'default',
  mode: 'per_token',
  price_input: '0',
  price_output: '0',
  price_cache_read: '0',
  price_cache_write: '0',
  price_reasoning: '0',
  price_per_call: '0',
  effective_from: '',
})

/* ---------------------------------------------------------------- 模型目录 */

const models = ref<ApiModelInfo[]>([])
const modelsLoading = ref(true)
const modelsError = ref('')
const modelDialogOpen = ref(false)
const modelSaving = ref(false)
const modelFormError = ref('')
const modelEditingSlug = ref('')

const modelForm = reactive({
  slug: '',
  display_name: '',
  provider: 'openai',
  modality: 'text',
  context_len: '',
  max_output: '',
  description: '',
  features: '',
  is_public: true,
  sort_order: '0',
})

const modelOptions = computed(() => {
  const fromApi = models.value.map(item => ({ value: item.slug, label: `${item.display_name}（${item.slug}）` }))
  if (fromApi.length) return fromApi
  return CATALOG.map(item => ({ value: item.slug, label: `${item.name}（${item.slug}）` }))
})

/** 微元/1K → 元/百万（展示） */
const perMillion = (micro: number) => formatAmount(yuanPerMillion(Number(micro) || 0))

async function loadPricing() {
  pricingLoading.value = true
  pricingError.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiPricing>>('/admin/pricing')
    pricing.value = payload?.data ?? []
  } catch (error) {
    pricing.value = []
    pricingError.value = error instanceof Error ? error.message : '定价加载失败'
  } finally {
    pricingLoading.value = false
  }
}

async function loadModels() {
  modelsLoading.value = true
  modelsError.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiModelInfo>>('/admin/models')
    models.value = payload?.data ?? []
  } catch (error) {
    models.value = []
    modelsError.value = error instanceof Error ? error.message : '模型目录加载失败'
  } finally {
    modelsLoading.value = false
  }
}

function openPricingCreate() {
  pricingFormError.value = ''
  pricingForm.model_slug = modelOptions.value[0]?.value ?? ''
  pricingForm.group = 'default'
  pricingForm.mode = 'per_token'
  pricingForm.price_input = '0'
  pricingForm.price_output = '0'
  pricingForm.price_cache_read = '0'
  pricingForm.price_cache_write = '0'
  pricingForm.price_reasoning = '0'
  pricingForm.price_per_call = '0'
  pricingForm.effective_from = ''
  pricingDialogOpen.value = true
}

async function savePricing() {
  pricingFormError.value = ''
  if (!pricingForm.model_slug) {
    pricingFormError.value = '请选择模型（需先在模型目录中存在）'
    return
  }
  const numbers = [
    pricingForm.price_input,
    pricingForm.price_output,
    pricingForm.price_cache_read,
    pricingForm.price_cache_write,
    pricingForm.price_reasoning,
    pricingForm.price_per_call,
  ].map(value => Number(value || 0))
  if (numbers.some(value => !Number.isFinite(value) || value < 0)) {
    pricingFormError.value = '价格必须是非负整数（微元 / 1K tokens）'
    return
  }
  pricingSaving.value = true
  try {
    await api.post<ApiPricing>('/admin/pricing', {
      model_slug: pricingForm.model_slug,
      group: pricingForm.group || 'default',
      mode: pricingForm.mode,
      price_input: numbers[0],
      price_output: numbers[1],
      price_cache_read: numbers[2],
      price_cache_write: numbers[3],
      price_reasoning: numbers[4],
      price_per_call: numbers[5],
      // 空值交给后端按「立即生效」处理
      effective_from: pricingForm.effective_from.trim() || undefined,
    })
    toast.success('价格已提交', '按 (model, group, 生效时间) 追加一条记录，历史价格保留')
    pricingDialogOpen.value = false
    await loadPricing()
  } catch (error) {
    const message = error instanceof Error ? error.message : '提交失败'
    pricingFormError.value = message
    toast.error('提交失败', message)
  } finally {
    pricingSaving.value = false
  }
}

function openModelCreate() {
  modelEditingSlug.value = ''
  modelFormError.value = ''
  modelForm.slug = ''
  modelForm.display_name = ''
  modelForm.provider = 'openai'
  modelForm.modality = 'text'
  modelForm.context_len = ''
  modelForm.max_output = ''
  modelForm.description = ''
  modelForm.features = ''
  modelForm.is_public = true
  modelForm.sort_order = '0'
  modelDialogOpen.value = true
}

function openModelEdit(row: ApiModelInfo) {
  modelEditingSlug.value = row.slug
  modelFormError.value = ''
  modelForm.slug = row.slug
  modelForm.display_name = row.display_name
  modelForm.provider = row.provider
  modelForm.modality = row.modality
  modelForm.context_len = row.context_len ? String(row.context_len) : ''
  modelForm.max_output = row.max_output ? String(row.max_output) : ''
  modelForm.description = row.description ?? ''
  modelForm.features = (row.features ?? []).join(', ')
  modelForm.is_public = row.is_public
  modelForm.sort_order = String(row.sort_order ?? 0)
  modelDialogOpen.value = true
}

async function saveModel() {
  modelFormError.value = ''
  if (!modelForm.slug.trim()) {
    modelFormError.value = '模型 slug 不能为空'
    return
  }
  if (!modelForm.display_name.trim()) {
    modelFormError.value = '展示名不能为空'
    return
  }
  modelSaving.value = true
  try {
    const body = {
      slug: modelForm.slug.trim(),
      display_name: modelForm.display_name.trim(),
      provider: modelForm.provider.trim() || 'openai',
      modality: modelForm.modality.trim() || 'text',
      context_len: modelForm.context_len ? Number(modelForm.context_len) : undefined,
      max_output: modelForm.max_output ? Number(modelForm.max_output) : undefined,
      description: modelForm.description.trim() || undefined,
      features: modelForm.features
        .split(',')
        .map(item => item.trim())
        .filter(Boolean),
      is_public: modelForm.is_public,
      sort_order: Number(modelForm.sort_order || 0),
    }
    if (modelEditingSlug.value) {
      await api.patch<ApiModelInfo>(`/admin/models/${encodeURIComponent(modelEditingSlug.value)}`, body)
      toast.success('模型已更新', '目录缓存已失效，各实例会重新加载')
    } else {
      await api.post<ApiModelInfo>('/admin/models', body)
      toast.success('模型已创建', '目录缓存已失效')
    }
    modelDialogOpen.value = false
    await loadModels()
  } catch (error) {
    const message = error instanceof Error ? error.message : '保存失败'
    modelFormError.value = message
    toast.error('保存失败', message)
  } finally {
    modelSaving.value = false
  }
}

async function togglePublic(row: ApiModelInfo) {
  try {
    await api.patch<ApiModelInfo>(`/admin/models/${encodeURIComponent(row.slug)}`, {
      slug: row.slug,
      display_name: row.display_name,
      provider: row.provider,
      modality: row.modality,
      is_public: !row.is_public,
    })
    toast.success(row.is_public ? '已下架' : '已上架')
    await loadModels()
  } catch (error) {
    toast.error('操作失败', error instanceof Error ? error.message : undefined)
  }
}

async function removeModel(row: ApiModelInfo) {
  if (!window.confirm(`删除模型「${row.slug}」？目录与价格缓存会立即失效。`)) return
  try {
    await api.del(`/admin/models/${encodeURIComponent(row.slug)}`)
    toast.success('模型已删除')
    await loadModels()
    await loadPricing()
  } catch (error) {
    toast.error('删除失败', error instanceof Error ? error.message : undefined)
  }
}

/** 定价行内删除：后端需要 pricing id，但 ModelPricing.id 为 `json:"-"`，列表拿不到 id —— 保持骨架提示 */
function pricingDeleteUnavailable() {
  toast.info('暂不支持删除历史价', '后端 /admin/pricing 列表未回显定价 id；改价请追加一条新价（旧价自动失效）')
}

onMounted(() => {
  loadPricing()
  loadModels()
})
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">模型与定价</h1>
        <p class="mt-1 text-xs text-text-2">
          价格单位为「微元 / 1K tokens」（1 元 = 1,000,000 微元）；表格展示为「元 / 百万 tokens」。
          改价 / 上下架会触发目录缓存失效。
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <UiButton size="sm" variant="ghost" :loading="pricingLoading" @click="loadPricing">刷新定价</UiButton>
        <UiButton size="sm" @click="openPricingCreate">新增价格</UiButton>
      </div>
    </header>

    <div
      v-if="pricingError"
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      定价：{{ pricingError }}（骨架占位）
    </div>

    <!-- 定价 -->
    <section class="mt-4">
      <h2 class="text-sm font-semibold text-text">当前定价（GET /admin/pricing）</h2>
      <p class="mt-1 text-[11px] text-text-3">
        同一 (模型, 分组) 可能有多条历史价；消费侧按 effective_from 取最新一条生效价。
      </p>
      <div class="mt-2">
        <UiTable
          :columns="[
            { key: 'model_slug', title: '模型' },
            { key: 'group', title: '分组' },
            { key: 'mode', title: '计费模式', hideOnMobile: true },
            { key: 'price_input', title: '输入（元/百万）', numeric: true },
            { key: 'price_output', title: '输出（元/百万）', numeric: true },
            { key: 'price_cache_read', title: '缓存读', numeric: true, hideOnMobile: true },
            { key: 'price_per_call', title: '按次（微元）', numeric: true, hideOnMobile: true },
            { key: 'effective_from', title: '生效时间', hideOnMobile: true },
            { key: 'actions', title: '操作', align: 'right' },
          ]"
          :rows="pricing as unknown as Record<string, unknown>[]"
          :loading="pricingLoading"
          empty-text="暂无价格配置，点「新增价格」创建第一条"
          dense
        >
          <template #cell-model_slug="{ row }">
            <code class="font-mono text-xs text-text">{{ row.model_slug }}</code>
          </template>
          <template #cell-group="{ row }">
            <UiBadge :tone="String(row.group) === 'svip' ? 'emerald' : String(row.group) === 'vip' ? 'violet' : 'cyan'">
              {{ row.group }}
            </UiBadge>
          </template>
          <template #cell-price_input="{ row }">{{ perMillion(Number(row.price_input)) }}</template>
          <template #cell-price_output="{ row }">{{ perMillion(Number(row.price_output)) }}</template>
          <template #cell-effective_from="{ row }">
            <span class="font-mono text-[11px]">{{ String(row.effective_from ?? '').slice(0, 19).replace('T', ' ') }}</span>
          </template>
          <template #cell-actions>
            <div class="flex justify-end">
              <UiButton size="sm" variant="ghost" @click="pricingDeleteUnavailable">删除</UiButton>
            </div>
          </template>
        </UiTable>
      </div>
    </section>

    <!-- 模型目录 -->
    <section class="mt-6">
      <div class="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2 class="text-sm font-semibold text-text">模型目录（GET /admin/models）</h2>
          <p class="mt-1 text-[11px] text-text-3">
            含未公开条目；is_public=false 的模型不会出现在营销页与控制面 /models。
          </p>
        </div>
        <div class="flex gap-2">
          <UiButton size="sm" variant="ghost" :loading="modelsLoading" @click="loadModels">刷新</UiButton>
          <UiButton size="sm" variant="outline" @click="openModelCreate">新建模型</UiButton>
        </div>
      </div>

      <div
        v-if="modelsError"
        class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
      >
        {{ modelsError }}（骨架占位）
      </div>

      <div class="mt-2">
        <UiTable
          :columns="[
            { key: 'slug', title: 'slug' },
            { key: 'display_name', title: '展示名' },
            { key: 'provider', title: '厂商', hideOnMobile: true },
            { key: 'modality', title: '模态', hideOnMobile: true },
            { key: 'context_len', title: '上下文', numeric: true, hideOnMobile: true },
            { key: 'max_output', title: '最大输出', numeric: true, hideOnMobile: true },
            { key: 'is_public', title: '公开' },
            { key: 'sort_order', title: '排序', numeric: true, hideOnMobile: true },
            { key: 'actions', title: '操作', align: 'right' },
          ]"
          :rows="models as unknown as Record<string, unknown>[]"
          :loading="modelsLoading"
          empty-text="目录为空（可先从 CATALOG 快照导入）"
          row-key="slug"
          dense
        >
          <template #cell-slug="{ row }">
            <code class="font-mono text-xs text-text">{{ row.slug }}</code>
          </template>
          <template #cell-display_name="{ row }">
            <div class="min-w-0">
              <p class="truncate text-text">{{ row.display_name }}</p>
              <p class="truncate text-[11px] text-text-3">{{ row.description ?? '—' }}</p>
            </div>
          </template>
          <template #cell-is_public="{ row }">
            <UiBadge :tone="row.is_public ? 'emerald' : 'neutral'" dot>{{ row.is_public ? '已上架' : '未公开' }}</UiBadge>
          </template>
          <template #cell-context_len="{ row }">{{ row.context_len ?? '—' }}</template>
          <template #cell-max_output="{ row }">{{ row.max_output ?? '—' }}</template>
          <template #cell-actions="{ row }">
            <div class="flex justify-end gap-1">
              <UiButton size="sm" variant="ghost" @click="openModelEdit(row as unknown as ApiModelInfo)">编辑</UiButton>
              <UiButton size="sm" variant="ghost" @click="togglePublic(row as unknown as ApiModelInfo)">
                {{ row.is_public ? '下架' : '上架' }}
              </UiButton>
              <UiButton size="sm" variant="ghost" @click="removeModel(row as unknown as ApiModelInfo)">删除</UiButton>
            </div>
          </template>
        </UiTable>
      </div>
    </section>

    <!-- 定价弹窗 -->
    <UiDialog
      v-model:open="pricingDialogOpen"
      title="新增 / 调整价格"
      description="按 (模型, 分组, 生效时间) 追加记录；历史价格保留用于变更追溯。"
      size="lg"
    >
      <div class="grid gap-3 sm:grid-cols-2">
        <UiSelect v-model="pricingForm.model_slug" :options="modelOptions" label="模型" />
        <UiSelect v-model="pricingForm.group" :options="groupOptions" label="分组" />
        <UiSelect v-model="pricingForm.mode" :options="MODE_OPTIONS" label="计费模式" />
        <UiInput
          v-model="pricingForm.effective_from"
          label="生效时间（可选，RFC3339）"
          placeholder="2026-01-01T00:00:00Z"
          hint="留空表示立即生效；未来时间会延时生效"
        />
        <UiInput v-model="pricingForm.price_input" type="number" label="输入价（微元/1K）" hint="18000 = 18 元 / 百万 tokens" />
        <UiInput v-model="pricingForm.price_output" type="number" label="输出价（微元/1K）" />
        <UiInput v-model="pricingForm.price_cache_read" type="number" label="缓存读价（微元/1K）" />
        <UiInput v-model="pricingForm.price_cache_write" type="number" label="缓存写价（微元/1K）" />
        <UiInput v-model="pricingForm.price_reasoning" type="number" label="推理 token 价（微元/1K）" />
        <UiInput v-model="pricingForm.price_per_call" type="number" label="按次价（微元/次）" />
        <p v-if="pricingFormError" class="text-xs text-danger sm:col-span-2">{{ pricingFormError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="pricingSaving" @click="savePricing">提交</UiButton>
      </template>
    </UiDialog>

    <!-- 模型弹窗 -->
    <UiDialog
      v-model:open="modelDialogOpen"
      :title="modelEditingSlug ? `编辑模型：${modelEditingSlug}` : '新建模型'"
      description="未提交的可选字段会保留原值；公开状态决定是否出现在营销页。"
      size="lg"
    >
      <div class="grid gap-3 sm:grid-cols-2">
        <UiInput v-model="modelForm.slug" label="slug" placeholder="gpt-4o-mini" :disabled="Boolean(modelEditingSlug)" required />
        <UiInput v-model="modelForm.display_name" label="展示名" placeholder="GPT-4o mini" required />
        <UiInput v-model="modelForm.provider" label="厂商" placeholder="openai / anthropic / deepseek" />
        <UiInput v-model="modelForm.modality" label="模态" placeholder="text / vision / audio" />
        <UiInput v-model="modelForm.context_len" type="number" label="上下文长度（tokens）" />
        <UiInput v-model="modelForm.max_output" type="number" label="最大输出（tokens）" />
        <UiInput v-model="modelForm.sort_order" type="number" label="排序（越小越靠前）" />
        <UiInput v-model="modelForm.features" label="能力标签（逗号分隔）" placeholder="streaming, tools, vision" />
        <UiInput v-model="modelForm.description" label="简介" class="sm:col-span-2" />
        <label class="flex items-center gap-2 text-xs text-text-2 sm:col-span-2">
          <input v-model="modelForm.is_public" type="checkbox" class="size-4 accent-[var(--primary)]">
          在营销页与控制面 /models 中公开
        </label>
        <p v-if="modelFormError" class="text-xs text-danger sm:col-span-2">{{ modelFormError }}</p>
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="modelSaving" @click="saveModel">保存</UiButton>
      </template>
    </UiDialog>
  </div>
</template>