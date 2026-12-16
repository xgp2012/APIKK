<script setup lang="ts">
/**
 * Table —— 数据表格
 *
 * 规范（plan 11.2）：斑马纹关闭、行 hover 用 surface-2、表头粘性（sticky）
 * 每列可用 `#cell-<key>` 插槽自定义渲染，未提供时直接输出原值
 */
export interface TableColumn {
  key: string
  title: string
  align?: 'left' | 'right' | 'center'
  /** CSS 宽度 */
  width?: string
  /** 数值列：等宽数字 + 默认右对齐 */
  numeric?: boolean
  /** 移动端是否隐藏 */
  hideOnMobile?: boolean
}

const props = withDefaults(
  defineProps<{
    columns: TableColumn[]
    rows: Record<string, unknown>[]
    /** 行标识字段名，用于 key */
    rowKey?: string
    loading?: boolean
    emptyText?: string
    /** 表头是否粘性 */
    sticky?: boolean
    /** 紧凑行高 */
    dense?: boolean
  }>(),
  {
    rowKey: 'id',
    loading: false,
    emptyText: '暂无数据',
    sticky: true,
    dense: false,
  },
)

function alignClass(column: TableColumn): string {
  const align = column.align ?? (column.numeric ? 'right' : 'left')
  if (align === 'right') return 'text-right'
  if (align === 'center') return 'text-center'
  return 'text-left'
}

function keyOf(row: Record<string, unknown>, index: number): string {
  const raw = row[props.rowKey]
  return raw === undefined || raw === null ? `row-${index}` : String(raw)
}
</script>

<template>
  <div class="overflow-hidden rounded-[var(--radius)] border border-border bg-surface">
    <div class="overflow-x-auto">
      <table class="w-full border-collapse text-sm">
        <thead :class="sticky ? 'sticky top-0 z-10' : ''">
          <tr class="bg-surface-2">
            <th
              v-for="column in columns"
              :key="column.key"
              scope="col"
              class="border-b border-border px-3 py-2 text-[11px] font-medium tracking-wide text-text-2"
              :class="[alignClass(column), column.hideOnMobile ? 'hidden md:table-cell' : '']"
              :style="column.width ? { width: column.width } : undefined"
            >
              {{ column.title }}
            </th>
          </tr>
        </thead>
        <tbody>
          <tr v-if="loading">
            <td :colspan="columns.length" class="px-3 py-6">
              <UiSkeleton :count="3" height="10px" />
            </td>
          </tr>
          <tr v-else-if="!rows.length">
            <td :colspan="columns.length" class="px-3">
              <UiEmptyState compact :title="emptyText" />
            </td>
          </tr>
          <tr
            v-for="(row, index) in loading ? [] : rows"
            :key="keyOf(row, index)"
            class="border-b border-border-soft transition-colors duration-150 last:border-0 hover:bg-surface-2"
          >
            <td
              v-for="column in columns"
              :key="column.key"
              class="px-3 text-text-2"
              :class="[
                alignClass(column),
                column.numeric ? 'font-mono tabular-nums' : '',
                dense ? 'py-1.5' : 'py-2.5',
                column.hideOnMobile ? 'hidden md:table-cell' : '',
              ]"
            >
              <slot :name="`cell-${column.key}`" :row="row" :value="row[column.key]" :index="index">
                {{ row[column.key] ?? '—' }}
              </slot>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>