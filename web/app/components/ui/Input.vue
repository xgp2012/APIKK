<script setup lang="ts">
/**
 * Input —— 自研输入框
 *
 * 规范（plan 11.2）：44/48px 触控友好高度可选；错误态显示左侧 3px 语义色竖条
 */
const props = withDefaults(
  defineProps<{
    modelValue?: string | number
    /** 输入类型 */
    type?: 'text' | 'email' | 'password' | 'number' | 'search' | 'tel' | 'url'
    size?: 'sm' | 'md' | 'lg'
    label?: string
    placeholder?: string
    hint?: string
    /** 错误文案；非空即进入错误态 */
    error?: string
    disabled?: boolean
    readonly?: boolean
    required?: boolean
    autocomplete?: string
    maxlength?: number
    /** 前置图标名（lucide 组件名由插槽代替更灵活，这里留插槽） */
    id?: string
  }>(),
  {
    type: 'text',
    size: 'md',
    disabled: false,
    readonly: false,
    required: false,
  },
)

const emit = defineEmits<{
  'update:modelValue': [value: string]
  blur: [event: FocusEvent]
  focus: [event: FocusEvent]
  enter: []
}>()

let uid = 0
const fallbackId = `gh-input-${++uid}`
const inputId = computed(() => props.id ?? fallbackId)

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

const value = computed({
  get: () => (props.modelValue === undefined || props.modelValue === null ? '' : String(props.modelValue)),
  set: (next: string) => emit('update:modelValue', next),
})

function onInput(event: Event) {
  value.value = (event.target as HTMLInputElement).value
}
</script>

<template>
  <div class="flex flex-col gap-1.5">
    <label v-if="label" :for="inputId" class="text-xs font-medium text-text-2">
      {{ label }}
      <span v-if="required" class="text-danger" aria-hidden="true">*</span>
    </label>

    <div class="relative flex items-center">
      <!-- 错误态左侧 3px 语义色条 -->
      <span
        v-if="error"
        class="pointer-events-none absolute left-0 top-1/2 h-[60%] w-[3px] -translate-y-1/2 rounded-full bg-danger"
        aria-hidden="true"
      />
      <slot name="prefix" />
      <input
        :id="inputId"
        v-model="value"
        :type="type"
        :placeholder="placeholder"
        :disabled="disabled"
        :readonly="readonly"
        :required="required"
        :autocomplete="autocomplete"
        :maxlength="maxlength"
        :aria-invalid="error ? 'true' : undefined"
        :aria-describedby="error ? `${inputId}-error` : hint ? `${inputId}-hint` : undefined"
        class="w-full rounded-[var(--radius)] border bg-surface px-3 text-text placeholder:text-text-3 transition-colors duration-150 disabled:cursor-not-allowed disabled:bg-surface-2 disabled:text-text-3 focus:outline-none"
        :class="[
          heightClass,
          error
            ? 'border-danger pl-3.5 focus:border-danger focus:ring-2 focus:ring-danger/20'
            : 'border-border focus:border-primary focus:ring-2 focus:ring-primary/15',
          $slots.suffix ? 'pr-10' : '',
        ]"
        @input="onInput"
        @blur="emit('blur', $event)"
        @focus="emit('focus', $event)"
        @keyup.enter="emit('enter')"
      >
      <span v-if="$slots.suffix" class="absolute inset-y-0 right-2 flex items-center">
        <slot name="suffix" />
      </span>
    </div>

    <p v-if="error" :id="`${inputId}-error`" class="text-xs text-danger">{{ error }}</p>
    <p v-else-if="hint" :id="`${inputId}-hint`" class="text-xs text-text-3">{{ hint }}</p>
  </div>
</template>