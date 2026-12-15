/**
 * 控制面 API 封装（唯一出口）
 *
 * 约定（docs/CONTRACTS.md 第 4 节）：
 * - 列表响应：{ data: T[], total: n }；对象响应：裸对象
 * - 错误：{ error: { code, message } }，HTTP 状态码同步
 *
 * 统一处理：
 * - `Authorization: Bearer <access token>`（登录态由 useAuthStore 持有）
 * - `X-Request-Id`（每次请求生成，服务端会回填到响应头，便于排障）
 * - 错误体解析成 ApiError（含 status / code / message / requestId）
 * - 401：清空会话并跳转 /login?redirect=...
 */

/** 统一的错误对象 */
export class ApiError extends Error {
  status: number
  code: string
  requestId?: string
  details?: unknown

  constructor(input: { status: number; code: string; message: string; requestId?: string; details?: unknown }) {
    super(input.message)
    this.name = 'ApiError'
    this.status = input.status
    this.code = input.code
    this.requestId = input.requestId
    this.details = input.details
  }
}

/** 列表响应信封 */
export interface ApiList<T> {
  data: T[]
  total: number
}

export interface ApiRequestOptions {
  method?: 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'
  body?: unknown
  query?: Record<string, string | number | boolean | undefined | null>
  headers?: Record<string, string>
  /** 是否附带 Authorization（默认 true） */
  auth?: boolean
  /** 401 时是否自动跳登录（默认 true；登录接口自身应传 false） */
  redirectOn401?: boolean
  /** 透传 fetch 选项（如 signal） */
  fetchOptions?: RequestInit
}

/** 生成请求 id（服务端优先复用入口 request id） */
function newRequestId(): string {
  const cryptoObj = globalThis.crypto as Crypto | undefined
  if (cryptoObj && typeof cryptoObj.randomUUID === 'function') {
    return cryptoObj.randomUUID()
  }
  return `req_${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`
}

export function useApi() {
  const config = useRuntimeConfig()
  const base = String(config.public.apiBase || '/api').replace(/\/+$/, '')

  /**
   * 发起请求并解包
   * @param path 相对路径，如 `/v1/tokens`（不含 apiBase）
   */
  async function request<T>(path: string, options: ApiRequestOptions = {}): Promise<T> {
    const {
      method = 'GET',
      body,
      query,
      headers = {},
      auth = true,
      redirectOn401 = true,
    } = options

    const url = `${base}${path.startsWith('/') ? path : `/${path}`}`
    const requestId = newRequestId()

    const finalHeaders: Record<string, string> = {
      Accept: 'application/json',
      'X-Request-Id': requestId,
      ...headers,
    }
    if (body !== undefined) finalHeaders['Content-Type'] = 'application/json'

    if (auth) {
      // 延迟取 store：避免模块初始化期的循环依赖
      const session = useAuthStore()
      const token = await session.ensureAccessToken()
      if (token) finalHeaders.Authorization = `Bearer ${token}`
    }

    let response: Response
    try {
      response = await $fetch.raw(url, {
        method,
        body: body as Record<string, unknown> | undefined,
        query: query ?? undefined,
        headers: finalHeaders,
        ignoreResponseError: true,
        signal: options.fetchOptions?.signal,
      })
    } catch (cause) {
      // 网络层失败（DNS/断网/超时）
      throw new ApiError({
        status: 0,
        code: 'network_error',
        message: '网络请求失败，请检查连接后重试',
        requestId,
        details: cause,
      })
    }

    const responseRequestId = response.headers.get('x-request-id') ?? requestId
    const raw = response._data as unknown

    if (response.ok) {
      return raw as T
    }

    // ---- 错误体解析：兼容 { error: { code, message } } 与 { code, message } 两种形态
    let code = `http_${response.status}`
    let message = `请求失败（HTTP ${response.status}）`
    if (raw && typeof raw === 'object') {
      const obj = raw as Record<string, unknown>
      const nested = obj.error as Record<string, unknown> | undefined
      if (nested && typeof nested === 'object') {
        if (typeof nested.code === 'string') code = nested.code
        if (typeof nested.message === 'string') message = nested.message
      } else {
        if (typeof obj.code === 'string') code = obj.code
        if (typeof obj.message === 'string') message = obj.message
      }
    }

    if (response.status === 401) {
      code = code === `http_401` ? 'unauthenticated' : code
      const session = useAuthStore()
      session.clear()
      if (redirectOn401 && import.meta.client) {
        const route = useRoute()
        navigateTo({ path: '/login', query: { redirect: route.fullPath } })
      }
    }

    throw new ApiError({
      status: response.status,
      code,
      message,
      requestId: responseRequestId,
      details: raw,
    })
  }

  const get = <T>(path: string, query?: ApiRequestOptions['query'], options: ApiRequestOptions = {}) =>
    request<T>(path, { ...options, method: 'GET', query })

  const post = <T>(path: string, body?: unknown, options: ApiRequestOptions = {}) =>
    request<T>(path, { ...options, method: 'POST', body })

  const patch = <T>(path: string, body?: unknown, options: ApiRequestOptions = {}) =>
    request<T>(path, { ...options, method: 'PATCH', body })

  const del = <T>(path: string, options: ApiRequestOptions = {}) =>
    request<T>(path, { ...options, method: 'DELETE' })

  return { base, request, get, post, patch, del }
}