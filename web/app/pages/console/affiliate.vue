<script setup lang="ts">
/**
 * 控制台 · 推广分销（两级返佣）
 * 接口（internal/httpapi/affiliate_handlers.go）：
 *   GET  /affiliate/summary       → { invite_code, invitees, settled_micro, pending_micro, withdrawable_micro, min_withdraw_micro, level1_ratio, level2_ratio, cooling_days, ... }
 *   GET  /affiliate/commissions   ?page&page_size → { data: Commission[], total }
 *   GET  /withdrawals             ?status&page&page_size → { data: Withdrawal[], total }
 *   POST /withdrawals             { amount_yuan, method, account_info }（强制 step-up 票据）
 *
 * 注意：后端佣金记录不回显「来源用户」（Commission 只含 level/amount_micro/state/时间），
 * 因此表格里不做来源列，避免前端臆造字段。
 */
import type {
  AffiliateSummary,
  ApiCommission,
  ApiListResponse,
  ApiWithdrawal,
} from '~/utils/api-types'
import { formatMicro, normalizeYuanInput } from '~/utils/money'

definePageMeta({ layout: 'console' })

const api = useApi()
const auth = useAuth()
const toast = useToast()
const config = useRuntimeConfig()
const stepUp = useStepUp()
const { open: stepUpOpen, submitting: stepUpSubmitting, errorText: stepUpError } = stepUp

const siteUrl = String(config.public.siteUrl || '').replace(/\/+$/, '')

const summary = ref<AffiliateSummary | null>(null)
const summaryError = ref('')

const commissions = ref<ApiCommission[]>([])
const commissionsTotal = ref(0)
const commissionsPage = ref(1)
const commissionsPageSize = 10
const loadingCommissions = ref(true)
const commissionsError = ref('')

const withdrawals = ref<ApiWithdrawal[]>([])
const withdrawalsTotal = ref(0)
const withdrawalsPage = ref(1)
const withdrawalsPageSize = 10
const loadingWithdrawals = ref(true)
const withdrawalsError = ref('')

const withdrawing = ref(false)
const withdrawForm = reactive({
  amount_yuan: '',
  method: 'alipay',
  account: '',
  name: '',
})

const methodOptions = [
  { value: 'alipay', label: '支付宝' },
  { value: 'wxpay', label: '微信' },
  { value: 'bank', label: '银行卡' },
]

const inviteCode = computed(() => summary.value?.invite_code || auth.user?.invite_code || '')
const inviteLink = computed(() => (inviteCode.value ? `${siteUrl}/register?invite=${encodeURIComponent(inviteCode.value)}` : ''))
const minWithdrawYuan = computed(() => (summary.value ? summary.value.min_withdraw_micro / 1_000_000 : 0))

const COMMISSION_STATE: Record<string, { label: string; tone: 'emerald' | 'amber' | 'rose' | 'neutral' }> = {
  pending: { label: '待结算', tone: 'amber' },
  settled: { label: '已结算', tone: 'emerald' },
  reversed: { label: '已冲正', tone: 'rose' },
}

const WITHDRAW_STATE: Record<string, { label: string; tone: 'emerald' | 'amber' | 'rose' | 'neutral' }> = {
  applied: { label: '审核中', tone: 'amber' },
  approved: { label: '已批准', tone: 'emerald' },
  rejected: { label: '已驳回', tone: 'rose' },
  paid: { label: '已打款', tone: 'emerald' },
}

/** 状态 → 文案 + 语义色（未知状态原样展示，不猜测） */
function commissionState(state: string) {
  return COMMISSION_STATE[state] ?? { label: state || '未知', tone: 'neutral' as const }
}

function withdrawState(state: string) {
  return WITHDRAW_STATE[state] ?? { label: state || '未知', tone: 'neutral' as const }
}

async function loadSummary() {
  summaryError.value = ''
  try {
    summary.value = await api.get<AffiliateSummary>('/affiliate/summary')
  } catch (error) {
    summary.value = null
    summaryError.value = error instanceof Error ? error.message : '分销概览加载失败'
  }
}

async function loadCommissions() {
  loadingCommissions.value = true
  commissionsError.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiCommission>>('/affiliate/commissions', {
      page: commissionsPage.value,
      page_size: commissionsPageSize,
    })
    commissions.value = payload?.data ?? []
    commissionsTotal.value = payload?.total ?? commissions.value.length
  } catch (error) {
    commissions.value = []
    commissionsTotal.value = 0
    commissionsError.value = error instanceof Error ? error.message : '佣金明细加载失败'
  } finally {
    loadingCommissions.value = false
  }
}

async function loadWithdrawals() {
  loadingWithdrawals.value = true
  withdrawalsError.value = ''
  try {
    const payload = await api.get<ApiListResponse<ApiWithdrawal>>('/withdrawals', {
      page: withdrawalsPage.value,
      page_size: withdrawalsPageSize,
    })
    withdrawals.value = payload?.data ?? []
    withdrawalsTotal.value = payload?.total ?? withdrawals.value.length
  } catch (error) {
    withdrawals.value = []
    withdrawalsTotal.value = 0
    withdrawalsError.value = error instanceof Error ? error.message : '提现记录加载失败'
  } finally {
    loadingWithdrawals.value = false
  }
}

/** 提现：先不带票据请求，后端要求 step-up 时自动弹验证码框并重放 */
async function submitWithdraw() {
  const amountText = normalizeYuanInput(withdrawForm.amount_yuan)
  if (!amountText) {
    toast.warn('请输入有效的提现金额', '金额需为大于 0 的数字，最多 6 位小数')
    return
  }
  if (!withdrawForm.account.trim()) {
    toast.warn('请填写收款账户', '例如支付宝账号或银行卡号')
    return
  }
  if (summary.value && Number(amountText) < minWithdrawYuan.value) {
    toast.warn('金额低于最低提现额', `当前最低提现 ${minWithdrawYuan.value} 元`)
    return
  }

  withdrawing.value = true
  try {
    await stepUp.run(
      headers =>
        api.post(
          '/withdrawals',
          {
            amount_yuan: amountText,
            method: withdrawForm.method,
            account_info: { account: withdrawForm.account.trim(), name: withdrawForm.name.trim() },
          },
          { headers },
        ),
      async () => {
        toast.success('提现申请已提交', '审核通过后打款，可在下方「提现记录」跟踪进度')
        withdrawForm.amount_yuan = ''
        withdrawForm.account = ''
        withdrawForm.name = ''
        await Promise.all([loadSummary(), loadWithdrawals()])
      },
    )
  } catch (error) {
    toast.error('提现失败', error instanceof Error ? error.message : undefined)
  } finally {
    withdrawing.value = false
  }
}

/** 提现记录里的 account_info 是后端原样存储的 JSON 文本 */
function accountText(raw: string | undefined): string {
  if (!raw) return '—'
  try {
    const parsed = JSON.parse(raw) as { account?: string; name?: string }
    if (parsed && typeof parsed === 'object') {
      return [parsed.name, parsed.account].filter(Boolean).join(' · ') || raw
    }
  } catch {
    /* 非 JSON：原样展示 */
  }
  return raw
}

watch(commissionsPage, () => loadCommissions())
watch(withdrawalsPage, () => loadWithdrawals())

onMounted(async () => {
  await auth.restore()
  await Promise.all([loadSummary(), loadCommissions(), loadWithdrawals()])
})
</script>

<template>
  <div>
    <header>
      <h1 class="text-lg font-semibold tracking-tight text-text">推广分销</h1>
      <p class="mt-1 text-xs text-text-2">
        两级返佣：直接邀请按一级比例、被邀请者再邀请按二级比例；佣金结算有冷却期，提现需 step-up 二次验证。
      </p>
    </header>

    <div class="mt-4 grid gap-3 lg:grid-cols-[minmax(0,1fr)_20rem]">
      <div class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">我的邀请码</h2>
          <div class="mt-2 flex items-center gap-2 rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <code class="flex-1 truncate font-mono text-sm font-medium text-text">{{ inviteCode || '登录后自动生成' }}</code>
            <UiCopyButton :text="inviteCode" label="复制码" :disabled="!inviteCode" />
          </div>
          <div class="mt-2 flex items-center gap-2 rounded-[var(--radius)] border border-border bg-surface-2 px-3 py-2">
            <code class="min-w-0 flex-1 truncate font-mono text-xs text-text-2">{{ inviteLink || '—' }}</code>
            <UiCopyButton :text="inviteLink" label="复制链接" :disabled="!inviteLink" />
          </div>
          <p class="mt-2 text-[11px] text-text-3">
            返佣比例：一级 {{ summary ? (summary.level1_ratio * 100).toFixed(1) : '—' }}% ·
            二级 {{ summary ? (summary.level2_ratio * 100).toFixed(1) : '—' }}% ·
            结算冷却 {{ summary?.cooling_days ?? '—' }} 天
          </p>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">佣金明细</h2>
          <p class="mt-1 text-[11px] text-text-3">
            后端佣金记录不含来源用户信息（仅 level / 金额 / 状态），因此仅展示可核对的字段。
          </p>
          <div
            v-if="commissionsError"
            class="mt-2 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
          >
            {{ commissionsError }}
          </div>
          <div class="mt-3">
            <UiTable
              :columns="[
                { key: 'created_at', title: '时间', hideOnMobile: true },
                { key: 'level', title: '层级' },
                { key: 'amount_micro', title: '金额（元）', numeric: true },
                { key: 'state', title: '状态' },
                { key: 'settled_at', title: '结算时间', hideOnMobile: true },
              ]"
              :rows="commissions as unknown as Record<string, unknown>[]"
              :loading="loadingCommissions"
              empty-text="还没有佣金记录，分享邀请链接开始推广"
              dense
            >
              <template #cell-created_at="{ row }">
                <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
              </template>
              <template #cell-level="{ row }">
                <UiBadge :tone="Number(row.level) === 1 ? 'cyan' : 'violet'">L{{ row.level ?? 1 }}</UiBadge>
              </template>
              <template #cell-amount_micro="{ row }">{{ formatMicro(Number(row.amount_micro ?? 0)) }}</template>
              <template #cell-state="{ row }">
                <UiBadge :tone="commissionState(String(row.state)).tone">
                  {{ commissionState(String(row.state)).label }}
                </UiBadge>
              </template>
              <template #cell-settled_at="{ row }">
                <span class="font-mono text-[11px] text-text-3">
                  {{ row.settled_at ? String(row.settled_at).slice(0, 19).replace('T', ' ') : '—' }}
                </span>
              </template>
            </UiTable>
          </div>
          <div class="mt-3">
            <UiPagination
              :page="commissionsPage"
              :page-size="commissionsPageSize"
              :total="commissionsTotal"
              @update:page="value => (commissionsPage = value)"
            />
          </div>
        </UiCard>
      </div>

      <div class="space-y-3">
        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">收益概览</h2>
          <p v-if="summaryError" class="mt-2 text-[11px] text-tone-amber">
            概览不可用：{{ summaryError }}（骨架占位，未展示伪造数据）
          </p>
          <dl class="mt-3 space-y-2 text-xs">
            <div class="flex items-center justify-between">
              <dt class="text-text-3">可提现</dt>
              <dd class="font-mono tabular-nums text-text">{{ summary ? formatMicro(summary.withdrawable_micro) : '—' }} 元</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">已结算</dt>
              <dd class="font-mono tabular-nums text-text-2">{{ summary ? formatMicro(summary.settled_micro) : '—' }} 元</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">待结算</dt>
              <dd class="font-mono tabular-nums text-text-2">{{ summary ? formatMicro(summary.pending_micro) : '—' }} 元</dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">在途提现</dt>
              <dd class="font-mono tabular-nums text-text-2">
                {{ summary ? formatMicro(summary.withdraw_occupied_micro) : '—' }} 元
              </dd>
            </div>
            <div class="flex items-center justify-between">
              <dt class="text-text-3">邀请人数</dt>
              <dd class="font-mono tabular-nums text-text-2">{{ summary?.invitees ?? '—' }}</dd>
            </div>
          </dl>
        </UiCard>

        <UiCard padding="md">
          <h2 class="text-sm font-semibold text-text">申请提现</h2>
          <p class="mt-1 text-[11px] text-text-3">
            最低 {{ minWithdrawYuan || 10 }} 元起提，审核 1 个工作日内打款。提现属资金出账，需要 step-up 验证。
          </p>
          <div class="mt-3 space-y-2">
            <UiInput v-model="withdrawForm.amount_yuan" type="number" label="提现金额（元）" size="sm" placeholder="例如 100" />
            <UiSelect v-model="withdrawForm.method" :options="methodOptions" label="收款方式" size="sm" />
            <UiInput v-model="withdrawForm.name" label="收款人" size="sm" placeholder="与账户实名一致" />
            <UiInput v-model="withdrawForm.account" label="收款账号" size="sm" placeholder="支付宝 / 微信 / 银行卡号" />
            <UiButton size="sm" block :loading="withdrawing" @click="submitWithdraw">提交申请</UiButton>
          </div>
        </UiCard>
      </div>
    </div>

    <!-- 提现记录 -->
    <section class="mt-6">
      <div class="flex items-center justify-between">
        <h2 class="text-sm font-semibold text-text">提现记录</h2>
        <UiButton size="sm" variant="ghost" :loading="loadingWithdrawals" @click="loadWithdrawals">刷新</UiButton>
      </div>
      <div
        v-if="withdrawalsError"
        class="mt-3 rounded-[var(--radius)] border border-tone-rose-soft bg-tone-rose-soft px-3 py-2 text-xs text-tone-rose"
      >
        {{ withdrawalsError }}
      </div>
      <div class="mt-3">
        <UiTable
          :columns="[
            { key: 'created_at', title: '申请时间', hideOnMobile: true },
            { key: 'amount_micro', title: '金额（元）', numeric: true },
            { key: 'method', title: '方式', hideOnMobile: true },
            { key: 'account_info', title: '收款账户' },
            { key: 'status', title: '状态' },
            { key: 'reviewed_at', title: '审核时间', hideOnMobile: true },
          ]"
          :rows="withdrawals as unknown as Record<string, unknown>[]"
          :loading="loadingWithdrawals"
          empty-text="还没有提现记录"
          dense
        >
          <template #cell-created_at="{ row }">
            <span class="font-mono text-[11px]">{{ String(row.created_at ?? '').slice(0, 19).replace('T', ' ') }}</span>
          </template>
          <template #cell-amount_micro="{ row }">{{ formatMicro(Number(row.amount_micro ?? 0)) }}</template>
          <template #cell-account_info="{ row }">
            <span class="text-text-2">{{ accountText(String(row.account_info ?? '')) }}</span>
          </template>
          <template #cell-status="{ row }">
            <UiBadge :tone="withdrawState(String(row.status)).tone">
              {{ withdrawState(String(row.status)).label }}
            </UiBadge>
          </template>
          <template #cell-reviewed_at="{ row }">
            <span class="font-mono text-[11px] text-text-3">
              {{ row.reviewed_at ? String(row.reviewed_at).slice(0, 19).replace('T', ' ') : '—' }}
            </span>
          </template>
        </UiTable>
      </div>
      <div class="mt-3">
        <UiPagination
          :page="withdrawalsPage"
          :page-size="withdrawalsPageSize"
          :total="withdrawalsTotal"
          @update:page="value => (withdrawalsPage = value)"
        />
      </div>
    </section>

    <!-- step-up 验证码 -->
    <UiStepUp
      v-model:open="stepUpOpen"
      :loading="stepUpSubmitting"
      :error="stepUpError"
      title="提现需要二次验证"
      description="提现属资金出账操作。已绑定 TOTP 的账号请输入验证器 6 位动态码；未绑定的账号留空即可。"
      @confirm="stepUp.confirm"
      @update:open="value => { if (!value) stepUp.cancel() }"
    />
  </div>
</template>