<script setup lang="ts">
/**
 * 控制台 · 账户设置
 * 接口（internal/httpapi/user_handlers.go + auth_handlers.go）：
 *   PATCH /user/me            { username, email }        → 裸 user
 *   POST  /user/password      { old_password, new_password } → 204
 *   GET   /user/totp                                     → { enabled }
 *   POST  /user/totp/setup                               → { secret, provisioning_url, qr_text, issuer, account }
 *   POST  /user/totp/enable   { secret, code }           → { enabled: true }
 *   POST  /user/totp/disable  { code }                   → { enabled: false }
 *
 * 说明：
 * - 后端 PATCH /user/me 严格只接受 username / email 两个字段（其余 400），
 *   邮箱变更会写审计；
 * - 改密需要「当前密码」字段名 old_password（不是 current_password）；
 * - TOTP 密钥只在 setup 响应里出现一次，不落库不回显（enable 时才持久化）。
 */
import type { ApiUser, MeResponse, TotpSetupResponse, TotpStatusResponse } from '~/utils/api-types'
import { roleLabel } from '~/composables/useAuth'

definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()
const { mode, setMode } = useTheme()

const tab = ref('profile')
const tabs = [
  { value: 'profile', label: '基本资料' },
  { value: 'security', label: '安全' },
  { value: 'preferences', label: '偏好' },
]

const profile = reactive({ username: '', email: '' })
const profileLoading = ref(true)
const savingProfile = ref(false)
const profileError = ref('')

const pwd = reactive({ current: '', next: '', confirm: '' })
const savingPwd = ref(false)
const pwdError = ref('')

const themeOptions = [
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
  { value: 'system', label: '跟随系统' },
]

/** TOTP 状态 */
const totpEnabled = ref(false)
const totpLoading = ref(true)
const totpError = ref('')
const totpSetupData = ref<TotpSetupResponse | null>(null)
const totpCode = ref('')
const totpBusy = ref(false)
const totpDialogOpen = ref(false)
const totpDisableCode = ref('')
const showDisable = ref(false)

function fillProfile(user: ApiUser | null | undefined) {
  profile.username = user?.username ?? ''
  profile.email = user?.email ?? ''
}

async function loadProfile() {
  profileLoading.value = true
  profileError.value = ''
  try {
    const payload = await api.get<MeResponse>('/user/me')
    auth.applyUser(payload?.user)
    fillProfile(payload?.user)
  } catch (error) {
    profileError.value = error instanceof Error ? error.message : '资料加载失败'
    fillProfile(auth.user)
  } finally {
    profileLoading.value = false
  }
}

async function saveProfile() {
  profileError.value = ''
  if (!profile.username.trim()) {
    profileError.value = '用户名不能为空（后端要求 3–64 位，字母数字开头）'
    return
  }
  savingProfile.value = true
  try {
    const updated = await api.patch<ApiUser>('/user/me', {
      username: profile.username.trim(),
      email: profile.email.trim(),
    })
    if (updated?.id) {
      auth.applyUser(updated)
      fillProfile(updated)
    }
    toast.success('资料已更新', '邮箱变更会写入审计日志')
    await auth.fetchMe()
  } catch (error) {
    const message = error instanceof Error ? error.message : '更新失败'
    profileError.value = message
    toast.error('更新失败', message)
  } finally {
    savingProfile.value = false
  }
}

async function changePassword() {
  pwdError.value = ''
  if (!pwd.current) {
    pwdError.value = '请输入当前密码'
    return
  }
  if (pwd.next.length < 8) {
    pwdError.value = '新密码至少 8 位'
    return
  }
  if (pwd.next !== pwd.confirm) {
    pwdError.value = '两次输入的新密码不一致'
    return
  }
  savingPwd.value = true
  try {
    await api.post('/user/password', { old_password: pwd.current, new_password: pwd.next })
    toast.success('密码已修改', '其他设备上的 refresh token 会被撤销')
    pwd.current = ''
    pwd.next = ''
    pwd.confirm = ''
  } catch (error) {
    pwdError.value = error instanceof Error ? error.message : '修改失败'
  } finally {
    savingPwd.value = false
  }
}

async function loadTotp() {
  totpLoading.value = true
  totpError.value = ''
  try {
    const payload = await api.get<TotpStatusResponse>('/user/totp')
    totpEnabled.value = Boolean(payload?.enabled)
  } catch (error) {
    totpEnabled.value = false
    totpError.value =
      error instanceof Error
        ? `${error.message}（TOTP 接口未就绪时保持占位状态）`
        : 'TOTP 状态加载失败'
  } finally {
    totpLoading.value = false
  }
}

async function startTotpSetup() {
  totpBusy.value = true
  totpError.value = ''
  try {
    totpSetupData.value = await api.post<TotpSetupResponse>('/user/totp/setup')
    totpCode.value = ''
    totpDialogOpen.value = true
  } catch (error) {
    totpError.value = error instanceof Error ? error.message : '无法生成 TOTP 密钥'
  } finally {
    totpBusy.value = false
  }
}

async function confirmTotpEnable() {
  if (!totpSetupData.value) return
  if (!/^\d{6}$/.test(totpCode.value.trim())) {
    totpError.value = '请输入验证器上显示的 6 位数字'
    return
  }
  totpBusy.value = true
  totpError.value = ''
  try {
    await api.post('/user/totp/enable', {
      secret: totpSetupData.value.secret,
      code: totpCode.value.trim(),
    })
    totpEnabled.value = true
    totpDialogOpen.value = false
    totpSetupData.value = null
    totpCode.value = ''
    toast.success('两步验证已开启', '提现、改密等敏感操作将要求动态码')
  } catch (error) {
    totpError.value = error instanceof Error ? error.message : '启用失败'
  } finally {
    totpBusy.value = false
  }
}

async function disableTotp() {
  if (!/^\d{6}$/.test(totpDisableCode.value.trim())) {
    totpError.value = '请输入当前的 6 位动态码'
    return
  }
  totpBusy.value = true
  totpError.value = ''
  try {
    await api.post('/user/totp/disable', { code: totpDisableCode.value.trim() })
    totpEnabled.value = false
    showDisable.value = false
    totpDisableCode.value = ''
    toast.success('两步验证已关闭')
  } catch (error) {
    totpError.value = error instanceof Error ? error.message : '关闭失败'
  } finally {
    totpBusy.value = false
  }
}

function logoutAll() {
  if (!window.confirm('退出当前设备的登录？')) return
  auth.logout().then(() => {
    toast.success('已退出登录')
    navigateTo('/login')
  })
}

onMounted(async () => {
  await auth.restore()
  await Promise.all([loadProfile(), loadTotp()])
})
</script>

<template>
  <div>
    <header>
      <h1 class="text-lg font-semibold tracking-tight text-text">账户设置</h1>
      <p class="mt-1 text-xs text-text-2">管理资料、安全策略与界面偏好。</p>
    </header>

    <div class="mt-4">
      <UiTabs v-model="tab" :items="tabs">
        <!-- 基本资料 -->
        <template #panel-profile>
          <div class="max-w-md space-y-3">
            <div
              v-if="profileError"
              class="rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
            >
              {{ profileError }}
            </div>
            <UiSkeleton v-if="profileLoading" :count="3" height="34px" rounded="base" />
            <template v-else>
              <UiInput
                v-model="profile.email"
                type="email"
                label="邮箱"
                hint="可用于登录与找回；变更会写入审计日志，留空表示解绑"
              />
              <UiInput
                v-model="profile.username"
                label="用户名 / 显示名"
                hint="3–64 位，字母或数字开头，仅允许字母、数字、下划线、连字符"
              />
            </template>
            <div class="flex items-center justify-between rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
              <span class="text-xs text-text-3">账号分组</span>
              <UiBadge tone="cyan">{{ auth.group || auth.user?.group || '—' }}</UiBadge>
            </div>
            <div class="flex items-center justify-between rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
              <span class="text-xs text-text-3">角色</span>
              <UiBadge tone="violet">{{ roleLabel(auth.user?.role) }}</UiBadge>
            </div>
            <p class="text-[11px] leading-relaxed text-text-3">
              分组决定计费倍率与限速；分组与角色只能由管理员在后台调整。
            </p>
            <UiButton size="sm" :loading="savingProfile" @click="saveProfile">保存资料</UiButton>
          </div>
        </template>

        <!-- 安全 -->
        <template #panel-security>
          <div class="max-w-md space-y-4">
            <UiCard padding="md">
              <h2 class="text-sm font-semibold text-text">修改密码</h2>
              <div class="mt-3 space-y-2.5">
                <UiInput v-model="pwd.current" type="password" label="当前密码" autocomplete="current-password" />
                <UiInput v-model="pwd.next" type="password" label="新密码" autocomplete="new-password" hint="至少 8 位" />
                <UiInput
                  v-model="pwd.confirm"
                  type="password"
                  label="确认新密码"
                  autocomplete="new-password"
                  :error="pwdError"
                />
              </div>
              <UiButton class="mt-3" size="sm" :loading="savingPwd" @click="changePassword">修改密码</UiButton>
            </UiCard>

            <UiCard padding="md">
              <div class="flex items-center justify-between gap-2">
                <h2 class="text-sm font-semibold text-text">两步验证（TOTP）</h2>
                <UiBadge :tone="totpEnabled ? 'emerald' : 'amber'" dot>{{ totpEnabled ? '已开启' : '未开启' }}</UiBadge>
              </div>
              <p class="mt-1 text-xs leading-relaxed text-text-2">
                查看完整 Key、提现、退款、改设置等敏感操作需要 step-up 票据；已绑定 TOTP 的账号签发票据时必须输入动态码。
              </p>

              <p v-if="totpError" class="mt-2 rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-[11px] text-tone-amber">
                {{ totpError }}
              </p>

              <div class="mt-3 flex flex-wrap gap-2">
                <UiButton v-if="!totpEnabled" size="sm" variant="outline" :loading="totpBusy || totpLoading" @click="startTotpSetup">
                  绑定验证器
                </UiButton>
                <UiButton v-else size="sm" variant="outline" @click="showDisable = !showDisable">
                  {{ showDisable ? '收起' : '关闭两步验证' }}
                </UiButton>
              </div>

              <div v-if="showDisable && totpEnabled" class="mt-3 space-y-2">
                <UiInput v-model="totpDisableCode" label="当前动态码" placeholder="6 位数字" :maxlength="6" />
                <UiButton size="sm" :loading="totpBusy" @click="disableTotp">确认关闭</UiButton>
              </div>
            </UiCard>

            <UiCard padding="md">
              <h2 class="text-sm font-semibold text-text">会话</h2>
              <p class="mt-1 text-xs leading-relaxed text-text-2">
                access token 仅保存在内存（刷新页面即失效），refresh token 保存在浏览器本地用于免重复登录。
              </p>
              <div class="mt-2 rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2 text-[11px] text-text-3">
                多设备会话管理（列表 / 逐个撤销）后端暂未提供接口，当前仅在登出时撤销本机 refresh token。
              </div>
              <UiButton class="mt-3" size="sm" variant="outline" @click="logoutAll">退出登录</UiButton>
            </UiCard>
          </div>
        </template>

        <!-- 偏好 -->
        <template #panel-preferences>
          <div class="max-w-md space-y-3">
            <div>
              <p class="text-xs font-medium text-text-2">界面主题</p>
              <div class="mt-2 flex gap-2">
                <button
                  v-for="option in themeOptions"
                  :key="option.value"
                  type="button"
                  class="h-9 rounded-[var(--radius)] border px-3 text-sm transition-colors duration-150"
                  :class="
                    mode === option.value
                      ? 'border-primary bg-primary-soft font-medium text-primary'
                      : 'border-border text-text-2 hover:bg-surface-2'
                  "
                  @click="setMode(option.value as 'light' | 'dark' | 'system')"
                >
                  {{ option.label }}
                </button>
              </div>
              <p class="mt-1.5 text-[11px] text-text-3">偏好写入 cookie，SSR 首屏即生效，不会闪烁。</p>
            </div>

            <div class="rounded-[var(--radius)] border border-border bg-surface-2 p-3">
              <p class="text-xs font-medium text-text">通知</p>
              <p class="mt-1 text-[11px] leading-relaxed text-text-3">
                额度不足（低于 20%）、充值到账、订单退款、提现审核结果会通过站内通知与邮件发送；
                通知中心页面尚未接入（<code class="font-mono">/notifications</code> 接口已就绪）。
              </p>
            </div>

            <UiButton size="sm" variant="ghost" @click="auth.logout().then(() => navigateTo('/login'))">
              退出登录
            </UiButton>
          </div>
        </template>
      </UiTabs>
    </div>

    <!-- TOTP 绑定弹窗 -->
    <UiDialog
      v-model:open="totpDialogOpen"
      title="绑定验证器（TOTP）"
      description="用 Google Authenticator / 1Password / Microsoft Authenticator 扫描或手动输入下方密钥，再填入生成的 6 位动态码完成绑定。"
      size="lg"
      :dismissible="false"
    >
      <div v-if="totpSetupData" class="space-y-3">
        <div class="rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft p-3">
          <p class="text-[11px] font-medium text-tone-amber">密钥仅在本次显示，关闭后需重新生成</p>
          <div class="mt-2 flex items-center gap-2 rounded-[var(--radius-sm)] border border-border bg-surface px-2 py-1.5">
            <code class="min-w-0 flex-1 break-all font-mono text-xs text-text">{{ totpSetupData.secret }}</code>
            <UiCopyButton :text="totpSetupData.secret" />
          </div>
        </div>

        <div>
          <p class="text-xs font-medium text-text-2">otpauth 链接（可生成二维码）</p>
          <code class="mt-1 block break-all rounded-[var(--radius-sm)] border border-border bg-surface-2 px-2 py-1.5 font-mono text-[11px] text-text-3">
            {{ totpSetupData.provisioning_url }}
          </code>
          <p class="mt-1 text-[11px] text-text-3">
            账号 {{ totpSetupData.account }} · 发行方 {{ totpSetupData.issuer }} · {{ totpSetupData.algorithm }} /
            {{ totpSetupData.digits }} 位 / {{ totpSetupData.period }} 秒
          </p>
        </div>

        <UiInput v-model="totpCode" label="验证器当前动态码" placeholder="6 位数字" :maxlength="6" :error="totpError" />
      </div>
      <template #footer="{ close }">
        <UiButton size="sm" variant="ghost" @click="totpSetupData = null; close()">取消</UiButton>
        <UiButton size="sm" :loading="totpBusy" @click="confirmTotpEnable">完成绑定</UiButton>
      </template>
    </UiDialog>
  </div>
</template>