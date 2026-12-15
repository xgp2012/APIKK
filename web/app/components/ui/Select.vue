<script setup lang="ts">
/**
 * Select —— 下拉选择（reka-ui Select headless 基座）
 * 触发器与 Input 同高同圆角，保证表单行视觉齐平
 */
import {
  SelectContent,
  SelectIcon,
  SelectItem,
  SelectItemIndicator,
  SelectItemText,
  SelectPortal,
  SelectRoot,
  SelectTrigger,
  SelectValue,
  SelectViewport,
} from 'reka-ui'

export interface SelectOption {
  value: string
  label: string
  disabled?: boolean
}

const props = withDefaults(
  defineProps<{
    modelValue?: string
    options: SelectOption[]
    placeholder?: string
    label?: string
    size?: 'sm' | 'md' | 'lg'
    disabled?: boolean
    /** 前置图标插槽之外的简单文本前缀 */
    prefix?: string
  }>(),
  { size: 'md', disabled: false },
)

const emit = defineEmits<{ 'update:modelValue': [value: string] }>()

const heightClass = computed(() => {
  switch (props.size) {
    case 'sm':
      return 'h-8 text-xs'
    case 'lg':
      return 'h-12 text-md'
    default:
      return 'h-9 text-sm'
  }
})
</script>

<template>
  <div class="flex flex-col gap-1.5">
    <label v-if="label" class="text-xs font-medium text-text-2">{{ label }}</label>
    <SelectRoot
      :model-value="modelValue"
      :disabled="disabled"
      @update:model-value="(value) => emit('update:modelValue', String(value))"
    >
      <SelectTrigger
        class="inline-flex w-full items-center justify-between gap-2 rounded-[var(--radius)] border border-border bg-surface px-3 text-left text-text transition-colors duration-150 hover:border-border-strong focus:border-primary focus:outline-none focus:ring-2 focus:ring-primary/15 disabled:cursor-not-allowed disabled:bg-surface-2 disabled:text-text-3"
        :class="heightClass"
        :aria-label="label ?? placeholder"
      >
        <span class="flex min-w-0 items-center gap-1.5">
          <span v-if="prefix" class="shrink-0 text-text-3">{{ prefix }}</span>
          <SelectValue :placeholder="placeholder ?? '请选择'" class="truncate" />
        </span>
        <SelectIcon class="shrink-0 text-text-3">
          <svg viewBox="0 0 24 24" fill="none" class="size-3.5" aria-hidden="true">
            <path d="M6 9l6 6 6-6" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
        </SelectIcon>
      </SelectTrigger>

      <SelectPortal>
        <SelectContent
          position="popper"
          :side-offset="4"
          class="anim-pop-in z-[95] max-h-64 min-w-[var(--reka-select-trigger-width)] overflow-hidden rounded-[var(--radius)] border border-border bg-surface p-1"
          style="box-shadow: var(--shadow-overlay)"
        >
          <SelectViewport>
            <SelectItem
              v-for="option in options"
              :key="option.value"
              :value="option.value"
              :disabled="option.disabled"
              class="relative flex cursor-pointer select-none items-center gap-2 rounded-[var(--radius-sm)] px-2 py-1.5 pr-7 text-sm text-text-2 outline-none data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50 data-[highlighted]:bg-surface-2 data-[highlighted]:text-text"
            >
              <SelectItemText>{{ option.label }}</SelectItemText>
              <SelectItemIndicator class="absolute right-2 text-primary">
                <svg viewBox="0 0 24 24" fill="none" class="size-3.5" aria-hidden="true">
                  <path d="M5 13l4 4L19 7" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" />
                </svg>
              </SelectItemIndicator>
            </SelectItem>
            <div v-if="!options.length" class="px-2 py-3 text-center text-xs text-text-3">无可选项</div>
          </SelectViewport>
        </SelectContent>
      </SelectPortal>
    </SelectRoot>
  </div>
</template>