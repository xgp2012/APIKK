<script setup lang="ts">
/**
 * StepUp —— 敏感操作二次验证弹窗
 *
 * 后端 POST /auth/step-up：已绑定 TOTP 必须带 6 位动态码，未绑定可留空。
 * 由父级持有状态（useStepUp 的 open / submitting / errorText），本组件只负责收集验证码。
 */
const props = withDefaults(
  defineProps<{
    open: boolean
    title?: string
    description?: string
    loading?: boolean
    error?: string
  }>(),
  {
    title: '敏感操作二次验证',
    description: '该操作需要 step-up 票据。已绑定 TOTP 的账号请输入验证器当前的 6 位动态码；未绑定的账号留空即可。',
    loading: false,
    error: '',
  },
)

const emit = defineEmits<{ 'update:open': [value: boolean]; confirm: [code: string] }>()

const code = ref('')

watch(
  () => props.open,
  value => {
    if (value) code.value = ''
  },
)

function submit() {
  emit('confirm', code.value)
}
</script>

<template>
  <UiDialog
    :open="open"
    :title="title"
    :description="description"
    size="sm"
    @update:open="value => emit('update:open', value)"
  >
    <div class="space-y-3">
      <UiInput
        v-model="code"
        label="动态验证码（6 位数字）"
        placeholder="123456"
        :maxlength="6"
        autocomplete="one-time-code"
        :error="error"
        hint="未开启 TOTP 的账号可留空，仅校验当前会话"
        @enter="submit"
      />
      <p class="text-[11px] leading-relaxed text-text-3">
        票据 5 分钟内有效，且与本账号绑定；确认后会自动重放刚才的操作。
      </p>
    </div>
    <template #footer="{ close }">
      <UiButton size="sm" variant="ghost" @click="close">取消</UiButton>
      <UiButton size="sm" :loading="loading" @click="submit">验证并继续</UiButton>
    </template>
  </UiDialog>
</template>