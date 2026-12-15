<script setup lang="ts">
/**
 * CopyButton —— 复制到剪贴板
 * 兼容非安全上下文（http）下 navigator.clipboard 不可用的情况
 */
const props = withDefaults(
  defineProps<{
    text: string
    /** 是否显示文案 */
    label?: string
    size?: 'sm' | 'md'
    disabled?: boolean
  }>(),
  { label: '', size: 'sm', disabled: false },
)

const toast = useToast()
const copied = ref(false)

async function copy() {
  if (props.disabled) return
  let ok = false
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(props.text)
      ok = true
    }
  } catch {
    ok = false
  }
  if (!ok) {
    // 降级：临时 textarea + execCommand
    const el = document.createElement('textarea')
    el.value = props.text
    el.setAttribute('readonly', '')
    el.style.position = 'fixed'
    el.style.opacity = '0'
    document.body.appendChild(el)
    el.select()
    try {
      ok = document.execCommand('copy')
    } catch {
      ok = false
    }
    document.body.removeChild(el)
  }
  if (ok) {
    copied.value = true
    toast.success('已复制到剪贴板')
    setTimeout(() => (copied.value = false), 1600)
  } else {
    toast.error('复制失败', '请手动选中文本复制')
  }
}
</script>

<template>
  <button
    type="button"
    class="inline-flex items-center gap-1.5 rounded-[var(--radius-sm)] border border-border px-2 text-text-2 transition-colors duration-150 hover:border-border-strong hover:bg-surface-2 hover:text-text disabled:cursor-not-allowed disabled:opacity-50"
    :class="size === 'sm' ? 'h-6 text-[11px]' : 'h-8 text-xs'"
    :disabled="disabled"
    :aria-label="copied ? '已复制' : '复制'"
    @click="copy"
  >
    <svg v-if="!copied" viewBox="0 0 24 24" fill="none" class="size-3.5" aria-hidden="true">
      <rect x="9" y="9" width="11" height="11" rx="2" stroke="currentColor" stroke-width="1.6" />
      <path d="M15 5.5A1.5 1.5 0 0 0 13.5 4h-8A1.5 1.5 0 0 0 4 5.5v8A1.5 1.5 0 0 0 5.5 15" stroke="currentColor" stroke-width="1.6" />
    </svg>
    <svg v-else viewBox="0 0 24 24" fill="none" class="size-3.5 text-ok" aria-hidden="true">
      <path d="M5 13l4 4L19 7" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
    <span v-if="label">{{ copied ? '已复制' : label }}</span>
  </button>
</template>