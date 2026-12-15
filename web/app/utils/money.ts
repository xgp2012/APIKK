/**
 * 金额 / 数量换算工具（与后端「微元」口径一致）
 *
 * 后端口径：1 元 = 1,000,000 微元；所有金额字段（*_micro）都是微元整数，
 * 下单 / 提现 / 补单入参则接受「元」文本（后端 yuanAmount 兼容数字与字符串）。
 * 这里统一做「微元 → 元展示」与「元输入 → 文本」的转换，避免浮点误差。
 */

export const MICRO_PER_YUAN = 1_000_000

/** 微元 → 元的数值（仅用于展示） */
export function microToYuan(micro?: number | null): number {
  const n = Number(micro ?? 0)
  return Number.isFinite(n) ? n / MICRO_PER_YUAN : 0
}

/** 微元 → 元文本（固定两位小数，用于表格金额列） */
export function formatMicro(micro?: number | null, digits = 2): string {
  return microToYuan(micro).toFixed(digits)
}

/** 元 → 元文本（后端返回的 xxx_yuan 已是字符串，这里统一格式） */
export function formatYuanText(yuan?: string | number | null, digits = 2): string {
  const n = Number(yuan ?? 0)
  return Number.isFinite(n) ? n.toFixed(digits) : '0.00'
}

/**
 * 元输入 → 送给后端的「元」文本。
 * 只接受正数（充值、提现、补单都是正向金额），非法输入返回 null。
 */
export function normalizeYuanInput(input: string | number | null | undefined): string | null {
  const raw = String(input ?? '').trim()
  if (!raw) return null
  if (!/^\d+(?:\.\d{1,6})?$/.test(raw)) return null
  if (Number(raw) <= 0) return null
  return raw
}

/** 整数千分位（token 数、请求数） */
export function formatCount(value?: number | null): string {
  return Number(value ?? 0).toLocaleString('zh-CN')
}

/** 千分位 + 保底处理（undefined → 0） */
export function formatTokens(value?: number | null): string {
  return formatCount(value)
}