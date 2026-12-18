/**
 * 控制面响应类型（与 Go 侧 `internal/model` + `internal/httpapi/*.go` 的真实 JSON 字段一一对应）
 *
 * 命名口径：一律使用后端 snake_case 字段名，不做 camelCase 适配层，
 * 避免「前端字段漂移」导致页面静默显示 0 值。
 * 来源：
 *   internal/model/{user,token,usage,billing,channel}.go
 *   internal/httpapi/{user,token,usage,order,affiliate,admin}_handlers.go
 */

/* ------------------------------------------------------------------ *
 * 会话
 * ------------------------------------------------------------------ */

export type UserRole = 'user' | 'admin' | 'root'

/** 用户状态（model.UserStatus*） */
export const USER_STATUS_ACTIVE = 1
export const USER_STATUS_BANNED = 2
export const USER_STATUS_OVERDUE = 3

/** 用户（GET /user/me 的 user 字段、/admin/users 列表行） */
export interface ApiUser {
  /** UUID（url 里用的就是它） */
  id: string
  username: string
  email: string | null
  role: UserRole
  group: string
  status: number
  /** 可用额度（微元） */
  quota_available: number
  /** 已消耗额度（微元） */
  quota_consumed: number
  invite_code: string
  /** 自购返佣比例（基点，800 = 8%） */
  aff_ratio: number
  aff_code_used: boolean
  last_login_at: string | null
  last_login_ip: string
  created_at: string
  updated_at: string
}

/** GET /admin/users/{id}（用户详情：资料 + 令牌 + 最近订单） */
export interface AdminUserDetailResponse {
  user: ApiUser
  tokens: ApiToken[]
  recent_orders: ApiOrder[]
  orders_total: number
}

/** GET /user/me */
export interface MeResponse {
  user: ApiUser
  group: string
  net: {
    micro_per_yuan: number
    currency: string
  }
}

/* ------------------------------------------------------------------ *
 * 令牌
 * ------------------------------------------------------------------ */

/** 令牌状态（model.TokenStatus*） */
export const TOKEN_STATUS_ACTIVE = 1
export const TOKEN_STATUS_DISABLED = 2
export const TOKEN_STATUS_EXPIRED = 3
export const TOKEN_STATUS_EXHAUST = 4

/** 令牌（GET /tokens 列表行） */
export interface ApiToken {
  id: string
  name: string
  key_prefix: string
  group: string | null
  status: number
  /** -1 表示无限 */
  quota_limit: number
  quota_used: number
  rate_limit_qps: number
  expires_at: string | null
  allowed_models: string[] | null
  allowed_ips: string[] | null
  created_at: string
  accessed_at: string | null
}

/** POST /tokens 与 POST /tokens/{id}/rotate 的明文只出现一次 */
export interface TokenCreatedResponse {
  token: ApiToken
  key: string
  key_notice: string
}

export interface TokenRotatedResponse {
  id: string
  key: string
  key_notice: string
}

/* ------------------------------------------------------------------ *
 * 用量
 * ------------------------------------------------------------------ */

/** 用量汇总（model.UsageSummary） */
export interface UsageSummary {
  requests: number
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
  cost_micro: number
  errors: number
}

/** 用量明细（model.UsageLog） */
export interface UsageLog {
  request_id: string
  user_id: number
  token_id: number
  channel_id: number
  model_slug: string
  group: string
  is_stream: boolean
  prompt_tokens: number
  completion_tokens: number
  cache_read_tokens: number
  total_tokens: number
  cost_micro: number
  upstream_cost_micro: number
  ratio_applied: number
  usage_estimated: boolean
  status_code: number
  error_code: string
  latency_ms: number
  ttft_ms: number
  upstream_ms: number
  client_ip: string
  created_at: string
}

/** GET /usage/summary */
export interface UsageSummaryResponse {
  summary: UsageSummary
  from: string | null
  to: string | null
  micro_per_yuan: number
  cost_yuan: string
}

/* ------------------------------------------------------------------ *
 * 仪表盘
 * ------------------------------------------------------------------ */

/** GET /user/dashboard */
export interface DashboardResponse {
  user: ApiUser
  group: string
  balance_micro: number
  consumed_micro: number
  balance_yuan: string
  today: UsageSummary
  today_from: string
  /** 最近 7 天按小时聚合（升序，无时间戳字段，索引即时间序） */
  hourly: UsageSummary[] | null
  recent_orders: ApiOrder[] | null
  orders_total: number
  micro_per_yuan: number
  server_time_utc: string
}

/* ------------------------------------------------------------------ *
 * 订单 / 卡密
 * ------------------------------------------------------------------ */

export type OrderStatus = 'created' | 'pending' | 'paid' | 'closed' | 'refunded' | 'failed'

/** 订单（model.Order） */
export interface ApiOrder {
  order_no: string
  /** 下单用户 ID（后端 model.Order 已返回 user_id） */
  user_id?: number
  kind: string
  amount_micro: number
  credit_micro: number
  pay_method: string
  provider: string
  provider_trade_no: string | null
  status: OrderStatus | string
  client_ip: string
  paid_at: string | null
  closed_at: string | null
  remark: string | null
  created_at: string
  updated_at: string
}

/** 对公转账说明（settings pay:manual 覆盖） */
export interface ManualInstructions {
  bank_name: string
  account_name: string
  account_no: string
  remark: string
}

/** POST /orders */
export interface CreateOrderResponse {
  order: ApiOrder
  provider: string
  pay_url: string
  credit_micro: number
  credit_yuan: string
  bonus: {
    first_charge_micro: number
    tier_micro: number
    is_first_charge: boolean
  }
  /** 易支付未开启时返回人工转账说明 */
  manual_instructions?: ManualInstructions
}

/** POST /redemptions/redeem */
export interface RedeemResponse {
  code_prefix: string
  batch_no: string
  credit_micro: number
  credit_yuan: string
  balance_micro: number
  balance_yuan: string
}

/* ------------------------------------------------------------------ *
 * 分销
 * ------------------------------------------------------------------ */

/** GET /affiliate/summary */
export interface AffiliateSummary {
  invite_code: string
  invitees: number
  settled_micro: number
  pending_micro: number
  withdraw_occupied_micro: number
  withdrawable_micro: number
  settled_yuan: string
  pending_yuan: string
  withdrawable_yuan: string
  min_withdraw_micro: number
  level1_ratio: number
  level2_ratio: number
  cooling_days: number
}

/** 佣金（model.Commission，注意：后端不回显来源用户） */
export interface ApiCommission {
  level: number
  amount_micro: number
  state: string
  settled_at: string | null
  created_at: string
}

/** 提现（model.Withdrawal） */
export interface ApiWithdrawal {
  amount_micro: number
  method: string
  account_info: string
  status: string
  reviewed_at: string | null
  created_at: string
}

/* ------------------------------------------------------------------ *
 * TOTP（两步验证）
 * ------------------------------------------------------------------ */

export interface TotpStatusResponse {
  enabled: boolean
}

export interface TotpSetupResponse {
  secret: string
  provisioning_url: string
  qr_text: string
  issuer: string
  account: string
  algorithm: string
  digits: number
  period: number
}

/* ------------------------------------------------------------------ *
 * 管理后台
 * ------------------------------------------------------------------ */

/** 渠道（model.Channel，注意：id 字段后端不回显，只能用 name 定位） */
export interface ApiChannel {
  name: string
  type: string
  base_url: string
  key_version: number
  groups: string[] | null
  priority: number
  weight: number
  /** 1 启用 / 2 手动禁用 / 3 自动熔断 */
  status: number
  max_conns: number
  timeout_ms: number
  proxy_url: string | null
  balance_cents: number | null
  last_tested_at: string | null
  last_error: string | null
  created_at: string
}

export const CHANNEL_STATUS_ENABLED = 1
export const CHANNEL_STATUS_DISABLED = 2
export const CHANNEL_STATUS_CIRCUITED = 3

/** GET /admin/channels/{id} */
export interface ChannelDetailResponse {
  channel: ApiChannel
  api_key_masked: string
  abilities: ChannelAbility[]
}

export interface ChannelAbility {
  channel_id: number
  model_name: string
  enabled: boolean
}

/** POST /admin/channels */
export interface ChannelCreatedResponse {
  channel: ApiChannel
  api_key_masked: string
}

/** POST /admin/channels/{id}/test（失败时同样返回 200，需读 ok 字段） */
export interface ChannelTestResponse {
  ok: boolean
  latency_ms: number
  tested_at: string
  error?: string
}

/** 模型目录（model.ModelInfo） */
export interface ApiModelInfo {
  slug: string
  display_name: string
  provider: string
  modality: string
  context_len: number | null
  max_output: number | null
  description: string | null
  features: string[] | null
  is_public: boolean
  seo_title: string | null
  seo_desc: string | null
  sort_order: number
  created_at: string
}

export interface PricingTier {
  from_tokens: number
  price_input: number
  price_output: number
}

/** 定价（model.ModelPricing，注意：id 字段后端不回显） */
export interface ApiPricing {
  model_slug: string
  /** 后端字段名是 group（不是 group_name） */
  group: string
  mode: string
  price_input: number
  price_output: number
  price_cache_read: number
  price_cache_write: number
  price_reasoning: number
  price_per_call: number
  tiers: PricingTier[] | null
  effective_from: string
}

/**
 * 渠道模型显式价（渠道 × 模型 × 单一分组）。
 * 命中时最终扣费 = 这里的单价，**不乘** group / model / time 倍率；
 * 未命中回落全局定价 × 倍率。
 */
export interface ApiChannelPrice {
  id: number
  channel_id: number
  model_slug: string
  group: string
  mode: string
  price_input: number
  price_output: number
  price_cache_read: number
  price_cache_write: number
  price_reasoning: number
  price_per_call: number
  tiers: PricingTier[] | null
  effective_from: string
}

/** GET /admin/stats */
export interface AdminStatsResponse {
  today_usage: UsageSummary
  today_revenue_micro: number
  today_revenue_yuan: string
  users_total: number
  orders_total: number
  orders_paid: number
  channels: number
  withdrawals_pending: number
  invoices_pending: number
  usage_logs: number
  schema_version: number
  instance_id: string
  server_time_utc: string
}

/** GET /admin/settings（值为 JSON 文本，敏感键已脱敏为 ******） */
export interface AdminSettingsResponse {
  settings: Record<string, string>
  note: string
}

/** PATCH /admin/settings */
export interface SettingsPatchResponse {
  updated: number
  keys: string[]
}

/** POST /admin/orders/{no}/credit|refund */
export interface OrderSettleResponse {
  order: ApiOrder
  balance_micro: number
}

/** POST /auth/step-up */
export interface StepUpTicketResponse {
  ticket: string
  expires_in: number
  header: string
}

/* ------------------------------------------------------------------ *
 * 运营后台（提现 / 发票 / 卡密 / 审计）
 * 说明：以上列表接口的 model 现已返回数字 id 与 user_id（json 标签为 id/user_id），
 *      因此写操作可直接用 id 定位，无需占位说明。
 * ------------------------------------------------------------------ */

/** 提现（管理端列表：id / user_id 均返回） */
export interface AdminWithdrawal {
  id: number
  user_id: number
  amount_micro: number
  method: string
  account_info: string
  status: string
  reviewed_at: string | null
  created_at: string
}

/** 发票（管理端列表：id / user_id 均返回） */
export interface AdminInvoice {
  id: number
  user_id: number
  order_ids: string[]
  title_type: string
  title: string
  tax_no: string | null
  amount_micro: number
  email: string
  status: string
  file_url: string | null
  created_at: string
}

/** 卡密明细（管理端列表：id 返回） */
export interface AdminRedemption {
  id: number
  code_prefix: string
  batch_no: string
  credit_micro: number
  status: string
  used_at: string | null
  expires_at: string | null
  created_at: string
}

/** 卡密批次聚合行（GET /admin/redemptions/batch） */
export interface AdminRedemptionBatch {
  batch_no: string
  total: number
  unused: number
  used: number
  disabled: number
  credit_micro: number
  credit_yuan: string
  expires_at?: string | null
  created_at: string
}

/** GET /admin/redemptions/batch 响应（非分页，truncated 表示扫描上限截断） */
export interface AdminRedemptionBatchResponse {
  data: AdminRedemptionBatch[]
  total: number
  truncated: boolean
}

/** POST /admin/redemptions/batch 响应（codes 为一次性明文） */
export interface RedemptionBatchCreatedResponse {
  batch_no: string
  count: number
  credit_micro: number
  credit_yuan: string
  codes: string[]
  codes_notice: string
}

/** 审计日志（无 user_agent；actor_id 为 null 表示系统任务） */
export interface AdminAuditLog {
  id: number
  actor_id: number | null
  action: string
  target: string
  ip: string
  detail: string
  created_at: string
}

/** GET /admin/audit-logs 响应；filtered=false 表示后端未生效筛选 */
export interface AdminAuditLogsResponse {
  data: AdminAuditLog[]
  total: number
  page: number
  page_size: number
  filtered: boolean
}

/* ------------------------------------------------------------------ *
 * 站点自定义素材（Logo / Favicon / OG）
 * ------------------------------------------------------------------ */

/** 素材元数据（后端不回传字节，只回可长缓存的版本化地址） */
export interface AdminSiteAsset {
  kind: 'logo' | 'favicon' | 'og'
  content_type: string
  sha256: string
  size: number
  updated_at: string
  /** 形如 /api/v1/site/assets/logo?v=<sha256 前 12 位> */
  url: string
}

/** GET /admin/site/assets */
export interface AdminSiteAssetsResponse {
  data: AdminSiteAsset[]
  /** 单文件字节上限（后端定义，前端只用于提示与预校验） */
  max_bytes: number
  kinds: Array<'logo' | 'favicon' | 'og'>
}

/* ------------------------------------------------------------------ *
 * 列表信封
 * ------------------------------------------------------------------ */

/** 后端 writeList 统一输出 {"data": [...], "total": n} */
export interface ApiListResponse<T> {
  data: T[]
  total: number
}