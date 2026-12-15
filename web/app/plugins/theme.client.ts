/**
 * 主题插件（仅客户端）
 *
 * 职责：
 * 1) 水合后按 cookie/系统偏好修正 html class（SSR 已注入，此处只做兜底）
 * 2) 监听系统深浅色变化（mode = system 时跟随）
 *
 * 注意：不在这里注入 class，避免与水合结果冲突；SSR 注入在 app.vue 的 useHead 完成。
 */
export default defineNuxtPlugin(() => {
  const { mode, isDark, syncSystem } = useTheme()

  const mql = window.matchMedia?.('(prefers-color-scheme: dark)')

  // 首帧兜底：以 cookie 为准，不做闪烁修正
  document.documentElement.classList.toggle('dark', isDark.value)
  document.documentElement.style.colorScheme = isDark.value ? 'dark' : 'light'

  if (mql) {
    const handler = (event: MediaQueryListEvent) => {
      syncSystem(event.matches)
      if (mode.value === 'system') {
        document.documentElement.classList.toggle('dark', event.matches)
        document.documentElement.style.colorScheme = event.matches ? 'dark' : 'light'
      }
    }
    // 兼容老版 Safari
    if (typeof mql.addEventListener === 'function') {
      mql.addEventListener('change', handler)
    } else if (typeof mql.addListener === 'function') {
      mql.addListener(handler)
    }
  }
})