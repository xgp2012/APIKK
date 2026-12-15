<script setup lang="ts">
/**
 * Badge —— 语义色标签
 *
 * 规范：soft 底 + 同色文字，圆角 6px（--radius-sm）；不得使用默认灰度以外的装饰
 */
type Tone = 'cyan' | 'violet' | 'amber' | 'emerald' | 'rose' | 'neutral' | 'primary' | 'ok' | 'warn' | 'danger'

const props = withDefaults(
  defineProps<{
    tone?: Tone
    /** 尺寸 */
    size?: 'sm' | 'md'
    /** 可选：圆点前缀 */
    dot?: boolean
  }>(),
  { tone: 'neutral', size: 'sm', dot: false },
)

const toneClass = computed(() => {
  switch (props.tone) {
    case 'cyan':
      return 'bg-tone-cyan-soft text-tone-cyan'
    case 'violet':
      return 'bg-tone-violet-soft text-tone-violet'
    case 'amber':
      return 'bg-tone-amber-soft text-tone-amber'
    case 'emerald':
    case 'ok':
      return 'bg-tone-emerald-soft text-tone-emerald'
    case 'rose':
    case 'danger':
      return 'bg-tone-rose-soft text-tone-rose'
    case 'warn':
      return 'bg-tone-amber-soft text-tone-amber'
    case 'primary':
      return 'bg-primary-soft text-primary'
    default:
      return 'bg-surface-2 text-text-2'
  }
})

const sizeClass = computed(() => (props.size === 'md' ? 'h-6 px-2.5 text-xs' : 'h-5 px-2 text-[11px]'))
</script>

<template>
  <span
    class="inline-flex items-center gap-1.5 whitespace-nowrap rounded-[var(--radius-sm)] font-medium"
    :class="[toneClass, sizeClass]"
  >
    <span v-if="dot" class="size-1.5 rounded-full bg-current" aria-hidden="true" />
    <slot />
  </span>
</template>