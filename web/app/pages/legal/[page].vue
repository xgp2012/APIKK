<script setup lang="ts">
/**
 * 法律页（prerender）：/legal/terms | privacy | refund | aup
 * 四篇内容集中在 app/utils/legal.ts，避免散落在模板里
 */
const route = useRoute()
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)

const slug = String(route.params.page ?? '')
const page = findLegalPage(slug)

if (!page) {
  throw createError({ statusCode: 404, statusMessage: '页面不存在', fatal: true })
}

const current = page
const others = LEGAL_SLUGS.filter(item => item !== current.slug)

useSeoMeta({
  title: `${current.title} · GateHub`,
  description: current.summary,
  ogTitle: `${current.title} · GateHub`,
  ogDescription: current.summary,
  ogType: 'article',
  articleModifiedTime: current.updatedAt,
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}/legal/${current.slug}` }],
  script: [
    jsonLdScript(breadcrumbLd([
      { name: '首页', url: `${siteUrl}/` },
      { name: current.title, url: `${siteUrl}/legal/${current.slug}` },
    ])),
  ],
})
</script>

<template>
  <div class="mx-auto w-full max-w-3xl px-4 py-12">
    <nav class="flex items-center gap-1.5 text-xs text-text-3" aria-label="面包屑">
      <NuxtLink to="/" class="hover:text-text-2">首页</NuxtLink>
      <span aria-hidden="true">/</span>
      <span class="text-text-2">{{ current.title }}</span>
    </nav>

    <header class="mt-3">
      <h1 class="text-2xl font-semibold tracking-tight text-text">{{ current.title }}</h1>
      <p class="mt-1.5 text-sm text-text-2">{{ current.summary }}</p>
      <p class="mt-2 text-xs text-text-3">
        最近更新：<span class="font-mono tabular-nums">{{ current.updatedAt }}</span>
      </p>
    </header>

    <div class="mt-8 space-y-7">
      <section v-for="section in current.sections" :key="section.heading">
        <h2 class="text-md font-semibold text-text">{{ section.heading }}</h2>
        <p
          v-for="(paragraph, index) in section.paragraphs ?? []"
          :key="`p-${index}`"
          class="mt-2 text-sm leading-relaxed text-text-2"
        >
          {{ paragraph }}
        </p>
        <ul v-if="section.list?.length" class="mt-2 list-disc space-y-1.5 pl-5">
          <li v-for="line in section.list" :key="line" class="text-sm leading-relaxed text-text-2">
            {{ line }}
          </li>
        </ul>
      </section>
    </div>

    <div class="mt-10 border-t border-border pt-4">
      <p class="text-xs text-text-3">其他条款</p>
      <div class="mt-2 flex flex-wrap gap-2">
        <UiButton v-for="item in others" :key="item" :to="`/legal/${item}`" size="sm" variant="outline">
          {{ LEGAL_PAGES[item].title }}
        </UiButton>
      </div>
    </div>
  </div>
</template>