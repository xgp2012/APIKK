<script setup lang="ts">
/**
 * 管理后台 · 模型定价
 * 接口：GET|POST|PATCH /v1/admin/pricing、GET /v1/admin/models
 *
 * 角色守卫：改价需 root 或 step-up 2FA；改价后 INCR 价格表版本并广播，
 * 各实例重载 LRU（plan 7.2），node-server 形态下再由 revalidate webhook 刷新页面缓存。
 */
definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()

interface PricingRow {
  id: number | string
  model_slug: string
  group_name: string
  mode?: string
  price_input?: number
  price_output?: number
  effective_from?: string
}

const rows = ref<PricingRow[]>([])
const loading = ref(true)
const errorText = ref('')
const dialogOpen = ref(false)
const saving = ref(false)

const form = reactive({
  model_slug: 'gpt-4o-mini',
  group_name: 'default',
  price_input: '1080',
  price_output: '4320',
})

const groupOptions = GROUP_RATIOS.map(g => ({ value: g.name, label: `${g.name}（×${g.ratio}）` }))
const modelOptions = CATALOG.map(m => ({ value: m.slug, label: m.name }))

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<{ data?: PricingRow[] }>('/v1/admin/pricing')
    rows.value = payload.data ?? []
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '加载失败'
    rows.value = []
  } finally {
    loading.value = false
  }
}

async function save() {
  saving.value = true
  try {
    await api.post('/v1/admin/pricing', {
      model_slug: form.model_slug,
      group_name: form.group_name,
      mode: 'per_token',
      price_input: Number(form.price_input),
      price_output: Number(form.price_output),
    })
    toast.success('价格已提交', '版本号已自增，实例将重载价格表')
    dialogOpen.value = false
    await load()
  } catch (error) {
    toast.error('提交失败', error instanceof Error ? error.message : undefined)
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">模型定价</h1>
        <p class="mt-1 text-xs text-text-2">
          价格单位为「微元 / 1K tokens」（1 元 = 1,000,000 微元）。改价需 root 或 step-up 2FA，并保留变更历史。
        </p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">刷新</UiButton>
        <UiButton size="sm" @click="dialogOpen = true">新增价格</UiButton>
      </div>
    </header>

    <div class="mt-3 rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2 text-[11px] text-text-3">
      批量调价：支持 CSV 导入（列：model_slug, group_name, price_input, price_output, effective_from）。
      生效时间未来时间点会自动延时生效，避免正在进行的请求被中途改价。
    </div>

    <div v-if="errorText" class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose">
      {{ errorText }}
    </div>

    <div class="mt-4">
      <UiTable
        :columns="[
          { key: 'model_slug', title: '模型' },
          { key: 'group_name', title: '分组' },
          { key: 'mode', title: '模式', hideOnMobile: true },
          { key: 'price_input', title: '输入（元/百万）', numeric: true },
          { key: 'price_output', title: '输出（元/百万）', numeric: true },
          { key: 'effective_from', title: '生效时间', hideOnMobile: true },
        ]"
        :rows="rows as unknown as Record<string, unknown>[]"
        :loading="loading"
        empty-text="暂无价格配置（可先用下方表单新增一条）"
        dense
      >
        <template #cell-model_slug="{ row }">
          <code class="font-mono text-xs text-text">{{ row.model_slug }}</code>
        </template>
        <template #cell-group_name="{ row }">
          <UiBadge :tone="String(row.group_name) === 'svip' ? 'emerald' : String(row.group_name) === 'vip' ? 'violet' : 'cyan'">
            {{ row.group_name }}
          </UiBadge>
        </template>
        <template #cell-price_input="{ row }">
          {{ formatAmount(((Number(row.price_input) || 0) * 1000) / 1_000_000) }}
        </template>
        <template #cell-price_output="{ row }">
          {{ formatAmount(((Number(row.price_output) || 0) * 1000) / 1_000_000) }}
        </template>
      </UiTable>
    </div>

    <!-- 当前快照对照（前端内置快照，便于核对线上数据） -->
    <section class="mt-6">
      <h2 class="text-sm font-semibold text-text">目录快照对照</h2>
      <p class="mt-1 text-[11px] text-text-3">
        下表为前端内置快照（用于构建期兜底），上线后请以接口数据为准。
      </p>
      <div class="mt-2">
        <UiTable
          :columns="[
            { key: 'slug', title: '模型' },
            { key: 'input', title: '输入（微元/1K）', numeric: true },
            { key: 'output', title: '输出（微元/1K）', numeric: true },
          ]"
          :rows="CATALOG.map(m => ({ id: m.slug, slug: m.slug, input: m.priceInput, output: m.priceOutput }))"
          dense
        />
      </div>
    </section>

    <UiDialog v-model:open="dialogOpen" title="新增 / 调整价格" description="提交后价格表版本自增，各实例异步重载。">
      <div class="grid gap-3 sm:grid-cols-2">
        <UiSelect v-model="form.model_slug" :options="modelOptions" label="模型" />
        <UiSelect v-model="form.group_name" :options="groupOptions" label="分组" />
        <UiInput v-model="form.price_input" type="number" label="输入价（微元/1K）" hint="18000 = 18 元 / 百万 tokens" />
        <UiInput v-model="form.price_output" type="number" label="输出价（微元/1K）" />
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
        <UiButton size="sm" :loading="saving" @click="save">提交</UiButton>
      </template>
    </UiDialog>
  </div>
</template>