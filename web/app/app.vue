<script setup lang="ts">
/**
 * 应用根组件
 * - 深浅色：cookie → html class 在 SSR 首屏即注入，避免闪烁
 * - 全局 Toast 挂载点放在这里，任何布局都能触发
 */
const { htmlClass } = useTheme()

useHead({
  htmlAttrs: { class: htmlClass },
})
</script>

<template>
  <div>
    <NuxtLoadingIndicator color="var(--primary)" :height="2" />
    <NuxtLayout>
      <NuxtPage />
    </NuxtLayout>
    <UiToast />
  </div>
</template>