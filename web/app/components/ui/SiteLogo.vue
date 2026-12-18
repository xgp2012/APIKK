<script setup lang="ts">
/**
 * 站点标识（Logo）。
 *
 * 规则（有用例时优先展示后台配置，不做任何图形编造）：
 * - 后台配置了站点素材或外链 → 直接渲染图片；
 * - 未配置 → 回落到排版字标（站点名首字母 + 墨色底），与整站的工业风一致；
 * - 图片只做等比缩放，不裁切、不加圆角/阴影/滤镜。
 */
const props = withDefaults(
  defineProps<{
    /** 边长档位：sm=20px（页脚/控制台）、md=24px（营销页头） */
    size?: 'sm' | 'md'
    /** 底色：ink=浅底（营销/控制台）、inverse=深底（后台侧栏） */
    tone?: 'ink' | 'inverse'
  }>(),
  { size: 'md', tone: 'ink' },
)

const { name, logoUrl, hasLogo } = useSiteBranding()

const boxClass = computed(() => {
  const size = props.size === 'sm' ? 'size-5 text-[11px]' : 'size-6 text-[13px]'
  const color = props.tone === 'inverse' ? 'bg-paper text-ink' : 'bg-ink text-paper'
  return `${size} ${color}`
})
const imgClass = computed(() => (props.size === 'sm' ? 'h-5 max-w-[5rem]' : 'h-6 max-w-[6rem]'))
/** 未配置 Logo 时的字标：站点名首字符（中文取首字，英文取首字母大写）。 */
const initial = computed(() => (name.value || 'G').trim().charAt(0).toUpperCase() || 'G')
</script>

<template>
  <img
    v-if="hasLogo"
    :src="logoUrl"
    :alt="name"
    :class="[imgClass, 'w-auto object-contain']"
    decoding="async"
  >
  <span
    v-else
    :class="[boxClass, 'flex shrink-0 items-center justify-center rounded-[var(--radius-sm)] font-bold']"
    aria-hidden="true"
  >{{ initial }}</span>
</template>