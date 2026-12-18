<script setup lang="ts">
/**
 * 注册（含邀请码）
 *
 * 接口：POST /auth/register { email, password, username?, invite_code? }
 * - username 可省略：省略时后端按邮箱前缀生成，前端用 deriveUsername 预览；
 * - 邀请码只影响返佣关系，无效邀请码不会导致注册失败；
 * - 注册成功即返回 tokens，useAuth 直接落库并自动登录，随后进入控制台。
 */
import { deriveUsername } from '~/composables/useAuth'

const auth = useAuth()
const route = useRoute()
const toast = useToast()
// 站点名来自后台可配置的品牌信息（不写死在页面里）
const { name: brandName } = useSiteBranding()

const email = ref('')
const username = ref('')
const password = ref('')
const confirm = ref('')
const inviteCode = ref(typeof route.query.invite === 'string' ? route.query.invite : '')
const agreed = ref(false)
const errorText = ref('')
const submitting = ref(false)

/** 留空时的用户名预览（后端同一规则：邮箱前缀 + 可选后缀去重） */
const suggestedUsername = computed(() => (/^[^\s@]+@[^\s@.]+(?:\.[^\s@.]+)+$/.test(email.value) ? deriveUsername(email.value) : ''))

const usernameValid = computed(() => {
  const value = username.value.trim()
  if (!value) return true
  return /^[0-9a-z][\w-]{1,63}$/i.test(value)
})

const passwordHint = computed(() => {
  if (!password.value) return '至少 8 位，建议混合大小写与数字'
  if (password.value.length < 8) return '密码长度不足 8 位'
  return ''
})

const mismatch = computed(() => Boolean(confirm.value) && confirm.value !== password.value)

const canSubmit = computed(
  () =>
    /^[^\s@]+@[^\s@.]+(?:\.[^\s@.]+)+$/.test(email.value) &&
    usernameValid.value &&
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
      email: email.value.trim(),
      password: password.value,
      username: username.value.trim() || undefined,
      invite_code: inviteCode.value.trim() || undefined,
    })
    toast.success('注册成功', '已自动登录，登录凭证已写入浏览器')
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
  title: '注册',
  description: '注册账号，创建 API 令牌并按量计费；支持邮箱注册与邀请码。',
  robots: 'noindex, nofollow',
})
</script>

<template>
  <div class="mx-auto w-full max-w-md px-4 py-16">
    <div class="border border-ink">
      <div class="flex items-center justify-between border-b border-ink bg-ink px-4 py-2">
        <span class="stencil text-paper">{{ brandName }} / 创建账号</span>
        <span class="stencil text-paper/60">Register</span>
      </div>

      <div class="p-6">
        <h1 class="text-xl font-semibold tracking-tight text-text">创建账号</h1>
        <p class="mt-1 text-sm text-text-2">注册后即可创建 API 令牌，按实际用量结算。</p>

        <form class="mt-6 space-y-4" novalidate @submit.prevent="onSubmit">
          <UiInput
            v-model="email"
            type="email"
            label="邮箱"
            placeholder="you@example.com"
            autocomplete="email"
            required
          />
          <UiInput
            v-model="username"
            label="用户名（可选）"
            :placeholder="suggestedUsername || '留空自动生成'"
            autocomplete="username"
            :error="usernameValid ? '' : '2–64 位，字母或数字开头，仅允许字母、数字、下划线、连字符'"
            :hint="suggestedUsername && !username ? `留空将使用：${suggestedUsername}` : '登录时可用邮箱或用户名'"
            :maxlength="64"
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
            hint="填写邀请码后，邀请人获得返佣，你也会记录归属关系"
            :maxlength="32"
          />

          <label class="flex cursor-pointer items-start gap-2 text-xs leading-relaxed text-text-2">
            <input
              v-model="agreed"
              type="checkbox"
              class="mt-0.5 size-3.5 shrink-0 rounded-none border-border accent-[var(--ink)]"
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

        <div class="mt-6 border-t border-border-soft pt-3 text-xs">
          已有账号？<NuxtLink to="/login" class="text-text-2 underline underline-offset-2 hover:text-text">直接登录</NuxtLink>
        </div>
      </div>
    </div>
  </div>
</template>