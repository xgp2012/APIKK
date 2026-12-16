<script setup lang="ts">
/**
 * Dialog —— 浮层（唯一允许使用阴影的层级：shadow-overlay）
 * 基座：reka-ui Dialog（焦点陷阱 / Esc / aria 全由 headless 层保证）
 */
import {
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogOverlay,
  DialogPortal,
  DialogRoot,
  DialogTitle,
} from 'reka-ui'

const props = withDefaults(
  defineProps<{
    open: boolean
    title?: string
    description?: string
    size?: 'sm' | 'md' | 'lg'
    /** 点击遮罩是否关闭 */
    dismissible?: boolean
  }>(),
  { size: 'md', dismissible: true },
)

const emit = defineEmits<{ 'update:open': [value: boolean] }>()

const openModel = computed({
  get: () => props.open,
  set: (value: boolean) => emit('update:open', value),
})

const widthClass = computed(() => {
  switch (props.size) {
    case 'sm':
      return 'max-w-sm'
    case 'lg':
      return 'max-w-2xl'
    default:
      return 'max-w-lg'
  }
})
</script>

<template>
  <DialogRoot v-model:open="openModel">
    <DialogPortal>
      <DialogOverlay class="anim-fade-in fixed inset-0 z-[90] bg-black/60" />
      <DialogContent
        class="anim-pop-in fixed left-1/2 top-1/2 z-[91] w-[calc(100vw-2rem)] -translate-x-1/2 -translate-y-1/2 rounded-[var(--radius-lg)] border-2 border-ink bg-surface p-5 focus:outline-none"
        :class="widthClass"
        style="box-shadow: var(--shadow-overlay)"
        @pointer-down-outside="dismissible ? (openModel = false) : undefined"
        @escape-key-down="dismissible ? (openModel = false) : undefined"
      >
        <div class="flex items-start justify-between gap-3 border-b border-border-soft pb-3">
          <div class="min-w-0">
            <DialogTitle v-if="title" class="text-md font-semibold text-text">{{ title }}</DialogTitle>
            <DialogDescription v-if="description" class="mt-1 text-xs leading-relaxed text-text-2">
              {{ description }}
            </DialogDescription>
          </div>
          <DialogClose
            class="-mr-1 -mt-1 rounded-[var(--radius-sm)] p-1 text-text-3 transition-colors hover:bg-surface-2 hover:text-text"
            aria-label="关闭"
          >
            <svg viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
              <path d="M6 6l12 12M18 6L6 18" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
            </svg>
          </DialogClose>
        </div>

        <div class="mt-4">
          <slot />
        </div>

        <div v-if="$slots.footer" class="mt-5 flex items-center justify-end gap-2">
          <slot name="footer" :close="() => (openModel = false)" />
        </div>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>