<script setup lang="ts">
/**
 * Pagination —— 分页器
 *
 * 纯受控组件：page / pageSize / total 由父级持有，本组件只发事件
 * 页号算法：首尾常驻 + 当前页左右各 1 位 + 省略号折叠
 */
const props = withDefaults(
  defineProps<{
    page: number
    pageSize: number
    total: number
    /** 当前页两侧保留的页数 */
    siblingCount?: number
    /** 是否显示「共 N 条」 */
    showTotal?: boolean
  }>(),
  { siblingCount: 1, showTotal: true },
)

const emit = defineEmits<{ 'update:page': [value: number] }>()

const pageCount = computed(() => Math.max(1, Math.ceil(props.total / Math.max(1, props.pageSize))))

const pages = computed<(number | '…')[]>(() => {
  const count = pageCount.value
  const current = Math.min(Math.max(1, props.page), count)
  const span = props.siblingCount * 2 + 3

  if (count <= span) return Array.from({ length: count }, (_, i) => i + 1)

  const left = Math.max(2, current - props.siblingCount)
  const right = Math.min(count - 1, current + props.siblingCount)
  const items: (number | '…')[] = [1]

  if (left > 2) items.push('…')
  for (let i = left; i <= right; i += 1) items.push(i)
  if (right < count - 1) items.push('…')
  items.push(count)
  return items
})

function goto(next: number) {
  const clamped = Math.min(Math.max(1, next), pageCount.value)
  if (clamped !== props.page) emit('update:page', clamped)
}
</script>

<template>
  <div class="flex flex-wrap items-center justify-between gap-3">
    <p v-if="showTotal" class="text-xs text-text-3">
      共 <span class="font-mono tabular-nums text-text-2">{{ total }}</span> 条 ·
      每页 <span class="font-mono tabular-nums text-text-2">{{ pageSize }}</span>
    </p>
    <nav class="flex items-center gap-1" aria-label="分页">
      <button
        type="button"
        class="inline-flex h-8 items-center rounded-[var(--radius-sm)] border border-border px-2 text-xs text-text-2 transition-colors hover:bg-surface-2 disabled:cursor-not-allowed disabled:opacity-40"
        :disabled="page <= 1"
        @click="goto(page - 1)"
      >
        上一页
      </button>

      <template v-for="(item, index) in pages" :key="`${item}-${index}`">
        <span v-if="item === '…'" class="px-1 text-xs text-text-3">…</span>
        <button
          v-else
          type="button"
          class="inline-flex size-8 items-center justify-center rounded-[var(--radius-sm)] border text-xs tabular-nums transition-colors"
          :class="
            item === page
              ? 'border-primary bg-primary-soft font-medium text-primary'
              : 'border-border text-text-2 hover:bg-surface-2'
          "
          :aria-current="item === page ? 'page' : undefined"
          @click="goto(item)"
        >
          {{ item }}
        </button>
      </template>

      <button
        type="button"
        class="inline-flex h-8 items-center rounded-[var(--radius-sm)] border border-border px-2 text-xs text-text-2 transition-colors hover:bg-surface-2 disabled:cursor-not-allowed disabled:opacity-40"
        :disabled="page >= pageCount"
        @click="goto(page + 1)"
      >
        下一页
      </button>
    </nav>
  </div>
</template>