<script setup lang="ts">
/**
 * 博客索引（prerender，@nuxt/content）
 */
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)

const { data: posts } = await useAsyncData('blog:list', () =>
  queryCollection('blog').order('date', 'DESC').all(),
)

const list = computed(() => posts.value ?? [])

useSeoMeta({
  title: '博客 · GateHub',
  description: '多模型接入、网关架构、流式传输与成本控制的实践笔记。',
  ogTitle: 'GateHub 博客',
  ogDescription: '多模型接入与网关工程实践。',
  ogType: 'website',
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}/blog` }],
  script: [
    jsonLdScript(breadcrumbLd([
      { name: '首页', url: `${siteUrl}/` },
      { name: '博客', url: `${siteUrl}/blog` },
    ])),
  ],
})
</script>

<template>
  <div class="mx-auto w-full max-w-3xl px-4 py-12">
    <header>
      <UiBadge tone="violet">实践笔记</UiBadge>
      <h1 class="mt-3 text-2xl font-semibold tracking-tight text-text">博客</h1>
      <p class="mt-2 text-sm leading-relaxed text-text-2">
        关于多模型接入、网关架构、流式传输与成本控制的记录。均为实际落地过程中的取舍，不做概念科普。
      </p>
    </header>

    <div class="mt-8 divide-y divide-border border-y border-border">
      <NuxtLink
        v-for="post in list"
        :key="post.path"
        :to="post.path"
        class="group flex flex-col gap-1 py-4 transition-colors duration-150 hover:bg-surface-2/40"
      >
        <div class="flex items-center gap-2">
          <span class="font-mono text-[11px] tabular-nums text-text-3">{{ post.date ?? '' }}</span>
          <UiBadge v-if="post.tag" tone="neutral">{{ post.tag }}</UiBadge>
        </div>
        <h2 class="text-md font-medium text-text group-hover:text-primary">{{ post.title }}</h2>
        <p class="text-sm leading-relaxed text-text-2">{{ post.description }}</p>
      </NuxtLink>
    </div>

    <UiCard v-if="!list.length" class="mt-8" padding="none">
      <UiEmptyState title="还没有文章" description="内容正在准备中，可以先阅读开发者文档。" />
    </UiCard>

    <div class="mt-8 flex flex-wrap gap-2">
      <UiButton to="/docs/quickstart" size="sm" variant="outline">快速开始</UiButton>
      <UiButton to="/changelog" size="sm" variant="ghost">更新日志</UiButton>
    </div>
  </div>
</template>