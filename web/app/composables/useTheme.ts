/**
 * 深浅色主题（SSR 安全）
 *
 * 数据源：cookie `gh-theme`，取值 `light | dark | system`
 * - SSR：从 cookie 读出，直接算出 html class → 首屏无闪烁（plan 11.2）
 * - CSR：客户端插件 `plugins/theme.client.ts` 负责系统偏好监听与 class 同步
 */
export type ThemeMode = 'light' | 'dark' | 'system'

const THEME_COOKIE = 'gh-theme'

/** 模块级状态：同一请求 / 同一会话内共享，避免重复读取 cookie */
const mode = ref<ThemeMode>('system')
const systemDark = ref(false)
let installed = false

/** 根据 mode 与系统偏好解析出最终是否为深色 */
function resolveDark(current: ThemeMode, prefersDark: boolean): boolean {
  if (current === 'dark') return true
  if (current === 'light') return false
  return prefersDark
}

export function useTheme() {
  const cookie = useCookie<ThemeMode>(THEME_COOKIE, {
    default: () => 'system',
    maxAge: 60 * 60 * 24 * 365,
    sameSite: 'lax',
    path: '/',
  })

  if (!installed) {
    installed = true
    mode.value = (cookie.value as ThemeMode) || 'system'
    // 服务端无法读取系统偏好，默认浅色；客户端由插件修正
    if (import.meta.client) {
      systemDark.value = window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false
    }
  }

  const isDark = computed(() => resolveDark(mode.value, systemDark.value))
  const htmlClass = computed(() => (isDark.value ? 'dark' : ''))

  /** 设置模式并持久化到 cookie */
  function setMode(next: ThemeMode) {
    mode.value = next
    cookie.value = next
    if (import.meta.client) {
      document.documentElement.classList.toggle('dark', resolveDark(next, systemDark.value))
      document.documentElement.style.colorScheme = resolveDark(next, systemDark.value)
        ? 'dark'
        : 'light'
    }
  }

  /** 在浅色 / 深色之间直接切换（跳过 system） */
  function toggle() {
    setMode(isDark.value ? 'light' : 'dark')
  }

  /** 供客户端插件调用的系统偏好同步 */
  function syncSystem(prefersDark: boolean) {
    systemDark.value = prefersDark
    if (import.meta.client && mode.value === 'system') {
      document.documentElement.classList.toggle('dark', prefersDark)
    }
  }

  return { mode, isDark, htmlClass, setMode, toggle, syncSystem }
}