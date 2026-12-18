<script setup lang="ts">
/**
 * 登录（CSR 逻辑，壳层可预渲染）
 *
 * 接口：POST /auth/login  { account, password } → { access_token, refresh_token, token_type, expires_at, user }
 * - account 同时接受「邮箱」与「用户名」，后端按是否含 @ 分派；
 * - 成功后 token 写入 Pinia + localStorage（useAuth），并由 useApi 自动附加 Bearer；
 * - 401 由 useApi 统一处理：先尝试 /auth/refresh，失败则清会话并跳回本页。
 *
 * 不使用 Cookie 会话，因此无需 CSRF nonce；refresh token 另由后端下发 HttpOnly Cookie 兜底。
 */
const auth = useAuth()
const route = useRoute()
const toast = useToast()
// 站点名来自后台可配置的品牌信息（不写死在页面里）
const { name: brandName } = useSiteBranding()

const account = ref('')
const password = ref('')
const errorText = ref('')
const submitting = ref(false)

/** 只允许站内相对路径，避免开放重定向 */
const redirect = computed(() => {
  const value = route.query.redirect
  if (typeof value !== 'string') return '/console'
  if (!value.startsWith('/') || value.startsWith('//')) return '/console'
  return value
})

/** 账号可为邮箱或用户名；填邮箱时做格式校验，用户名只校验长度 */
const accountValid = computed(() => {
  const value = account.value.trim()
  if (!value) return false
  if (value.includes('@')) return /^[^\s@]+@[^\s@.]+(?:\.[^\s@.]+)+$/.test(value)
  return value.length >= 2 && value.length <= 64
})

const canSubmit = computed(() => accountValid.value && password.value.length >= 8 && !submitting.value)

async function onSubmit() {
  if (!canSubmit.value) return
  errorText.value = ''
  submitting.value = true
  try {
    await auth.login({ account: account.value.trim(), password: password.value })
    toast.success('登录成功', auth.user?.email ?? auth.user?.username ?? undefined)
    await navigateTo(redirect.value)
  } catch (error) {
    const message = error instanceof Error ? error.message : '登录失败，请稍后重试'
    errorText.value = message
    toast.error('登录失败', message)
  } finally {
    submitting.value = false
  }
}

onMounted(async () => {
  // 已有会话直接进入控制台，避免重复登录
  await auth.restore()
  if (auth.isAuthenticated) await navigateTo(redirect.value)
})

useSeoMeta({
  title: '登录',
  description: '登录控制台，管理 API 令牌、额度与用量。',
  robots: 'noindex, nofollow',
})
</script>

<template>
  <div class="mx-auto w-full max-w-md px-4 py-16">
    <div class="border border-ink">
      <div class="flex items-center justify-between border-b border-ink bg-ink px-4 py-2">
        <span class="stencil text-paper">{{ brandName }} / 登录</span>
        <span class="stencil text-paper/60">Auth</span>
      </div>

      <div class="p-6">
        <h1 class="text-xl font-semibold tracking-tight text-text">登录</h1>
        <p class="mt-1 text-sm text-text-2">管理令牌、额度与用量明细。</p>

        <form class="mt-6 space-y-4" novalidate @submit.prevent="onSubmit">
          <UiInput
            v-model="account"
            type="text"
            label="邮箱或用户名"
            placeholder="you@example.com / 你的用户名"
            autocomplete="username"
            size="md"
            required
          />
          <UiInput
            v-model="password"
            type="password"
            label="密码"
            placeholder="至少 8 位"
            autocomplete="current-password"
            size="md"
            :error="errorText"
            required
          />

          <UiButton type="submit" size="lg" block :loading="submitting" :disabled="!canSubmit">
            登录
          </UiButton>
        </form>

        <div class="mt-6 flex flex-wrap items-center justify-between gap-2 border-t border-border-soft pt-3 text-xs">
          <NuxtLink to="/register" class="text-text-2 hover:text-text">还没有账号？注册</NuxtLink>
          <span class="text-text-3">忘记密码请联系支持</span>
        </div>
      </div>
    </div>

    <p class="mt-4 text-[11px] leading-relaxed text-text-3">
      登录即表示同意
      <NuxtLink to="/legal/terms" class="underline underline-offset-2 hover:text-text-2">服务条款</NuxtLink>
      与
      <NuxtLink to="/legal/privacy" class="underline underline-offset-2 hover:text-text-2">隐私政策</NuxtLink>。
    </p>
  </div>
</template>