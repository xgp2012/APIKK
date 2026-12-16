<script setup lang="ts">
/**
 * Card —— 基础容器
 * 层级只靠 1px 硬线 + 背景色阶表达，不用投影（浮层除外）
 */
const props = withDefaults(
  defineProps<{
    /** 内边距 */
    padding?: 'none' | 'sm' | 'md' | 'lg'
    /** 标题（也可用 #title 插槽） */
    title?: string
    description?: string
    /** 顶部是否加悬停底色（列表卡片用） */
    hoverable?: boolean
    /** 内容区是否撑高（等宽卡片对齐用） */
    fullHeight?: boolean
  }>(),
  { padding: 'md', hoverable: false, fullHeight: false },
)

const padClass = computed(() => {
  switch (props.padding) {
    case 'none':
      return 'p-0'
    case 'sm':
      return 'p-3'
    case 'lg':
      return 'p-6'
    default:
      return 'p-4'
  }
})
</script>

<template>
  <section
    class="rounded-[var(--radius)] border border-border bg-surface"
    :class="[
      padding === 'none' ? '' : padClass,
      hoverable ? 'transition-colors duration-150 hover:bg-surface-2' : '',
      fullHeight ? 'flex h-full flex-col' : '',
    ]"
  >
    <header
      v-if="title || $slots.title || $slots.actions"
      class="mb-3 flex items-start justify-between gap-3 border-b border-border-soft pb-2.5"
    >
      <div class="min-w-0">
        <slot name="title">
          <h3 class="truncate text-sm font-semibold text-text">{{ title }}</h3>
        </slot>
        <p v-if="description" class="mt-0.5 text-xs text-text-3">{{ description }}</p>
      </div>
      <slot name="actions" />
    </header>

    <slot />

    <footer v-if="$slots.footer" class="mt-3 border-t border-border-soft pt-3">
      <slot name="footer" />
    </footer>
  </section>
</template>