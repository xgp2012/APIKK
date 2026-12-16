<script setup lang="ts">
/**
 * Button —— 扁平按钮
 *
 * 变体：solid（主行动）/ outline（次级）/ ghost（低强调）
 * 高度：sm 32 / md 36 / lg 40（plan 11.2 组件规范）
 */
type Variant = 'solid' | 'outline' | 'ghost'
type Size = 'sm' | 'md' | 'lg'

const props = withDefaults(
  defineProps<{
    variant?: Variant
    size?: Size
    /** 原生 type，默认 button 避免误触发 form submit */
    type?: 'button' | 'submit' | 'reset'
    /** 传入则渲染为链接（内链 NuxtLink / 外链 a） */
    to?: string
    /** 外部链接 */
    href?: string
    disabled?: boolean
    loading?: boolean
    /** 撑满父容器 */
    block?: boolean
    /** 方形图标按钮 */
    iconOnly?: boolean
  }>(),
  {
    variant: 'solid',
    size: 'md',
    type: 'button',
    disabled: false,
    loading: false,
    block: false,
    iconOnly: false,
  },
)

const sizeClass = computed(() => {
  switch (props.size) {
    case 'sm':
      return 'h-8 px-3 text-xs gap-1.5'
    case 'lg':
      return 'h-10 px-5 text-base gap-2'
    default:
      return 'h-9 px-4 text-sm gap-2'
  }
})

const variantClass = computed(() => {
  switch (props.variant) {
    case 'outline':
      // 次级：只有 1px 墨框，悬停整块反相
      return 'border border-ink bg-transparent text-text hover:bg-ink hover:text-paper'
    case 'ghost':
      return 'text-text-2 hover:bg-surface-2 hover:text-text'
    default:
      // 主行动：实心墨块，悬停反相成纸底墨字
      return 'border border-ink bg-primary text-paper hover:bg-paper hover:text-text'
  }
})

const isDisabled = computed(() => props.disabled || props.loading)
</script>

<template>
  <component
    :is="to || href ? (href ? 'a' : 'NuxtLink') : 'button'"
    :to="to"
    :href="href"
    :type="to || href ? undefined : type"
    :disabled="to || href ? undefined : isDisabled"
    :aria-disabled="isDisabled || undefined"
    :aria-busy="loading || undefined"
    class="inline-flex select-none items-center justify-center rounded-[var(--radius)] font-medium transition-colors duration-150 active:translate-y-px disabled:cursor-not-allowed disabled:opacity-40"
    :class="[sizeClass, variantClass, block ? 'w-full' : '', iconOnly ? 'aspect-square px-0' : '']"
  >
    <span
      v-if="loading"
      class="size-3.5 animate-spin rounded-full border-2 border-current border-t-transparent"
      aria-hidden="true"
    />
    <slot />
  </component>
</template>