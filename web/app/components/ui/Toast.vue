<script setup lang="ts">
/**
 * Toast —— 全局消息容器（单例，挂在 app.vue）
 * 数据源：useToast() 的 items
 */
const { items, dismiss } = useToast()

const toneClass = (tone: string) => {
  switch (tone) {
    case 'ok':
      return 'border-l-tone-emerald'
    case 'warn':
      return 'border-l-tone-amber'
    case 'danger':
      return 'border-l-tone-rose'
    default:
      return 'border-l-primary'
  }
}
</script>

<template>
  <div
    class="pointer-events-none fixed bottom-4 right-4 z-[100] flex w-[min(92vw,22rem)] flex-col gap-2"
    role="status"
    aria-live="polite"
  >
    <TransitionGroup name="toast">
      <div
        v-for="item in items"
        :key="item.id"
        class="anim-toast-in pointer-events-auto flex items-start gap-2 rounded-[var(--radius)] border border-border border-l-[3px] bg-surface p-3"
        :class="toneClass(item.tone)"
        style="box-shadow: var(--shadow-overlay)"
      >
        <div class="min-w-0 flex-1">
          <p class="text-sm font-medium text-text">{{ item.title }}</p>
          <p v-if="item.description" class="mt-0.5 text-xs leading-relaxed text-text-2">
            {{ item.description }}
          </p>
        </div>
        <button
          type="button"
          class="shrink-0 rounded-[var(--radius-sm)] p-0.5 text-text-3 transition-colors hover:text-text"
          aria-label="关闭提示"
          @click="dismiss(item.id)"
        >
          <svg viewBox="0 0 24 24" fill="none" class="size-3.5" aria-hidden="true">
            <path d="M6 6l12 12M18 6L6 18" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
          </svg>
        </button>
      </div>
    </TransitionGroup>
  </div>
</template>

<style scoped>
.toast-enter-active,
.toast-leave-active {
  transition: opacity 160ms ease, transform 160ms ease;
}

.toast-leave-active {
  position: absolute;
  right: 0;
  width: 100%;
}

.toast-enter-from,
.toast-leave-to {
  opacity: 0;
  transform: translateY(6px);
}
</style>