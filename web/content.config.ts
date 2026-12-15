import { defineCollection, defineContentConfig, z } from '@nuxt/content'

/**
 * 内容集合定义（@nuxt/content v3）
 * - docs：/docs/**（quickstart / sdk / errors / billing）
 * - blog：/blog/**（内容营销）
 */
export default defineContentConfig({
  collections: {
    docs: defineCollection({
      type: 'page',
      source: 'docs/**/*.md',
      schema: z.object({
        title: z.string(),
        description: z.string().optional(),
        order: z.number().optional(),
      }),
    }),
    blog: defineCollection({
      type: 'page',
      source: 'blog/**/*.md',
      schema: z.object({
        title: z.string(),
        description: z.string().optional(),
        date: z.string().optional(),
        tag: z.string().optional(),
      }),
    }),
  },
})