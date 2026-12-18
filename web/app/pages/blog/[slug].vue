<script setup lang="ts">
/**
 * 博客详情（prerender，@nuxt/content）
 */
const route = useRoute()
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)

const { data: post } = await useAsyncData(`blog:${route.path}`, () =>
  queryCollection('blog').path(route.path).first(),
)

if (!post.value) {
  throw createError({ statusCode: 404, statusMessage: '文章不存在', fatal: true })
}

const postTitle = computed(() => post.value?.title ?? '博客')
const postDesc = computed(() => post.value?.description ?? '')
const { name: brandName } = useSiteBranding()

useSeoMeta({
  title: postTitle.value,
  description: postDesc.value,
  ogTitle: postTitle.value,
  ogDescription: postDesc.value,
  ogType: 'article',
  articlePublishedTime: post.value?.date,
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}${route.path}` }],
  script: [
    jsonLdScript({
      '@context': 'https://schema.org',
      '@type': 'BlogPosting',
      headline: postTitle.value,
      description: postDesc.value,
      datePublished: post.value?.date,
      url: `${siteUrl}${route.path}`,
      author: { '@type': 'Organization', name: brandName.value },
    }),
    jsonLdScript(breadcrumbLd([
      { name: '首页', url: `${siteUrl}/` },
      { name: '博客', url: `${siteUrl}/blog` },
      { name: postTitle.value, url: `${siteUrl}${route.path}` },
    ])),
  ],
})
</script>

<template>
  <article class="mx-auto w-full max-w-3xl px-4 py-12">
    <nav class="flex items-center gap-1.5 text-xs text-text-3" aria-label="面包屑">
      <NuxtLink to="/" class="hover:text-text-2">首页</NuxtLink>
      <span aria-hidden="true">/</span>
      <NuxtLink to="/blog" class="hover:text-text-2">博客</NuxtLink>
    </nav>

    <header class="mt-3">
      <div class="flex items-center gap-2">
        <span class="font-mono text-[11px] tabular-nums text-text-3">{{ post?.date ?? '' }}</span>
        <UiBadge v-if="post?.tag" tone="neutral">{{ post.tag }}</UiBadge>
      </div>
      <h1 class="mt-2 text-2xl font-semibold tracking-tight text-text">{{ postTitle }}</h1>
      <p class="mt-2 text-sm leading-relaxed text-text-2">{{ postDesc }}</p>
    </header>

    <div class="prose-gh mt-8">
      <ContentRenderer :value="post" />
    </div>

    <div class="mt-10 border-t border-border pt-4">
      <UiButton to="/blog" size="sm" variant="ghost">← 返回博客列表</UiButton>
    </div>
  </article>
</template>