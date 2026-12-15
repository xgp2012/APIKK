<script setup lang="ts">
/**
 * CodeBlock —— 代码块（带复制与多片段切换）
 *
 * 用法一（单段）：<UiCodeBlock :code="cmd" lang="bash" filename="terminal" />
 * 用法二（多段）：<UiCodeBlock :snippets="[{label:'curl',lang:'bash',code:'...'}]" />
 */
export interface CodeSnippet {
  label: string
  lang?: string
  filename?: string
  code: string
}

const props = withDefaults(
  defineProps<{
    code?: string
    lang?: string
    filename?: string
    snippets?: CodeSnippet[]
    /** 最大高度，超出滚动 */
    maxHeight?: string
  }>(),
  { lang: 'bash', maxHeight: '560px' },
)

const activeIndex = ref(0)

const tabs = computed<CodeSnippet[]>(() => {
  if (props.snippets?.length) return props.snippets
  return [{ label: props.lang, lang: props.lang, filename: props.filename, code: props.code ?? '' }]
})

const current = computed(() => tabs.value[activeIndex.value] ?? tabs.value[0]!)
</script>

<template>
  <div class="overflow-hidden rounded-[var(--radius)] border border-border bg-surface">
    <div class="flex items-center justify-between gap-2 border-b border-border bg-surface-2 px-3 py-1.5">
      <div class="flex items-center gap-1 overflow-x-auto" role="tablist" aria-label="代码语言">
        <button
          v-for="(item, index) in tabs"
          :key="item.label"
          type="button"
          role="tab"
          :aria-selected="index === activeIndex"
          class="rounded-[var(--radius-sm)] px-2 py-1 text-xs transition-colors duration-150"
          :class="index === activeIndex ? 'bg-surface text-text font-medium' : 'text-text-3 hover:text-text-2'"
          @click="activeIndex = index"
        >
          {{ item.label }}
        </button>
      </div>
      <div class="flex items-center gap-2">
        <span v-if="current?.filename" class="hidden font-mono text-[11px] text-text-3 sm:inline">
          {{ current.filename }}
        </span>
        <UiCopyButton :text="current?.code ?? ''" label="复制" />
      </div>
    </div>
    <pre
      class="overflow-auto bg-surface p-3.5 font-mono text-[12.5px] leading-relaxed text-text-2"
      :style="{ maxHeight }"
    ><code>{{ current?.code }}</code></pre>
  </div>
</template>