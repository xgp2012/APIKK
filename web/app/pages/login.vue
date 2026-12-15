<script setup lang="ts">
/**
 * 登录（CSR 逻辑，壳层可预渲染）
 *
 * CSRF 说明（plan 14.4）：
 *  - 控制面同域反代到网关，使用 Bearer 令牌鉴权，不使用 Cookie 会话，
 *    因此「跨站请求伪造」不适用于 API 调用本身；
 *  - 但登录表单仍会带一次性 nonce（由后端在页面下发 / POST /v1/auth/login 时校验），
 *    防止被第三方站点构造自动登录请求；
 *  - 本页只做前端占位：nonce 字段从响应头或 /v1/csrf 下发，实现时按后端约定取值。
 */
const auth = useAuth()
const route = useRoute()
const toast = useToast()

const email = ref('')
const password = ref('')
const errorText = ref('')
const submitting = ref(false)

const redirect = computed(() => {
  const value = route.query.redirect
  return typeof value === 'string' && value.startsWith('/') ? value : '/console'
})

/** 邮箱格式与密码长度前置校验，减少无效请求 */
const canSubmit = computed(
  () => /.+@.+\..+/.test(email.value) && password.value.length >= 8 && !submitting.value,
)

async function onSubmit() {
  if (!canSubmit.value) return
  errorText.value = ''
  submitting.value = true
  try {
    await auth.login({ email: email.value, password: password.value })
    toast.success('登录成功')
    await navigateTo(redirect.value)
  } catch (error) {
    const message = error instanceof Error ? error.message : '登录失败，请稍后重试'
    errorText.value = message
    toast.error('登录失败', message)
  } finally {
    submitting.value = false
  }
}

useSeoMeta({
  title: '登录 · GateHub',
  description: '登录 GateHub 控制台，管理 API 令牌、额度与用量。',
  robots: 'noindex, nofollow',
})
</script>

<template>
  <div class="mx-auto flex w-full max-w-md flex-col px-4 py-16">
    <div class="text-center">
      <span class="mx-auto flex size-9 items-center justify-center rounded-[var(--radius)] bg-primary text-md font-bold text-white">G</span>
      <h1 class="mt-4 text-xl font-semibold tracking-tight text-text">登录 GateHub</h1>
      <p class="mt-1.5 text-sm text-text-2">管理令牌、额度与用量明细。</p>
    </div>

    <form class="mt-8 space-y-4" novalidate @submit.prevent="onSubmit">
      <UiInput
        v-model="email"
        type="email"
        label="邮箱"
        placeholder="you@example.com"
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

      <div class="flex items-center justify-between text-xs">
        <NuxtLink to="/register" class="text-text-2 hover:text-text">还没有账号？注册</NuxtLink>
        <span class="text-text-3">忘记密码请联系支持并附注册邮箱</span>
      </div>

      <UiButton type="submit" size="lg" block :loading="submitting" :disabled="!canSubmit">
        登录
      </UiButton>
    </form>

    <p class="mt-6 text-center text-[11px] leading-relaxed text-text-3">
      登录即表示同意
      <NuxtLink to="/legal/terms" class="underline underline-offset-2 hover:text-text-2">服务条款</NuxtLink>
      与
      <NuxtLink to="/legal/privacy" class="underline underline-offset-2 hover:text-text-2">隐私政策</NuxtLink>。
    </p>
  </div>
</template>