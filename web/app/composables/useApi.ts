/**
 * 控制面 API 客户端（前端唯一出口）
 *
 * 基址：`runtimeConfig.public.apiBase`（默认 `/api/v1`，可用 NUXT_PUBLIC_API_BASE 覆盖）
 * 路径：传相对路径，如 `/tokens`、`/admin/stats`（不要带 `/api` 或 `/v1` 前缀）
 *
 * 统一约定（docs/CONTRACTS.md 第 4 节 / internal/httpapi/http.go）：
 * - 列表响应：`{ data: T[], total: n }`；对象响应：裸对象
 * - 错误响应：`{ error: { code, message, param } }`，HTTP 状态码同步
 *
 * 统一处理：
 * - `Authorization: Bearer <access token>`（登录态由 useAuthStore 持有）
 * - `X-Request-Id`：每次请求生成，服务端回填到响应头，便于排障
 * - 401：先用 refresh token 换一次新的 access token（单飞），成功则**重放本次请求一次**；
 *   仍失败 → 清空会话并跳转 `/login?redirect=...`
 * - 错误统一抛 `ApiError`（含 status / code / message / param / requestId）
 * - 网络不可达（后端未启动、断网）统一抛 `status: 0 / code: 'network_error'`，
 *   页面据此展示「骨架 + 中文占位提示」，不伪造数据
 */

import type { ApiListResponse } from '~/utils/api-types'

/** 统一的错误对象：页面只需读 code / message / status */
export class ApiError extends Error {
  status: number
  code: string
  param?: string
  requestId?: string
  details?: unknown

  constructor(input: {
    status: number
    code: string
    message: string
    param?: string
    requestId?: string
    details?: unknown
  }) {
    super(input.message)
    this.name = 'ApiError'
    this.status = input.status
    this.code = input.code
    this.param = input.param
    this.requestId = input.requestId
    this.details = input.details
  }

  /** 是否为「后端未提供该接口 / 服务未装配」——页面可据此降级为骨架占位 */
  get isUnimplemented(): boolean {
    return this.status === 404 || this.status === 501 || this.code === 'service_unavailable'
  }
}

/** 列表响应信封（re-export，页面可直接从 useApi 导入） */
export type ApiList<T> = ApiListResponse<T>

export interface ApiRequestOptions {
  method?: 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'
  body?: unknown
  query?: Record<string, string | number | boolean | undefined | null>
  headers?: Record<string, string>
  /**
   * 请求体的媒体类型。默认 `application/json`；上传二进制（如站点素材的
   * 原始图片字节）时传 `image/png` 之类，此时 body 应为 Blob/ArrayBuffer。
   */
  contentType?: string
  /** 是否附带 Authorization（默认 true；登录 / 刷新 / 注册等公开接口传 false） */
  auth?: boolean
  /** 401 时是否自动跳登录（默认 true；登录接口自身应传 false） */
  redirectOn401?: boolean
  /** 401 时是否尝试刷新令牌并重放（默认 true；`/auth/*` 路径内部强制关闭） */
  retryOn401?: boolean
  /** 透传 fetch 选项（如 signal） */
  fetchOptions?: RequestInit
}

/** 生成请求 id（32 位内、符合后端 validRequestID 规则：8–64 位字母数字） */
function newRequestId(): string {
  const cryptoObj = globalThis.crypto as Crypto | undefined
  if (cryptoObj && typeof cryptoObj.randomUUID === 'function') {
    return cryptoObj.randomUUID().replace(/-/g, '').slice(0, 26)
  }
  return `req${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`.slice(0, 26)
}

/** 拼接 base 与 path，避免出现 `//` */
function joinUrl(base: string, path: string): string {
  const suffix = path.startsWith('/') ? path : `/${path}`
  return `${base}${suffix}`
}

/** 过滤 query 里的 undefined / null（避免拼出 `?model=undefined`） */
function cleanQuery(query: ApiRequestOptions['query']): Record<string, string | number | boolean> | undefined {
  if (!query) return undefined
  const out: Record<string, string | number | boolean> = {}
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined || value === null || value === '') continue
    out[key] = value
  }
  return Object.keys(out).length ? out : undefined
}

/** 401 后跳登录（整页跳转，确保内存态彻底重置；服务端不执行） */
function redirectToLogin() {
  if (!import.meta.client) return
  const current = `${window.location.pathname}${window.location.search}`
  const target = current.startsWith('/login') ? '/login' : `/login?redirect=${encodeURIComponent(current)}`
  if (window.location.pathname !== '/login') window.location.assign(target)
}

export function useApi() {
  const config = useRuntimeConfig()
  // 允许配置成绝对地址（独立 API 域名）；默认同域 /api/v1
  const base = String(config.public.apiBase || '/api/v1').replace(/\/+$/, '')

  /** 发起请求并解包；失败抛 ApiError */
  async function request<T>(path: string, options: ApiRequestOptions = {}): Promise<T> {
    const {
      method = 'GET',
      body,
      query,
      headers = {},
      contentType,
      auth = true,
      redirectOn401 = true,
      retryOn401 = true,
    } = options

    const url = joinUrl(base, path)
    const requestId = newRequestId()
    const isAuthEndpoint = path.startsWith('/auth/')

    /** 真正发出一次请求（拿到原始 Response，便于自行判定 401） */
    async function send(token: string): Promise<Response> {
      const finalHeaders: Record<string, string> = {
        Accept: 'application/json',
        'X-Request-Id': requestId,
        ...headers,
      }
      if (body !== undefined) finalHeaders['Content-Type'] = contentType ?? 'application/json'
      if (token) finalHeaders.Authorization = `Bearer ${token}`

      try {
        return await $fetch.raw(url, {
          method,
          body: body as never,
          query: cleanQuery(query),
          headers: finalHeaders,
          ignoreResponseError: true,
          signal: options.fetchOptions?.signal,
        })
      } catch (cause) {
        // 网络层失败（后端未启动 / DNS / 断网 / 超时）
        throw new ApiError({
          status: 0,
          code: 'network_error',
          message: '网络请求失败：后端接口不可达，请确认网关已启动或稍后重试',
          requestId,
          details: cause,
        })
      }
    }

    let token = ''
    if (auth) {
      // 延迟取 store：避免模块初始化期的循环依赖；缺 token 时不阻断公开请求
      const session = useAuthStore()
      token = await session.ensureAccessToken()
    }

    let response = await send(token)

    // ---- 401：刷新一次并重放（/auth/* 自身不重放，防止死循环）
    if (response.status === 401 && auth && retryOn401 && !isAuthEndpoint) {
      const session = useAuthStore()
      const next = await session.refreshAccess()
      if (next) response = await send(next)
    }

    const responseRequestId = response.headers.get('x-request-id') ?? requestId
    // ofetch 把解析后的 body 挂在 `_data`（FetchResponse），类型上是 Response 扩展
    const raw = (response as unknown as { _data?: unknown })._data

    if (response.ok) return raw as T

    // ---- 错误体解析：兼容 { error: { code, message, param } } 与 { code, message }
    let code = `http_${response.status}`
    let message = `请求失败（HTTP ${response.status}）`
    let param: string | undefined
    if (raw && typeof raw === 'object') {
      const obj = raw as Record<string, unknown>
      const nested = obj.error as Record<string, unknown> | undefined
      const detail = nested && typeof nested === 'object' ? nested : obj
      if (typeof detail.code === 'string') code = detail.code
      if (typeof detail.message === 'string') message = detail.message
      if (typeof detail.param === 'string') param = detail.param
    }

    if (response.status === 401) {
      code = code === `http_401` ? 'unauthenticated' : code
      const session = useAuthStore()
      session.clear()
      if (redirectOn401) redirectToLogin()
    }

    throw new ApiError({
      status: response.status,
      code,
      message,
      param,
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

  const put = <T>(path: string, body?: unknown, options: ApiRequestOptions = {}) =>
    request<T>(path, { ...options, method: 'PUT', body })

  const del = <T = void>(path: string, options: ApiRequestOptions = {}) =>
    request<T>(path, { ...options, method: 'DELETE' })

  /** `$api` 便捷形态：`const { $api } = useApi(); $api.get('/tokens')` */
  const $api = { get, post, patch, put, del, request }

  return { base, request, get, post, patch, put, del, $api }
}

export type ApiClient = ReturnType<typeof useApi>
export type { ApiRequestOptions as ApiOptions }