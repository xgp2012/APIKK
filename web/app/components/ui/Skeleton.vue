<script setup lang="ts">
/**
 * Skeleton —— 加载占位
 * 扁平灰块 + 1px 软线描边：像待填写的表格空位，不做微光扫过
 */
const props = withDefaults(
  defineProps<{
    /** CSS 宽度，如 '100%' / '12rem' */
    width?: string
    /** CSS 高度 */
    height?: string
    /** 圆角：sm / base / lg / full */
    rounded?: 'sm' | 'base' | 'lg' | 'full'
    /** 重复条数（多行文本占位） */
    count?: number
    /** 最后一条收窄比例 */
    lastLineWidth?: string
  }>(),
  { width: '100%', height: '12px', rounded: 'sm', count: 1, lastLineWidth: '60%' },
)

const radiusClass = computed(() => {
  switch (props.rounded) {
    case 'base':
      return 'rounded-[var(--radius)]'
    case 'lg':
      return 'rounded-[var(--radius-lg)]'
    case 'full':
      return 'rounded-full'
    default:
      return 'rounded-[var(--radius-sm)]'
  }
})
</script>

<template>
  <div class="flex flex-col gap-2" role="status" aria-live="polite" aria-label="加载中">
    <span
      v-for="index in count"
      :key="index"
      class="skeleton-block block border border-border-soft"
      :class="radiusClass"
      :style="{
        width: index === count && count > 1 ? lastLineWidth : width,
        height,
      }"
      aria-hidden="true"
    />
    <span class="sr-only">加载中…</span>
  </div>
</template>