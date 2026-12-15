/**
 * step-up（敏感操作二次验证）辅助
 *
 * 后端 requireStepUp（internal/httpapi/middleware.go）规则：
 *   - root 角色直接放行；
 *   - 其它角色必须携带 `X-Step-Up-Ticket`，票据由 POST /auth/step-up 签发（默认 5 分钟）；
 *   - 已绑定 TOTP 的账号签发票据时必须带 6 位动态码，未绑定可留空。
 *
 * 用法（页面里一次调用即可）：
 *   const stepUp = useStepUp()
 *   await stepUp.run(
 *     headers => api.post('/withdrawals', body, { headers }),
 *     () => { toast.success('已提交'); load() },
 *   )
 *   // 模板：<UiStepUp v-model:open="stepUpOpen" :loading="stepUpSubmitting" :error="stepUpError"
 *   //        @confirm="confirmStepUp" />
 *
 * 语义：先不带票据请求；后端返回 403「需要二次验证」时打开验证码弹窗，
 * 用户确认后签发票据并自动重放同一动作（成功回调照常执行）。
 */

import { ApiError } from '~/composables/useApi'

/** 判断错误是否属于「需要 step-up 票据」 */
export function isStepUpRequired(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false
  if (error.status !== 403) return false
  return /step-up|二次验证|票据/i.test(error.message)
}

export function useStepUp() {
  const auth = useAuth()

  /** 验证码弹窗是否打开 */
  const open = ref(false)
  /** 正在签发票据 / 重放动作 */
  const submitting = ref(false)
  const errorText = ref('')

  /** 待重放的动作（带票据） */
  let pending: ((ticket: string) => Promise<void>) | null = null

  /**
   * 执行敏感动作：不需要 step-up 时直接完成；需要时转交弹窗。
   * @returns 动作结果；若转交弹窗则返回 undefined（成功后由 onSuccess 处理）
   */
  async function run<T>(
    action: (headers: Record<string, string>) => Promise<T>,
    onSuccess?: (result: T) => void | Promise<void>,
  ): Promise<T | undefined> {
    try {
      const result = await action({})
      if (onSuccess) await onSuccess(result)
      return result
    } catch (error) {
      if (!isStepUpRequired(error)) throw error
      pending = async (ticket: string) => {
        const result = await action({ 'X-Step-Up-Ticket': ticket })
        if (onSuccess) await onSuccess(result)
      }
      errorText.value = ''
      open.value = true
      return undefined
    }
  }

  /** 弹窗确认：签发票据 → 重放动作 */
  async function confirm(code: string) {
    submitting.value = true
    errorText.value = ''
    try {
      const ticket = await auth.issueStepUp(String(code ?? '').trim())
      const next = pending
      pending = null
      open.value = false
      if (next) await next(ticket)
    } catch (error) {
      errorText.value = error instanceof ApiError ? error.message : '二次验证失败，请重试'
    } finally {
      submitting.value = false
    }
  }

  /** 取消：丢弃待重放动作 */
  function cancel() {
    open.value = false
    pending = null
    errorText.value = ''
  }

  return { open, submitting, errorText, run, confirm, cancel }
}