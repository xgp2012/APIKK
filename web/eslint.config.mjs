import { createConfigForNuxt } from '@nuxt/eslint-config/flat'

/**
 * ESLint 扁平配置（Nuxt 预设）
 * 目的：只保留“能自动发现真问题”的规则，不做风格噪音。
 */
export default createConfigForNuxt({
  features: {
    stylistic: false,
    formatters: false,
    tooling: true,
  },
}).append({
  rules: {
    'vue/multi-word-component-names': 'off',
    '@typescript-eslint/no-explicit-any': 'warn',
  },
  ignores: ['.nuxt/**', '.output/**', 'dist/**', 'node_modules/**', 'content/**'],
})