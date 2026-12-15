<script setup lang="ts">
/**
 * Tabs —— 标签页（reka-ui Tabs headless 基座）
 *
 * 用法：
 * <UiTabs v-model="tab" :items="[{value:'a',label:'A'}]">
 *   <template #panel-a>...</template>
 * </UiTabs>
 */
import { TabsContent, TabsList, TabsRoot, TabsTrigger } from 'reka-ui'

export interface TabItem {
  value: string
  label: string
  /** 可选计数/徽标文本 */
  badge?: string
}

withDefaults(
  defineProps<{
    modelValue: string
    items: TabItem[]
    /** 尺寸 */
    size?: 'sm' | 'md'
  }>(),
  { size: 'md' },
)

const emit = defineEmits<{ 'update:modelValue': [value: string] }>()
</script>

<template>
  <TabsRoot
    :model-value="modelValue"
    class="flex flex-col gap-4"
    @update:model-value="(value) => emit('update:modelValue', String(value))"
  >
    <TabsList class="flex items-center gap-1 border-b border-border" aria-label="标签页">
      <TabsTrigger
        v-for="item in items"
        :key="item.value"
        :value="item.value"
        class="-mb-px inline-flex items-center gap-1.5 border-b-2 border-transparent text-text-3 transition-colors duration-150 hover:text-text-2 data-[state=active]:border-primary data-[state=active]:text-text"
        :class="size === 'sm' ? 'h-8 px-2 text-xs' : 'h-9 px-3 text-sm'"
      >
        {{ item.label }}
        <span
          v-if="item.badge"
          class="rounded-[var(--radius-sm)] bg-surface-2 px-1.5 text-[11px] text-text-3"
        >{{ item.badge }}</span>
      </TabsTrigger>
    </TabsList>

    <TabsContent v-for="item in items" :key="item.value" :value="item.value" class="focus:outline-none">
      <slot :name="`panel-${item.value}`" />
    </TabsContent>
  </TabsRoot>
</template>