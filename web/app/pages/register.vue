<script setup lang="ts">
/**
 * 注册（含邀请码）
 *
 * CSRF 说明（plan 14.4）：
 *  - 注册表单提交到同域 /api/v1/auth/register，请求头带 X-Request-Id；
 *    若后端启用 CSRF 防护，会在 POST 前下发一次性 token（表单隐藏字段 `_csrf`），
 *    前端只负责原样回传，不做本地校验；
 *  - 邀请码只影响分销返佣比例，不影响注册成功与否：无效邀请码会被后端忽略并记录。
 */
const auth = useAuth()
const route = useRoute()
const toast = useToast()

const email = ref('')
const password = ref('')
const confirm = ref('')
const inviteCode = ref(typeof route.query.invite === 'string' ? route.query.invite : '')
const agreed = ref(false)
const errorText = ref('')
const submitting = ref(false)

const passwordHint = computed(() => {
  if (!password.value) return '至少 8 位，建议混合大小写与数字'
  if (password.value.length < 8) return '密码长度不足 8 位'
  return ''
})

const mismatch = computed(() => Boolean(confirm.value) && confirm.value !== password.value)

const canSubmit = computed(
  () =>
    /.+@.+\..+/.test(email.value) &&
    password.value.length >= 8 &&
    confirm.value === password.value &&
    agreed.value &&
    !submitting.value,
)

async function onSubmit() {
  if (!canSubmit.value) return
  errorText.value = ''
  submitting.value = true
  try {
    await auth.register({
      email: email.value,
      password: password.value,
      invite_code: inviteCode.value.trim() || undefined,
    })
    toast.success('注册成功', '首日赠送 5 元体验额度已到账')
    await navigateTo('/console')
  } catch (error) {
    const message = error instanceof Error ? error.message : '注册失败，请稍后重试'
    errorText.value = message
    toast.error('注册失败', message)
  } finally {
    submitting.value = false
  }
}

useSeoMeta({
  title: '注册 · GateHub',
  description: '注册 GateHub，首日赠送 5 元体验额度，无需绑定支付方式。',
  robots: 'noindex, nofollow',
})
</script>

<template>
  <div class="mx-auto flex w-full max-w-md flex-col px-4 py-16">
    <div class="text-center">
      <span class="mx-auto flex size-9 items-center justify-center rounded-[var(--radius)] bg-primary text-md font-bold text-white">G</span>
      <h1 class="mt-4 text-xl font-semibold tracking-tight text-text">创建账号</h1>
      <p class="mt-1.5 text-sm text-text-2">首日赠送 5 元体验额度，无需绑定支付方式。</p>
    </div>

    <form class="mt-8 space-y-4" novalidate @submit.prevent="onSubmit">
      <UiInput
        v-model="email"
        type="email"
        label="邮箱"
        placeholder="you@example.com"
        autocomplete="email"
        required
      />
      <UiInput
        v-model="password"
        type="password"
        label="密码"
        placeholder="至少 8 位"
        autocomplete="new-password"
        :hint="passwordHint"
        :error="errorText"
        required
      />
      <UiInput
        v-model="confirm"
        type="password"
        label="确认密码"
        placeholder="再输入一次"
        autocomplete="new-password"
        :error="mismatch ? '两次输入的密码不一致' : ''"
        required
      />
      <UiInput
        v-model="inviteCode"
        label="邀请码（可选）"
        placeholder="如 GH-XXXXXX"
        hint="填写邀请码后，你将获得返佣比例，邀请人获得佣金"
        maxlength="32"
      />

      <label class="flex cursor-pointer items-start gap-2 text-xs leading-relaxed text-text-2">
        <input
          v-model="agreed"
          type="checkbox"
          class="mt-0.5 size-3.5 shrink-0 rounded-[3px] border-border-strong accent-[var(--primary)]"
        >
        <span>
          我已阅读并同意
          <NuxtLink to="/legal/terms" class="text-primary underline underline-offset-2">服务条款</NuxtLink>、
          <NuxtLink to="/legal/aup" class="text-primary underline underline-offset-2">可接受使用政策</NuxtLink>
          与
          <NuxtLink to="/legal/privacy" class="text-primary underline underline-offset-2">隐私政策</NuxtLink>。
        </span>
      </label>

      <UiButton type="submit" size="lg" block :loading="submitting" :disabled="!canSubmit">
        注册并登录
      </UiButton>
    </form>

    <p class="mt-6 text-center text-xs text-text-3">
      已有账号？<NuxtLink to="/login" class="text-text-2 underline underline-offset-2 hover:text-text">直接登录</NuxtLink>
    </p>
  </div>
</template>