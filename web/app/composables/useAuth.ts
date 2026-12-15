/**
 * 会话（Pinia store）
 *
 * 安全取向（plan 14.2）：
 * - access token 只存内存，刷新页面即丢弃，减少 XSS 窃取面
 * - refresh token 存 localStorage（浏览器端），仅用于换取新的 access token
 * - 令牌列表页的明文 key 不进入任何持久化存储
 *
 * 接口（internal/httpapi/auth_handlers.go / user_handlers.go）：
 *   POST /auth/register | login | refresh | logout
 *   POST /auth/step-up
 *   GET  /user/me   → { user, group, net }
 *   PATCH /user/me  → 裸 user 对象
 *
 * 后端登录/注册/刷新统一返回 auth.Tokens：
 *   { access_token, refresh_token, token_type, expires_at, user }
 */

import type { ApiUser, MeResponse, StepUpTicketResponse, UserRole } from '~/utils/api-types'

/** 会话用户（与后端 model.User 的 JSON 字段同名） */
export type SessionUser = ApiUser

/** 登录 / 刷新返回体 */
interface TokenPayload {
  access_token?: string
  refresh_token?: string
  token_type?: string
  /** RFC3339，过期绝对时间（后端不下发 expires_in） */
  expires_at?: string
  user?: SessionUser
}

const REFRESH_KEY = 'gh.refresh_token'
/** 无 expires_at 时的兜底有效期（后端默认 AccessTTL 15 分钟） */
const DEFAULT_TTL_SECONDS = 900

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

/** 从响应里挑出令牌与用户；兼容未来可能补齐的 camelCase 字段 */
function pickTokens(payload: TokenPayload | null | undefined) {
  const body: TokenPayload = payload ?? {}
  const access = body.access_token ?? ''
  const refresh = body.refresh_token ?? ''
  let expiresIn = DEFAULT_TTL_SECONDS
  if (body.expires_at) {
    const at = Date.parse(body.expires_at)
    if (Number.isFinite(at)) expiresIn = Math.max(60, Math.round((at - Date.now()) / 1000))
  }
  return { access, refresh, expiresIn, user: body.user }
}

/**
 * 邮箱前缀推导用户名（后端注册必须带 username，规则：字母数字开头，3–64 位，仅字母数字 _ -）
 * 仅在前端未填用户名时使用；冲突时后端返回 409，用户可自行修改。
 */
export function deriveUsername(email: string): string {
  const local = (email.split('@')[0] ?? 'user').replace(/[^\w-]/g, '')
  let name = local.length >= 3 ? local : `${local}user`
  if (!/^[a-z0-9]/i.test(name)) name = `u${name}`
  return name.slice(0, 64)
}

export const useAuthStore = defineStore('auth', () => {
  /** access token：只在内存 */
  const access = ref<string>('')
  /** refresh token：localStorage 持久化（内存镜像） */
  const refresh = ref<string>('')
  /** 当前用户（后端 model.User） */
  const user = ref<SessionUser | null>(null)
  /** 当前生效分组（后端按 settings 解析，可能与 user.group 不同） */
  const group = ref<string>('')
  /** 计费口径：1 元 = micro_per_yuan 微元（后端 /user/me 的 net 下发） */
  const microPerYuan = ref(1_000_000)
  const currency = ref('CNY')
  /** 会话是否已尝试恢复（避免重复请求 /me） */
  const ready = ref(false)
  const loading = ref(false)
  /** access token 到期时间戳（毫秒） */
  const expiresAt = ref(0)

  const isAuthenticated = computed(() => Boolean(access.value) || Boolean(user.value))
  const isAdmin = computed(() => user.value?.role === 'admin' || user.value?.role === 'root')
  const isRoot = computed(() => user.value?.role === 'root')
  /** 可用额度（微元） */
  const balanceMicro = computed(() => Number(user.value?.quota_available ?? 0))
  /** 可用额度（元） */
  const balanceYuan = computed(() => balanceMicro.value / microPerYuan.value)

  /** 写入令牌（access 仅内存，refresh 落 localStorage） */
  function setTokens(input: { access?: string; refresh?: string; expiresIn?: number }) {
    if (input.access) {
      access.value = input.access
      expiresAt.value = Date.now() + (input.expiresIn ?? DEFAULT_TTL_SECONDS) * 1000
    }
    if (input.refresh) {
      refresh.value = input.refresh
      writeRefresh(input.refresh)
    }
  }

  /** 应用用户对象（PATCH /user/me 返回裸 user） */
  function applyUser(next: SessionUser | null | undefined) {
    if (!next) return null
    user.value = next
    if (next.group) group.value = next.group
    return user.value
  }

  /** 清空会话 */
  function clear() {
    access.value = ''
    refresh.value = ''
    expiresAt.value = 0
    user.value = null
    group.value = ''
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
          '/auth/refresh',
          { refresh_token: token },
          { auth: false, redirectOn401: false, retryOn401: false },
        )
        const tokens = pickTokens(payload)
        setTokens(tokens)
        if (tokens.user) applyUser(tokens.user)
        ready.value = true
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
    // 服务端渲染阶段不主动刷新（控制台/后台已关闭 SSR，这里只是兜底）
    if (!import.meta.client && !access.value) return access.value
    if (refresh.value || readRefresh()) {
      return await refreshAccess()
    }
    return access.value
  }

  /**
   * 登录：`account` 可为用户名或邮箱（后端 loginRequest 同时接受 account / username / email）
   */
  async function login(input: { account?: string; email?: string; password: string }) {
    loading.value = true
    try {
      const account = (input.account ?? input.email ?? '').trim()
      const api = useApi()
      const payload = await api.post<TokenPayload>(
        '/auth/login',
        { account, password: input.password },
        { auth: false, redirectOn401: false, retryOn401: false },
      )
      const tokens = pickTokens(payload)
      setTokens(tokens)
      ready.value = true
      if (tokens.user) applyUser(tokens.user)
      // 登录响应一定带 user；没带时补一次 /user/me
      if (!user.value && tokens.access) await fetchMe()
      return user.value
    } finally {
      loading.value = false
    }
  }

  /** 注册（username 缺省时由邮箱前缀推导；邀请码只影响返佣比例） */
  async function register(input: {
    email: string
    password: string
    username?: string
    invite_code?: string
  }) {
    loading.value = true
    try {
      const api = useApi()
      const username = (input.username ?? '').trim() || deriveUsername(input.email)
      const payload = await api.post<TokenPayload>(
        '/auth/register',
        {
          username,
          email: input.email.trim(),
          password: input.password,
          invite_code: input.invite_code?.trim() || '',
        },
        { auth: false, redirectOn401: false, retryOn401: false },
      )
      const tokens = pickTokens(payload)
      setTokens(tokens)
      ready.value = true
      if (tokens.user) applyUser(tokens.user)
      if (!user.value && tokens.access) await fetchMe()
      return user.value
    } finally {
      loading.value = false
    }
  }

  /** 拉取当前用户：GET /user/me → { user, group, net } */
  async function fetchMe() {
    if (!access.value) return null
    const api = useApi()
    const payload = await api.get<MeResponse>('/user/me', undefined, { redirectOn401: false })
    if (payload?.user) applyUser(payload.user)
    if (payload?.group) group.value = payload.group
    if (payload?.net?.micro_per_yuan) microPerYuan.value = payload.net.micro_per_yuan
    if (payload?.net?.currency) currency.value = payload.net.currency
    ready.value = true
    return user.value
  }

  /** 首次进入控制台时恢复会话（仅客户端） */
  async function restore() {
    if (!import.meta.client) return user.value
    if (ready.value) return user.value
    const token = readRefresh()
    ready.value = Boolean(token)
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
      /* /user/me 失败不阻断页面渲染，保留令牌状态（后端恢复后点刷新即可） */
    }
    ready.value = true
    return user.value
  }

  /** 登出：先通知后端撤销 refresh，再清理本地（后端不可达也允许本地登出） */
  async function logout() {
    const api = useApi()
    const token = refresh.value || readRefresh() || ''
    try {
      await api.post(
        '/auth/logout',
        { refresh_token: token },
        { auth: false, redirectOn401: false, retryOn401: false },
      )
    } catch {
      /* 忽略：本地状态必须清掉 */
    }
    clear()
  }

  /** 签发 step-up 票据（敏感操作前置；已绑定 TOTP 时必须带 6 位动态码） */
  async function issueStepUp(totpCode = ''): Promise<string> {
    const api = useApi()
    const payload = await api.post<StepUpTicketResponse>('/auth/step-up', { totp_code: totpCode })
    return payload.ticket
  }

  return {
    access,
    refresh,
    user,
    group,
    microPerYuan,
    currency,
    ready,
    loading,
    expiresAt,
    isAuthenticated,
    isAdmin,
    isRoot,
    balanceMicro,
    balanceYuan,
    setTokens,
    applyUser,
    clear,
    refreshAccess,
    ensureAccessToken,
    login,
    register,
    fetchMe,
    restore,
    logout,
    issueStepUp,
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

/** 角色中文名（页面展示用） */
export function roleLabel(role?: UserRole | string | null): string {
  switch (role) {
    case 'root':
      return '超级管理员'
    case 'admin':
      return '管理员'
    case 'user':
      return '普通用户'
    default:
      return '未知角色'
  }
}