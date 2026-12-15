<script setup lang="ts">
/**
 * 管理后台 · 系统设置
 * 接口：GET /v1/admin/settings、PATCH /v1/admin/settings
 *
 * 角色守卫：改支付密钥、渠道密钥、计费开关需 root 或 step-up 2FA；
 * 保存后会写入审计日志，并广播配置版本号让各实例重载。
 */
definePageMeta({ layout: 'admin' })

const api = useApi()
const toast = useToast()

const loading = ref(true)
const saving = ref(false)
const errorText = ref('')
const tab = ref('billing')
const tabs = [
  { value: 'billing', label: '计费与额度' },
  { value: 'registration', label: '注册与邀请' },
  { value: 'seo', label: '站点与 SEO' },
  { value: 'security', label: '安全' },
]

const settings = reactive({
  charging_on_upstream_error: false,
  default_group: 'default',
  signup_bonus_yuan: '5',
  free_group_rpm: '3',
  registration_open: true,
  invite_required: false,
  pricing_updated_at: '2026-12-15',
  site_url: 'https://www.example.com',
  seo_title_suffix: ' - GateHub',
  model_page_per_group_offer: true,
  enforce_admin_2fa: true,
  admin_ip_allowlist: '',
  retry_max: '2',
})

async function load() {
  loading.value = true
  errorText.value = ''
  try {
    const payload = await api.get<Record<string, unknown>>('/v1/admin/settings')
    Object.assign(settings, payload)
  } catch (error) {
    errorText.value = error instanceof Error ? error.message : '设置加载失败（展示默认值）'
  } finally {
    loading.value = false
  }
}

async function save() {
  saving.value = true
  try {
    await api.patch('/v1/admin/settings', { ...settings })
    toast.success('设置已保存', '配置版本已广播，各实例将重载')
  } catch (error) {
    toast.error('保存失败', error instanceof Error ? error.message : undefined)
  } finally {
    saving.value = false
  }
}

const payMethods = [
  { name: '易支付（彩虹）', status: '未配置', hint: '需配置网关地址、pid 与商户密钥（加密存储）' },
  { name: '兑换码', status: '可用', hint: '支持批量生成与单码禁用' },
  { name: '对公转账', status: '人工', hint: '需上传回单并人工审核入账' },
]

onMounted(load)
</script>

<template>
  <div>
    <header class="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-text">系统设置</h1>
        <p class="mt-1 text-xs text-text-2">这里的改动会影响全站行为，保存前请确认影响面。</p>
      </div>
      <div class="flex gap-2">
        <UiButton size="sm" variant="ghost" :loading="loading" @click="load">重新加载</UiButton>
        <UiButton size="sm" :loading="saving" @click="save">保存</UiButton>
      </div>
    </header>

    <div v-if="errorText" class="mt-3 rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-xs text-tone-amber">
      {{ errorText }}
    </div>

    <div class="mt-4">
      <UiTabs v-model="tab" :items="tabs">
        <template #panel-billing>
          <div class="grid max-w-2xl gap-3 sm:grid-cols-2">
            <UiCard padding="md" class="sm:col-span-2">
              <div class="flex items-start justify-between gap-3">
                <div>
                  <p class="text-sm font-medium text-text">上游失败是否计费</p>
                  <p class="mt-1 text-[11px] leading-relaxed text-text-3">
                    关闭时（推荐）：5xx 不收费，已预扣则释放。开启会与用户产生争议，仅在特殊场景使用。
                  </p>
                </div>
                <input
                  v-model="settings.charging_on_upstream_error"
                  type="checkbox"
                  class="mt-1 size-4 accent-[var(--primary)]"
                >
              </div>
            </UiCard>
            <UiInput v-model="settings.default_group" label="默认分组" hint="新用户注册后所属分组" />
            <UiInput v-model="settings.signup_bonus_yuan" type="number" label="注册赠送额度（元）" />
            <UiInput v-model="settings.free_group_rpm" type="number" label="free 分组 rpm" hint="plan 决策 D-03：3 rpm" />
            <UiInput v-model="settings.retry_max" type="number" label="渠道重试上限" hint="仅在未写出任何字节前重试" />
            <UiInput
              v-model="settings.pricing_updated_at"
              label="价格更新时间"
              hint="展示在价格页与页脚，改价后请同步更新"
            />
          </div>
        </template>

        <template #panel-registration>
          <div class="grid max-w-2xl gap-3 sm:grid-cols-2">
            <UiCard padding="md">
              <label class="flex items-center justify-between gap-3">
                <span>
                  <span class="block text-sm font-medium text-text">开放注册</span>
                  <span class="mt-1 block text-[11px] text-text-3">关闭后仅能通过邀请链接注册</span>
                </span>
                <input v-model="settings.registration_open" type="checkbox" class="size-4 accent-[var(--primary)]">
              </label>
            </UiCard>
            <UiCard padding="md">
              <label class="flex items-center justify-between gap-3">
                <span>
                  <span class="block text-sm font-medium text-text">强制邀请码</span>
                  <span class="mt-1 block text-[11px] text-text-3">开启后裸注册入口关闭</span>
                </span>
                <input v-model="settings.invite_required" type="checkbox" class="size-4 accent-[var(--primary)]">
              </label>
            </UiCard>
            <UiCard padding="md" class="sm:col-span-2">
              <p class="text-sm font-medium text-text">支付渠道</p>
              <ul class="mt-2 space-y-2">
                <li v-for="method in payMethods" :key="method.name" class="flex items-start justify-between gap-3">
                  <div>
                    <p class="text-xs font-medium text-text">{{ method.name }}</p>
                    <p class="mt-0.5 text-[11px] text-text-3">{{ method.hint }}</p>
                  </div>
                  <UiBadge :tone="method.status === '可用' ? 'emerald' : 'amber'">{{ method.status }}</UiBadge>
                </li>
              </ul>
            </UiCard>
          </div>
        </template>

        <template #panel-seo>
          <div class="grid max-w-2xl gap-3 sm:grid-cols-2">
            <UiInput v-model="settings.site_url" label="站点基址" hint="用于 canonical / sitemap / OG 图" />
            <UiInput v-model="settings.seo_title_suffix" label="标题后缀" />
            <UiCard padding="md" class="sm:col-span-2">
              <label class="flex items-center justify-between gap-3">
                <span>
                  <span class="block text-sm font-medium text-text">模型页按分组输出 AggregateOffer</span>
                  <span class="mt-1 block text-[11px] text-text-3">
                    开启后 PriceSpecification 会包含 vip/svip 三档报价，利于比价类查询
                  </span>
                </span>
                <input v-model="settings.model_page_per_group_offer" type="checkbox" class="size-4 accent-[var(--primary)]">
              </label>
            </UiCard>
            <UiCard padding="md" class="sm:col-span-2">
              <p class="text-sm font-medium text-text">sitemap 与 robots</p>
              <ul class="mt-2 space-y-1 text-[11px] text-text-3">
                <li>· /sitemap-pages.xml —— 营销页、文档、法律页（含 lastmod）</li>
                <li>· /sitemap-models.xml —— 模型目录与详情页（含 lastmod）</li>
                <li>· robots.txt 已 Disallow /console /admin /api</li>
              </ul>
            </UiCard>
          </div>
        </template>

        <template #panel-security>
          <div class="grid max-w-2xl gap-3">
            <UiCard padding="md">
              <label class="flex items-center justify-between gap-3">
                <span>
                  <span class="block text-sm font-medium text-text">强制管理员 2FA</span>
                  <span class="mt-1 block text-[11px] text-text-3">admin / root 登录必须二次验证（建议保持开启）</span>
                </span>
                <input v-model="settings.enforce_admin_2fa" type="checkbox" class="size-4 accent-[var(--primary)]">
              </label>
            </UiCard>
            <UiInput
              v-model="settings.admin_ip_allowlist"
              label="后台 IP 白名单"
              placeholder="10.0.0.0/8, 203.0.113.7"
              hint="每行一个 CIDR；留空表示不限制（不推荐）"
            />
            <div class="rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft p-3 text-[11px] leading-relaxed text-tone-amber">
              供应链与运行态安全提醒：管理后台应单独域名、单独证书，并对 /admin/* 加 noindex 与不缓存响应头；
              支付与渠道密钥统一加密存储，前端只展示末 4 位。
            </div>
          </div>
        </template>
      </UiTabs>
    </div>
  </div>
</template>