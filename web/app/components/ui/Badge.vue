<script setup lang="ts">
/**
 * Badge —— 状态标签（黑白工业风）
 *
 * 规范：零圆角、1px 硬描边；状态靠反相 / 实线 / 虚线区分，只有危险态带红。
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

/**
 * 黑白系统里的状态区分不靠色相，靠「反相 / 描边 / 虚线描边」三种印刷手段：
 *   - 确认态（emerald/ok）= 黑底白字铭牌
 *   - 危险态（rose/danger）= 唯一保留的红色
 *   - 待定态（amber/warn）  = 虚线描边（未定稿的观感）
 *   - 信息态（cyan/violet/primary/info）= 实线描边
 *   - 中性 = 浅灰底无描边
 */
const toneClass = computed(() => {
  switch (props.tone) {
    case 'emerald':
    case 'ok':
      return 'bg-ink text-paper border border-ink'
    case 'rose':
    case 'danger':
      return 'bg-danger-soft text-danger border border-danger'
    case 'amber':
    case 'warn':
      return 'bg-paper text-text border border-dashed border-ink'
    case 'cyan':
    case 'violet':
    case 'primary':
    case 'info':
      return 'bg-paper text-text border border-ink'
    default:
      return 'bg-surface-2 text-text-2 border border-transparent'
  }
})

const sizeClass = computed(() => (props.size === 'md' ? 'h-6 px-2.5 text-xs' : 'h-5 px-2 text-[11px]'))
</script>

<template>
  <span
    class="inline-flex items-center gap-1.5 whitespace-nowrap rounded-[var(--radius-sm)] font-medium"
    :class="[toneClass, sizeClass]"
  >
    <span v-if="dot" class="size-1.5 bg-current" aria-hidden="true" />
    <slot />
  </span>
</template>