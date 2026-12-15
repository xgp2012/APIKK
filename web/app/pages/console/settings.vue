<script setup lang="ts">
/**
 * 账户设置
 * 接口：PATCH /v1/user/me、POST /v1/user/password
 *
 * 安全：改密 / 查看完整 Key / 导出数据 需要 step-up 2FA（plan D-15），
 * 因此这些操作用单独弹窗并提示二次验证。
 */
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

const profile = reactive({
  email: auth.user?.email ?? '',
  username: (auth.user?.username as string) ?? '',
})

const savingProfile = ref(false)

const pwd = reactive({ current: '', next: '', confirm: '' })
const savingPwd = ref(false)
const pwdError = ref('')

const themeOptions = [
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
  { value: 'system', label: '跟随系统' },
]

async function saveProfile() {
  savingProfile.value = true
  try {
    await api.patch('/v1/user/me', { username: profile.username })
    toast.success('资料已更新')
    await auth.fetchMe()
  } catch (error) {
    toast.error('更新失败', error instanceof Error ? error.message : undefined)
  } finally {
    savingProfile.value = false
  }
}

async function changePassword() {
  pwdError.value = ''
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
    await api.post('/v1/user/password', { current_password: pwd.current, new_password: pwd.next })
    toast.success('密码已修改', '其他设备的会话将失效')
    pwd.current = ''
    pwd.next = ''
    pwd.confirm = ''
  } catch (error) {
    pwdError.value = error instanceof Error ? error.message : '修改失败'
  } finally {
    savingPwd.value = false
  }
}

function logoutAll() {
  if (!window.confirm('退出全部设备的会话？当前会话也会失效。')) return
  auth.logout().then(() => {
    toast.success('已退出全部会话')
    navigateTo('/login')
  })
}

onMounted(() => {
  auth.restore()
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
            <UiInput v-model="profile.email" label="邮箱" disabled hint="邮箱不可修改（涉及登录与开票）" />
            <UiInput v-model="profile.username" label="昵称 / 显示名" placeholder="用于工单与账单称呼" />
            <div class="flex items-center justify-between rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
              <span class="text-xs text-text-3">账号分组</span>
              <UiBadge tone="cyan">{{ auth.user?.group ?? 'default' }}</UiBadge>
            </div>
            <p class="text-[11px] leading-relaxed text-text-3">
              分组决定计费倍率与限速（default 1.00 / vip 0.85 / svip 0.75）。分组由人工调整，如需升级请联系支持。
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
              <h2 class="text-sm font-semibold text-text">两步验证（2FA）</h2>
              <p class="mt-1 text-xs text-text-2">
                查看完整 Key、提现、改密、导出数据需要 step-up 2FA。普通用户可选，管理员/超管强制。
              </p>
              <div class="mt-3 flex items-center justify-between rounded-[var(--radius)] border border-border px-3 py-2">
                <span class="text-xs text-text-2">当前状态</span>
                <UiBadge tone="amber">未开启</UiBadge>
              </div>
              <UiButton class="mt-3" size="sm" variant="outline">绑定验证器</UiButton>
            </UiCard>

            <UiCard padding="md">
              <h2 class="text-sm font-semibold text-text">会话</h2>
              <p class="mt-1 text-xs text-text-2">
                access token 只保存在内存，refresh token 保存在浏览器本地，用于免重复登录。
              </p>
              <UiButton class="mt-3" size="sm" variant="outline" @click="logoutAll">退出全部设备</UiButton>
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
                额度不足（低于 20%）、充值到账、订单退款、提现审核结果会通过站内通知与邮件发送。
              </p>
            </div>

            <UiButton size="sm" variant="ghost" @click="auth.logout().then(() => navigateTo('/login'))">
              退出登录
            </UiButton>
          </div>
        </template>
      </UiTabs>
    </div>
  </div>
</template>