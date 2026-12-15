<script setup lang="ts">
/**
 * EmptyState —— 空状态
 * 单一主行动：action 插槽只放一个按钮
 */
withDefaults(
  defineProps<{
    title?: string
    description?: string
    /** 紧凑模式（表格内嵌） */
    compact?: boolean
  }>(),
  { title: '暂无数据', compact: false },
)
</script>

<template>
  <div
    class="flex flex-col items-center justify-center text-center"
    :class="compact ? 'gap-2 py-8' : 'gap-3 py-14'"
  >
    <div class="flex size-10 items-center justify-center rounded-[var(--radius)] bg-surface-2 text-text-3">
      <slot name="icon">
        <svg viewBox="0 0 24 24" fill="none" class="size-5" aria-hidden="true">
          <rect x="3.5" y="5.5" width="17" height="13" rx="2" stroke="currentColor" stroke-width="1.5" />
          <path d="M3.5 10h17" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
        </svg>
      </slot>
    </div>
    <div class="space-y-1">
      <p class="text-sm font-medium text-text">{{ title }}</p>
      <p v-if="description" class="mx-auto max-w-sm text-xs leading-relaxed text-text-3">{{ description }}</p>
    </div>
    <div v-if="$slots.action" class="mt-1">
      <slot name="action" />
    </div>
  </div>
</template>