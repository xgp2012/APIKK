<script setup lang="ts">
/**
 * 管理后台 · 系统设置
 *
 * 接口：
 *   GET   /admin/settings          → { settings: Record<string,string>, note }
 *   PATCH /admin/settings          { settings: { "site:name": "GateHub" } } → { updated, keys }
 *   GET   /admin/site/assets       → { data: 素材元数据[], max_bytes, kinds }
 *   POST  /admin/site/assets/{kind}   （body 为图片原始字节，非 JSON）
 *   DELETE /admin/site/assets/{kind}
 *
 * 结构：
 *   1. 品牌与站点（结构化表单：站名、标题模板、Logo/Favicon/OG 上传）—— 最常用，放最上面；
 *   2. 其余设置键（按前缀分组的自由编辑器）—— 支付、返佣等低频高危配置；
 *   3. 新增设置项（给尚未收录的键留出口）。
 *
 * 关键规则：
 * - settings.v 是 JSON 列：后端把「非 JSON 纯文本」自动包成 JSON 字符串，公告可直接填中文；
 * - 含 key/secret/password/token/dsn/private 字样的键读取时统一返回 "******"，
 *   保存时必须填新值（否则会把掩码写回去）；未改动的脱敏项不会提交；
 * - PATCH 需要 root 或 step-up 票据（改支付/返佣比例属高危），失败会自动弹验证码框；
 * - 图片素材只接受位图（PNG/JPEG/WebP，favicon 额外支持 ICO），不接受 SVG。
 */
import type {
  AdminSettingsResponse,
  AdminSiteAsset,
  AdminSiteAssetsResponse,
  SettingsPatchResponse,
} from '~/utils/api-types'

definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()
const stepUp = useStepUp()
const { open: stepUpOpen, submitting: stepUpSubmitting, errorText: stepUpError } = stepUp
// 素材/文本保存后重新拉 /api/v1/site，让左侧导航与页脚立刻用上新品牌
const { load: reloadFacts } = useSiteFacts()

type AssetKind = 'logo' | 'favicon' | 'og'

/** 分组标题（按前缀归类，未知前缀落到「其它」） */
const GROUP_TITLES: Record<string, { title: string; desc: string }> = {
  'site:': { title: '站点', desc: '品牌以外的站点信息（域名、公告、SEO）' },
  'seo:': { title: 'SEO', desc: '默认标题与描述（页面未声明时使用）' },
  'register:': { title: '注册', desc: '是否开放注册、是否需要邮箱验证' },
  'recharge:': { title: '充值', desc: '首充赠送与阶梯赠送（JSON）' },
  'billing:': { title: '计费', desc: '币种与「1 元 = 多少微元」的换算基准' },
  'affiliate:': { title: '分销', desc: '两级返佣比例、冷却期、最低提现额' },
  'ratelimit:': { title: '限速', desc: '全局 RPM / TPM / 并发上限' },
  'pay:': { title: '支付', desc: '易支付开关与商户配置（敏感值脱敏）' },
  'usage:': { title: '用量', desc: '用量日志保留天数' },
  'audit:': { title: '审计', desc: '审计日志保留天数' },
  'usergroup:': { title: '用户分组', desc: '分组倍率 / 限额定义（JSON）' },
}

/**
 * 品牌文本字段：结构化编辑，只是更友好的 settings 视图（保存仍走同一个 PATCH）。
 * `defaultHint` 说明「留空会发生什么」——默认值只在服务端定义，前端不复制一份。
 */
const BRAND_TEXT_FIELDS: Array<{ key: string; label: string; hint: string; placeholder?: string }> = [
  { key: 'site:name', label: '站点名', hint: '留空回落到服务端默认站名', placeholder: 'Acme 网关' },
  { key: 'site:title', label: '标题模板', hint: '{page}=页面名，{site}=站点名；必须包含其中一个', placeholder: '{page} · {site}' },
  { key: 'site:description', label: '站点简介', hint: '作为默认 meta description / OG 描述', placeholder: '内部统一模型入口' },
  { key: 'site:footer_text', label: '页脚文案', hint: '支持 {site} / {year}；留空用默认版权行', placeholder: '© {year} {site} · 保留所有权利' },
  { key: 'site:icp', label: '备案号', hint: '显示在页脚并链到工信部查询页', placeholder: '京ICP备 00000000 号' },
  { key: 'site:support_email', label: '客服邮箱', hint: '显示为页脚 mailto 链接', placeholder: 'ops@example.com' },
  {
    key: 'site:social',
    label: '社交链接（JSON 数组）',
    hint: '最多 8 条，只接受 http(s) 地址',
    placeholder: '[{"label":"GitHub","url":"https://github.com/acme"}]',
  },
]

/** 素材槽位：上传优先，未上传时用外链地址。 */
const ASSET_SLOTS: Array<{ kind: AssetKind; label: string; extKey: string; hint: string; accept: string }> = [
  {
    kind: 'logo',
    label: '站点 Logo',
    extKey: 'site:logo_url',
    hint: '建议高度 48px 左右的透明底 PNG；未设置时回落到站点名首字母字标',
    accept: 'image/png,image/jpeg,image/webp',
  },
  {
    kind: 'favicon',
    label: 'Favicon',
    extKey: 'site:favicon_url',
    hint: '建议 32×32 或 256×256 的 PNG/ICO',
    accept: 'image/png,image/jpeg,image/webp,image/x-icon,image/vnd.microsoft.icon',
  },
  {
    kind: 'og',
    label: '社交分享图（OG）',
    extKey: 'site:og_image_url',
    hint: '推荐 1200×630 的 PNG/JPEG',
    accept: 'image/png,image/jpeg,image/webp',
  },
]

const settings = ref<Record<string, string>>({})
const draft = ref<Record<string, string>>({})
const note = ref('')
const loading = ref(true)
const saving = ref(false)
const errorText = ref('')
const formError = ref('')

const newKey = ref('')
const newValue = ref('')

/** 已上传素材（kind → 元数据） */
const assets = ref<Partial<Record<AssetKind, AdminSiteAsset>>>({})
const assetsMax = ref(512 * 1024)
const uploadingKind = ref<AssetKind | ''>('')
const assetError = ref('')

const isMasked = (value: string | undefined) => value === '******'

/** 结构化字段读写：键不存在时按空串处理，改动时自动补进待保存集合 */
function textOf(key: string): string {
  return draft.value[key] ?? ''
}
function setText(key: string, value: string) {
  draft.value = { ...draft.value, [key]: value }
}

/** 已修改且非空掩码的键 */
const dirtyKeys = computed(() =>
  Object.keys(draft.value).filter(key => {
    const next = draft.value[key] ?? ''
    if (next === (settings.value[key] ?? '')) return false
    // 原本是掩码且用户没填新值 → 不提交，避免把 ****** 写进库里
    return !(isMasked(settings.value[key]) && isMasked(next))
  }),
)

/** 品牌字段之外的自由编辑分组（结构化字段已在上面单独渲染，避免两处编辑同一键） */
const BRAND_KEYS = computed(() => new Set(BRAND_TEXT_FIELDS.map(item => item.key).concat(ASSET_SLOTS.map(slot => slot.extKey))))

const groups = computed(() => {
  const buckets = new Map<string, { key: string; value: string }[]>()
  for (const key of Object.keys(draft.value).sort()) {
    if (BRAND_KEYS.value.has(key)) continue
    const prefix = key.includes(':') ? `${key.split(':')[0]}:` : 'other:'
    if (!buckets.has(prefix)) buckets.set(prefix, [])
    buckets.get(prefix)!.push({ key, value: draft.value[key] ?? '' })
  }
  return [...buckets.entries()].map(([prefix, items]) => ({
    prefix,
    title: GROUP_TITLES[prefix]?.title ?? '其它',
    desc: GROUP_TITLES[prefix]?.desc ?? '自定义键',
    items,
  }))
})

/** 浏览器标题实时预览（用当前草稿值，保存前就能看到效果） */
const titlePreview = computed(() =>
  applyTitleTemplate(
    textOf('site:title').trim() || '{page} · {site}',
    '价格 · 计费说明',
    textOf('site:name').trim() || '（默认站名）',
  ),
)

/** 槽位当前生效的图片地址：上传优先，其次外链 */
function slotPreview(kind: AssetKind, extKey: string): string {
  return assets.value[kind]?.url || textOf(extKey).trim()
}

function kb(bytes: number): string {
  return bytes < 1024 ? `${bytes} B` : `${Math.round(bytes / 1024)} KB`
}

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<AdminSettingsResponse>('/admin/settings')
    settings.value = { ...(payload?.settings ?? {}) }
    draft.value = { ...(payload?.settings ?? {}) }
    note.value = payload?.note ?? ''
  } catch (error) {
    settings.value = {}
    draft.value = {}
    note.value = ''
    errorText.value = error instanceof Error ? error.message : '设置加载失败'
  } finally {
    loading.value = false
  }
  await loadAssets()
}

/** 素材列表是可选能力：接口不存在（旧后端）时静默降级为空，不影响设置编辑 */
async function loadAssets() {
  try {
    const payload = await api.get<AdminSiteAssetsResponse>('/admin/site/assets')
    const map: Partial<Record<AssetKind, AdminSiteAsset>> = {}
    for (const item of payload?.data ?? []) map[item.kind] = item
    assets.value = map
    if (payload?.max_bytes) assetsMax.value = payload.max_bytes
  } catch {
    assets.value = {}
  }
}

function addKey() {
  formError.value = ''
  const key = newKey.value.trim()
  if (!key) {
    formError.value = '设置键不能为空'
    return
  }
  if (!/^[\w.:-]{1,191}$/.test(key)) {
    formError.value = '设置键只允许字母、数字、下划线、点、冒号、连字符（最长 191）'
    return
  }
  if (key in draft.value) {
    formError.value = `键 ${key} 已存在，直接编辑即可`
    return
  }
  draft.value = { ...draft.value, [key]: newValue.value }
  newKey.value = ''
  newValue.value = ''
}

async function save() {
  formError.value = ''
  const keys = dirtyKeys.value
  if (!keys.length) {
    formError.value = '没有检测到任何修改'
    return
  }
  const updates: Record<string, string> = {}
  for (const key of keys) updates[key] = draft.value[key] ?? ''

  saving.value = true
  try {
    await stepUp.run(
      headers =>
        api.patch<SettingsPatchResponse>('/admin/settings', { settings: updates }, { headers }),
      async result => {
        toast.success('设置已保存', `更新 ${result?.updated ?? keys.length} 项：${(result?.keys ?? keys).join(', ')}`)
        await load()
        // 品牌改动立刻反映到导航与标题
        await reloadFacts(true)
      },
    )
  } catch (error) {
    formError.value = error instanceof Error ? error.message : '保存失败'
  } finally {
    saving.value = false
  }
}

/** 上传素材：body 直接是图片字节（后端按魔数校验，不信 Content-Type） */
async function uploadAsset(kind: AssetKind, event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = '' // 允许连续选同一个文件
  if (!file) return

  assetError.value = ''
  if (file.size > assetsMax.value) {
    assetError.value = `文件 ${kb(file.size)} 超过上限 ${kb(assetsMax.value)}`
    return
  }
  const slot = ASSET_SLOTS.find(item => item.kind === kind)
  uploadingKind.value = kind
  try {
    const asset = await api.request<AdminSiteAsset>(`/admin/site/assets/${kind}`, {
      method: 'POST',
      body: file,
      contentType: file.type || 'application/octet-stream',
    })
    assets.value = { ...assets.value, [kind]: asset }
    await reloadFacts(true)
    toast.success('素材已上传', `${slot?.label ?? kind} · ${kb(asset.size)}`)
  } catch (error) {
    assetError.value = error instanceof Error ? error.message : '上传失败'
  } finally {
    uploadingKind.value = ''
  }
}

async function removeAsset(kind: AssetKind) {
  assetError.value = ''
  uploadingKind.value = kind
  try {
    await api.del(`/admin/site/assets/${kind}`)
    const next: Partial<Record<AssetKind, AdminSiteAsset>> = {}
    for (const [key, value] of Object.entries(assets.value)) {
      if (key !== kind && value) next[key as AssetKind] = value
    }
    assets.value = next
    await reloadFacts(true)
    toast.success('素材已删除', '该槽位将回落到外链地址或默认样式')
  } catch (error) {
    assetError.value = error instanceof Error ? error.message : '删除失败'
  } finally {
    uploadingKind.value = ''
  }
}

function reset() {
  draft.value = { ...settings.value }
  formError.value = ''
  assetError.value = ''
}

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">系统设置</h1>
        <p class="mt-1 text-xs text-text-2">
          {{ note || '值以 JSON 文本存储；纯文本会被自动包成 JSON 字符串。修改设置会写审计，且需要 root 或 step-up 票据。' }}
        </p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="ghost" :disabled="!dirtyKeys.length" @click="reset">还原改动</UiButton>
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">重新加载</UiButton>
        <UiButton size="sm" :loading="saving" :disabled="!dirtyKeys.length" @click="save">
          保存{{ dirtyKeys.length ? `（${dirtyKeys.length}）` : '' }}
        </UiButton>
      </div>
    </header>

    <div
      v-if="errorText"
      class="mt-3 border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：配置项为空，未展示伪造数据，需要 admin 角色与有效会话）
    </div>

    <div v-if="formError" class="mt-3 border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-xs text-tone-amber">
      {{ formError }}
    </div>

    <div v-if="dirtyKeys.length" class="mt-3 border border-tone-cyan-soft bg-tone-cyan-soft px-3 py-2 text-xs text-tone-cyan">
      待保存 {{ dirtyKeys.length }} 项：<code class="font-mono">{{ dirtyKeys.join(' · ') }}</code>
    </div>

    <div v-if="loading" class="mt-4 space-y-3">
      <UiSkeleton v-for="index in 3" :key="index" height="120px" rounded="base" />
    </div>

    <template v-else>
      <!-- ---------------- 品牌与站点 ---------------- -->
      <UiCard class="mt-4" padding="md">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
          <div>
            <h2 class="text-sm font-semibold text-text">品牌与站点</h2>
            <p class="mt-0.5 text-[11px] text-text-3">
              站点名、标题模板与徽标会立即应用到导航、浏览器标题与页脚；默认值由服务端提供，留空即回落。
            </p>
          </div>
          <p class="font-mono text-[11px] text-text-2">
            标题预览 / {{ titlePreview }}
          </p>
        </div>

        <div class="mt-4 grid gap-5 lg:grid-cols-2">
          <!-- 文本 -->
          <div class="space-y-3">
            <div v-for="field in BRAND_TEXT_FIELDS" :key="field.key">
              <div class="flex items-center justify-between gap-2">
                <label :for="`brand-${field.key}`" class="text-xs font-medium text-text-2">{{ field.label }}</label>
                <code class="font-mono text-[10px] text-text-3">{{ field.key }}</code>
              </div>
              <UiInput
                :id="`brand-${field.key}`"
                :model-value="textOf(field.key)"
                size="sm"
                :placeholder="field.placeholder"
                class="mt-1"
                @update:model-value="value => setText(field.key, value)"
              />
              <p class="mt-1 text-[11px] leading-relaxed text-text-3">{{ field.hint }}</p>
            </div>
          </div>

          <!-- 素材 -->
          <div class="space-y-3">
            <div v-if="assetError" class="border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-[11px] text-tone-amber">
              {{ assetError }}
            </div>
            <div class="flex items-baseline justify-between">
              <p class="text-xs font-medium text-text-2">图片素材</p>
              <p class="text-[10px] text-text-3">上限 {{ kb(assetsMax) }} · 仅 PNG/JPEG/WebP</p>
            </div>

            <div
              v-for="slot in ASSET_SLOTS"
              :key="slot.kind"
              class="border border-border bg-surface-2/50 p-3"
            >
              <div class="flex items-start justify-between gap-3">
                <div class="min-w-0">
                  <p class="text-xs font-medium text-text">{{ slot.label }}</p>
                  <p class="mt-0.5 text-[11px] leading-relaxed text-text-3">{{ slot.hint }}</p>
                </div>
                <div class="flex shrink-0 items-center gap-2">
                  <UiBadge v-if="assets[slot.kind]" tone="neutral">已上传</UiBadge>
                  <UiBadge v-else-if="textOf(slot.extKey)" tone="neutral">外链</UiBadge>
                  <UiBadge v-else tone="neutral">未设置</UiBadge>
                </div>
              </div>

              <div class="mt-2 flex items-center gap-3">
                <div class="flex h-12 w-24 shrink-0 items-center justify-center border border-border bg-paper p-1">
                  <img
                    v-if="slotPreview(slot.kind, slot.extKey)"
                    :src="slotPreview(slot.kind, slot.extKey)"
                    :alt="slot.label"
                    class="max-h-10 w-auto max-w-full object-contain"
                    decoding="async"
                  >
                  <span v-else class="text-[10px] text-text-3">无</span>
                </div>

                <div class="min-w-0 flex-1">
                  <p v-if="assets[slot.kind]" class="font-mono text-[10px] text-text-3">
                    {{ assets[slot.kind]?.content_type }} · {{ kb(assets[slot.kind]?.size ?? 0) }}
                  </p>
                  <p v-else class="text-[10px] text-text-3">上传后优先使用上传素材；删除后回落到外链</p>
                  <div class="mt-1.5 flex flex-wrap gap-1.5">
                    <label
                      class="inline-flex cursor-pointer items-center border border-ink bg-ink px-2 py-1 text-[11px] font-medium text-paper hover:bg-ink/90"
                      :class="uploadingKind === slot.kind ? 'opacity-60' : ''"
                    >
                      {{ uploadingKind === slot.kind ? '上传中…' : (assets[slot.kind] ? '替换' : '上传') }}
                      <input
                        type="file"
                        class="hidden"
                        :accept="slot.accept"
                        :disabled="uploadingKind === slot.kind"
                        @change="event => uploadAsset(slot.kind, event)"
                      >
                    </label>
                    <UiButton
                      v-if="assets[slot.kind]"
                      size="sm"
                      variant="ghost"
                      :disabled="uploadingKind === slot.kind"
                      @click="removeAsset(slot.kind)"
                    >
                      删除
                    </UiButton>
                  </div>
                </div>
              </div>

              <div class="mt-2">
                <div class="flex items-center justify-between gap-2">
                  <label :for="`asset-${slot.kind}-url`" class="text-[11px] text-text-2">外链地址</label>
                  <code class="font-mono text-[10px] text-text-3">{{ slot.extKey }}</code>
                </div>
                <UiInput
                  :id="`asset-${slot.kind}-url`"
                  :model-value="textOf(slot.extKey)"
                  size="sm"
                  placeholder="https://cdn.example.com/logo.png 或 /static/logo.png"
                  class="mt-1"
                  :disabled="!!assets[slot.kind]"
                  @update:model-value="value => setText(slot.extKey, value)"
                />
              </div>
            </div>
          </div>
        </div>
      </UiCard>

      <!-- ---------------- 其余设置 ---------------- -->
      <div class="mt-3 grid gap-3 lg:grid-cols-2">
        <UiCard v-for="group in groups" :key="group.prefix" padding="md">
          <div class="flex items-baseline justify-between gap-2">
            <h2 class="text-sm font-semibold text-text">{{ group.title }}</h2>
            <code class="font-mono text-[11px] text-text-3">{{ group.prefix }}</code>
          </div>
          <p class="mt-0.5 text-[11px] text-text-3">{{ group.desc }}</p>

          <div class="mt-3 space-y-2.5">
            <div v-for="item in group.items" :key="item.key">
              <div class="flex items-center justify-between gap-2">
                <code class="min-w-0 truncate font-mono text-[11px] text-text-2" :title="item.key">{{ item.key }}</code>
                <UiBadge v-if="dirtyKeys.includes(item.key)" tone="amber" dot>待保存</UiBadge>
                <UiBadge v-else-if="isMasked(settings[item.key])" tone="neutral">已脱敏</UiBadge>
              </div>
              <UiInput
                :model-value="draft[item.key]"
                size="sm"
                :placeholder="isMasked(settings[item.key]) ? '当前值为掩码，输入新值才会覆盖' : ''"
                class="mt-1"
                @update:model-value="value => (draft[item.key] = value)"
              />
            </div>
          </div>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">新增设置项</h2>
          <p class="mt-0.5 text-[11px] text-text-3">
            仅后端已识别的键会生效（如 <code class="font-mono">usergroup:enterprise</code> 的 JSON 定义）。
          </p>
          <div class="mt-3 space-y-2">
            <UiInput v-model="newKey" size="sm" label="键" placeholder="usergroup:enterprise" />
            <UiInput v-model="newValue" size="sm" label="值" placeholder='{"ratio":1.5,"rpm_limit":600}' />
            <UiButton size="sm" variant="outline" @click="addKey">加入待保存</UiButton>
          </div>
          <div class="mt-3 border border-border bg-surface-2 p-2.5 text-[11px] leading-relaxed text-text-3">
            <p class="font-medium text-text-2">已知键位约定</p>
            <p class="mt-1">
              品牌：site:name / site:title / site:description / site:logo_url / site:favicon_url /
              site:og_image_url / site:footer_text / site:icp / site:support_email / site:social ·
              站点：site:domain / site:announcement · seo:* ·
              register:enabled / register:need_email_verify · recharge:bonus（JSON：首充与阶梯） ·
              billing:currency / billing:micro_per_yuan · affiliate:* · ratelimit:* · pay:epay_enabled ·
              usage:retention_days · audit:retention_days · usergroup:&lt;name&gt;（JSON）
            </p>
          </div>
        </UiCard>
      </div>
    </template>

    <UiStepUp
      v-model:open="stepUpOpen"
      :loading="stepUpSubmitting"
      :error="stepUpError"
      title="修改系统设置需要二次验证"
      description="设置涉及支付与返佣比例，属高危操作。已绑定 TOTP 的账号请输入验证器 6 位动态码；未绑定的账号留空即可。"
      @confirm="stepUp.confirm"
      @update:open="value => { if (!value) stepUp.cancel() }"
    />
  </div>
</template>