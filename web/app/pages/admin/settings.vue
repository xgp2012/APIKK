<script setup lang="ts">
/**
 * 管理后台 · 系统设置
 * 接口（internal/httpapi/admin_handlers.go）：
 *   GET   /admin/settings   → { settings: Record<string,string>, note }
 *   PATCH /admin/settings   { settings: { "site:name": "GateHub" } } → { updated, keys }
 *
 * 关键：
 * - settings.v 是 JSON 列：后端会把「非 JSON 的纯文本」自动包成 JSON 字符串，
 *   因此公告之类的值可直接填中文，不需要手动加引号；
 * - 含 key/secret/password/token/dsn/private 字样的键读取时统一返回 "******"，
 *   保存时必须填新值（否则会把掩码写回去）；未改动的脱敏项不会提交；
 * - PATCH 需要 root 或 step-up 票据（改支付/返佣比例属高危），失败会自动弹验证码框。
 */
import type { AdminSettingsResponse, SettingsPatchResponse } from '~/utils/api-types'

definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()
const stepUp = useStepUp()
const { open: stepUpOpen, submitting: stepUpSubmitting, errorText: stepUpError } = stepUp

/** 分组标题（按前缀归类，未知前缀落到「其它」） */
const GROUP_TITLES: Record<string, { title: string; desc: string }> = {
  'site:': { title: '站点', desc: '站名、域名、公告等展示信息' },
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

const settings = ref<Record<string, string>>({})
const draft = ref<Record<string, string>>({})
const note = ref('')
const loading = ref(true)
const saving = ref(false)
const errorText = ref('')
const formError = ref('')

const newKey = ref('')
const newValue = ref('')

const isMasked = (value: string | undefined) => value === '******'

/** 已修改且非空掩码的键 */
const dirtyKeys = computed(() =>
  Object.keys(draft.value).filter(key => {
    const next = draft.value[key] ?? ''
    if (next === (settings.value[key] ?? '')) return false
    // 原本是掩码且用户没填新值 → 不提交，避免把 ****** 写进库里
    return !(isMasked(settings.value[key]) && isMasked(next))
  }),
)

const groups = computed(() => {
  const buckets = new Map<string, { key: string; value: string }[]>()
  for (const key of Object.keys(draft.value).sort()) {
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
      },
    )
  } catch (error) {
    formError.value = error instanceof Error ? error.message : '保存失败'
  } finally {
    saving.value = false
  }
}

function reset() {
  draft.value = { ...settings.value }
  formError.value = ''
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
      class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
    >
      {{ errorText }}（骨架占位：配置项为空，未展示伪造数据，需要 admin 角色与有效会话）
    </div>

    <div v-if="formError" class="mt-3 rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-xs text-tone-amber">
      {{ formError }}
    </div>

    <div v-if="dirtyKeys.length" class="mt-3 rounded-[var(--radius)] border border-tone-cyan-soft bg-tone-cyan-soft px-3 py-2 text-xs text-tone-cyan">
      待保存 {{ dirtyKeys.length }} 项：<code class="font-mono">{{ dirtyKeys.join(' · ') }}</code>
    </div>

    <div v-if="loading" class="mt-4 space-y-3">
      <UiSkeleton v-for="index in 3" :key="index" height="120px" rounded="base" />
    </div>

    <div v-else class="mt-4 grid gap-3 lg:grid-cols-2">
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
        <div class="mt-3 rounded-[var(--radius)] border border-border bg-surface-2 p-2.5 text-[11px] leading-relaxed text-text-3">
          <p class="font-medium text-text-2">已知键位约定</p>
          <p class="mt-1">
            site:name / site:domain / site:announcement · register:enabled / register:need_email_verify ·
            recharge:bonus（JSON：首充与阶梯） · billing:currency / billing:micro_per_yuan ·
            affiliate:* · ratelimit:* · pay:epay_enabled · usage:retention_days · audit:retention_days ·
            usergroup:&lt;name&gt;（JSON）
          </p>
        </div>
      </UiCard>
    </div>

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