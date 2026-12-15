/**
 * 会话（Pinia store）
 *
 * 安全取向（plan 14.2）：
 * - access token 只存内存，刷新页面即丢弃，减少 XSS 窃取面
 * - refresh token 存 localStorage（浏览器端），仅用于换取新的 access token
 * - 令牌列表页的明文 key 不进入任何持久化存储
 *
 * 接口（docs/CONTRACTS.md 第 4 节）：
 *   POST /v1/auth/register | login | refresh | logout
 *   GET  /v1/user/me
 */

export type UserRole = 'user' | 'admin' | 'root'

export interface SessionUser {
  id: number | string
  email: string
  username?: string
  group?: string
  role?: UserRole
  balance?: number
  /** 微元 */
  balance_micro?: number
  created_at?: string
  [key: string]: unknown
}

/** 兼容后端可能返回的 snake_case / camelCase 两种字段命名 */
interface TokenPayload {
  access_token?: string
  accessToken?: string
  refresh_token?: string
  refreshToken?: string
  expires_in?: number
  expiresIn?: number
  user?: SessionUser
  data?: TokenPayload
}

const REFRESH_KEY = 'gh.refresh_token'

function readRefresh(): string | null {
  if (!import.meta.client) return null
  try {
    return window.localStorage.getItem(REFRESH_KEY)
  } catch {
    return null
  }
}

function writeRefresh(value: string | null) {
  if (!import.meta.client) return
  try {
    if (value) window.localStorage.setItem(REFRESH_KEY, value)
    else window.localStorage.removeItem(REFRESH_KEY)
  } catch {
    /* localStorage 不可用（隐私模式）时静默降级为仅内存会话 */
  }
}

function pickTokens(payload: TokenPayload | null | undefined) {
  const body: TokenPayload = payload?.data ?? payload ?? {}
  return {
    access: body.access_token ?? body.accessToken ?? '',
    refresh: body.refresh_token ?? body.refreshToken ?? '',
    expiresIn: body.expires_in ?? body.expiresIn ?? 900,
    user: body.user,
  }
}

export const useAuthStore = defineStore('auth', () => {
  /** access token：只在内存 */
  const access = ref<string>('')
  /** refresh token：localStorage 持久化（内存镜像） */
  const refresh = ref<string>('')
  /** 当前用户 */
  const user = ref<SessionUser | null>(null)
  /** 会话是否已尝试恢复（避免重复请求 /me） */
  const ready = ref(false)
  const loading = ref(false)
  /** access token 到期时间戳（毫秒） */
  const expiresAt = ref(0)

  const isAuthenticated = computed(() => Boolean(access.value))
  const isAdmin = computed(() => user.value?.role === 'admin' || user.value?.role === 'root')
  const isRoot = computed(() => user.value?.role === 'root')

  /** 写入令牌（access 仅内存，refresh 落 localStorage） */
  function setTokens(input: { access?: string; refresh?: string; expiresIn?: number }) {
    if (input.access) {
      access.value = input.access
      expiresAt.value = Date.now() + (input.expiresIn ?? 900) * 1000
    }
    if (input.refresh) {
      refresh.value = input.refresh
      writeRefresh(input.refresh)
    }
  }

  /** 清空会话 */
  function clear() {
    access.value = ''
    refresh.value = ''
    expiresAt.value = 0
    user.value = null
    ready.value = true
    writeRefresh(null)
  }

  let refreshing: Promise<string> | null = null

  /** 用 refresh token 换新的 access token（单飞，避免并发刷新） */
  async function refreshAccess(): Promise<string> {
    if (refreshing) return refreshing
    const token = refresh.value || readRefresh()
    if (!token) {
      clear()
      return ''
    }
    const api = useApi()
    refreshing = (async () => {
      try {
        const payload = await api.post<TokenPayload>(
          '/v1/auth/refresh',
          { refresh_token: token },
          { auth: false, redirectOn401: false },
        )
        const tokens = pickTokens(payload)
        setTokens(tokens)
        if (tokens.user) user.value = tokens.user
        return tokens.access
      } catch {
        clear()
        return ''
      } finally {
        refreshing = null
      }
    })()
    return refreshing
  }

  /** 取可用 access token：缺失或即将过期则刷新 */
  async function ensureAccessToken(): Promise<string> {
    if (access.value && Date.now() < expiresAt.value - 30_000) return access.value
    if (!import.meta.client && !access.value) return access.value
    if (refresh.value || readRefresh()) {
      return await refreshAccess()
    }
    return access.value
  }

  /** 登录 */
  async function login(input: { email: string; password: string; invite_code?: string }) {
    loading.value = true
    try {
      const api = useApi()
      const payload = await api.post<TokenPayload>('/v1/auth/login', input, {
        auth: false,
        redirectOn401: false,
      })
      const tokens = pickTokens(payload)
      setTokens(tokens)
      if (tokens.user) user.value = tokens.user
      ready.value = true
      if (!user.value) await fetchMe()
      return user.value
    } finally {
      loading.value = false
    }
  }

  /** 注册（含邀请码） */
  async function register(input: { email: string; password: string; invite_code?: string }) {
    loading.value = true
    try {
      const api = useApi()
      const payload = await api.post<TokenPayload>('/v1/auth/register', input, {
        auth: false,
        redirectOn401: false,
      })
      const tokens = pickTokens(payload)
      setTokens(tokens)
      if (tokens.user) user.value = tokens.user
      ready.value = true
      if (!user.value && tokens.access) await fetchMe()
      return user.value
    } finally {
      loading.value = false
    }
  }

  /** 拉取当前用户 */
  async function fetchMe() {
    if (!access.value) return null
    const api = useApi()
    const payload = await api.get<SessionUser | { data: SessionUser }>('/v1/user/me')
    const data = (payload as { data?: SessionUser }).data ?? (payload as SessionUser)
    user.value = data
    ready.value = true
    return data
  }

  /** 首次进入控制台时恢复会话 */
  async function restore() {
    if (ready.value) return user.value
    const token = readRefresh()
    if (!token) {
      ready.value = true
      return null
    }
    refresh.value = token
    const next = await ensureAccessToken()
    if (!next) {
      ready.value = true
      return null
    }
    try {
      await fetchMe()
    } catch {
      /* /me 失败不阻断，保留令牌状态 */
    }
    ready.value = true
    return user.value
  }

  /** 登出：先通知后端撤销 refresh，再清理本地 */
  async function logout() {
    const api = useApi()
    try {
      await api.post('/v1/auth/logout', { refresh_token: refresh.value || readRefresh() })
    } catch {
      /* 后端不可达也允许本地登出 */
    }
    clear()
  }

  return {
    access,
    refresh,
    user,
    ready,
    loading,
    expiresAt,
    isAuthenticated,
    isAdmin,
    isRoot,
    setTokens,
    clear,
    refreshAccess,
    ensureAccessToken,
    login,
    register,
    fetchMe,
    restore,
    logout,
  }
})

/**
 * 便捷包装：页面里 `const auth = useAuth(); auth.user / auth.login(...)`
 *
 * 直接返回 store 本体（不要解构：解构会丢掉响应式代理），
 * 因此与 `useAuthStore()` 完全等价，二者共享同一状态。
 */
export function useAuth() {
  return useAuthStore()
}