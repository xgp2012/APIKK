<script setup lang="ts">
/**
 * admin —— 管理后台布局（与控制台同构，但侧栏固定深色）
 *
 * 角色守卫（plan 14.7 / routeRules 已设 noindex）：
 *   前端守卫只能减少误入，真正的鉴权在后端 `/api/v1/admin/*` 的 RBAC 上；
 *   改密钥 / 改价 / 退款需要 root 角色或 step-up 2FA。
 *   守卫逻辑：会话恢复后若 role 不是 admin/root → 跳登录页并丢弃回跳地址。
 */
const route = useRoute()
const auth = useAuth()
const drawerOpen = ref(false)

interface AdminNavItem {
  label: string
  to: string
  /** 内联 SVG 的 path d 列表（不引图标库） */
  icon: string[]
}

const nav: AdminNavItem[] = [
  {
    label: '仪表盘',
    to: '/admin',
    icon: ['M3 3h7v9H3z', 'M14 3h7v5h-7z', 'M14 12h7v9h-7z', 'M3 16h7v5H3z'],
  },
  {
    label: '渠道管理',
    to: '/admin/channels',
    icon: ['M4 5h16v5H4z', 'M4 14h16v5H4z', 'M7 7.5h.01', 'M7 16.5h.01'],
  },
  {
    label: '模型定价',
    to: '/admin/pricing',
    icon: ['M12 2v20', 'M17 6H9.5a3.5 3.5 0 0 0 0 7h5a3.5 3.5 0 0 1 0 7H7'],
  },
  {
    label: '订单',
    to: '/admin/orders',
    icon: ['M6 3h12l1 4H5z', 'M5 7v12a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V7', 'M9 12h6'],
  },
  {
    label: '用户',
    to: '/admin/users',
    icon: ['M16 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0z', 'M4 21v-1a6 6 0 0 1 12 0v1'],
  },
  {
    label: '提现',
    to: '/admin/withdrawals',
    icon: ['M3 7h18v12H3z', 'M3 7l3-3h12l3 3', 'M16 13h2'],
  },
  {
    label: '发票',
    to: '/admin/invoices',
    icon: ['M6 3h9l3 3v15H6z', 'M15 3v3h3', 'M9 12h6', 'M9 16h4'],
  },
  {
    label: '卡密',
    to: '/admin/redemptions',
    icon: ['M4 8a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2 2 2 0 0 0 0 4 2 2 0 0 1-2 2H6a2 2 0 0 1-2-2 2 2 0 0 0 0-4z', 'M14 8v8'],
  },
  {
    label: '审计日志',
    to: '/admin/audit-logs',
    icon: ['M8 4h8v3H8z', 'M6 6H4v15h16V6h-2', 'M9 12h6', 'M9 16h4'],
  },
  {
    label: '系统设置',
    to: '/admin/settings',
    icon: [
      'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6z',
      'M12 2v3',
      'M12 19v3',
      'M4.2 4.2l2.1 2.1',
      'M17.7 17.7l2.1 2.1',
      'M2 12h3',
      'M19 12h3',
      'M4.2 19.8l2.1-2.1',
      'M17.7 6.3l2.1-2.1',
    ],
  },
]

const isActive = (to: string) =>
  to === '/admin' ? route.path === '/admin' || route.path === '/admin/' : route.path.startsWith(to)

const crumbs = computed(() => {
  const current = nav.find(item => isActive(item.to) && item.to !== '/admin')
  return current ? [{ label: current.label, to: current.to }] : []
})

watch(() => route.fullPath, () => (drawerOpen.value = false))

onMounted(async () => {
  // 角色守卫：恢复会话后校验角色，非 admin/root 直接移出后台
  if (!auth.ready) await auth.restore()
  if (!auth.isAdmin) {
    navigateTo({ path: '/login', query: { redirect: '/admin' } })
  }
})
</script>

<template>
  <div class="min-h-dvh bg-bg">
    <aside
      class="fixed inset-y-0 left-0 z-50 w-60 border-r border-white/15 bg-[#0a0a0a] transition-transform duration-200 lg:translate-x-0"
      :class="drawerOpen ? 'translate-x-0' : '-translate-x-full'"
      aria-label="管理后台导航"
    >
      <div class="flex h-14 items-center justify-between border-b border-white/15 px-4">
        <NuxtLink to="/admin" class="flex items-center gap-2">
          <span class="flex size-6 items-center justify-center rounded-[var(--radius-sm)] bg-white text-[13px] font-bold text-black">G</span>
          <span class="text-sm font-semibold tracking-tight text-white">GateHub</span>
          <span class="stencil rounded-[var(--radius-sm)] border border-white/40 px-1.5 py-0.5 text-[10px] text-white">ADMIN</span>
        </NuxtLink>
        <button
          type="button"
          class="rounded-[var(--radius-sm)] p-1 text-white/50 hover:text-white lg:hidden"
          aria-label="关闭菜单"
          @click="drawerOpen = false"
        >
          <svg viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <path d="M6 6l12 12M18 6L6 18" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
          </svg>
        </button>
      </div>

      <nav class="flex flex-col gap-0.5 p-2">
        <NuxtLink
          v-for="item in nav"
          :key="item.to"
          :to="item.to"
          class="flex h-9 items-center rounded-[var(--radius-sm)] px-2.5 text-sm transition-colors duration-150"
          :class="
            isActive(item.to)
              ? 'bg-white font-medium text-black'
              : 'text-white/60 hover:bg-white/10 hover:text-white'
          "
          :aria-current="isActive(item.to) ? 'page' : undefined"
        >
          <svg viewBox="0 0 24 24" fill="none" class="mr-2 size-4 shrink-0" aria-hidden="true">
            <path
              v-for="(d, index) in item.icon"
              :key="index"
              :d="d"
              stroke="currentColor"
              stroke-width="1.6"
              stroke-linecap="round"
              stroke-linejoin="round"
            />
          </svg>
          {{ item.label }}
        </NuxtLink>
      </nav>

      <div class="absolute inset-x-0 bottom-0 border-t border-white/15 p-2">
        <NuxtLink
          to="/console"
          class="flex h-9 items-center rounded-[var(--radius-sm)] px-2.5 text-sm text-white/60 hover:bg-white/10 hover:text-white"
        >
          切换到用户控制台
        </NuxtLink>
      </div>
    </aside>

    <div
      v-if="drawerOpen"
      class="fixed inset-0 z-40 bg-black/40 lg:hidden"
      aria-hidden="true"
      @click="drawerOpen = false"
    />

    <div class="lg:pl-60">
      <header class="sticky top-0 z-30 flex h-14 items-center gap-3 border-b border-border bg-bg px-4">
        <button
          type="button"
          class="inline-flex size-8 items-center justify-center rounded-[var(--radius-sm)] text-text-2 hover:bg-surface-2 hover:text-text lg:hidden"
          aria-label="打开菜单"
          @click="drawerOpen = true"
        >
          <svg viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <path d="M4 7h16M4 12h16M4 17h16" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
          </svg>
        </button>

        <nav class="flex items-center gap-1.5 text-xs text-text-3" aria-label="面包屑">
          <NuxtLink to="/admin" class="hover:text-text-2">管理后台</NuxtLink>
          <template v-for="crumb in crumbs" :key="crumb.to">
            <span aria-hidden="true">/</span>
            <NuxtLink :to="crumb.to" class="text-text-2 hover:text-text">{{ crumb.label }}</NuxtLink>
          </template>
        </nav>

        <div class="ml-auto flex items-center gap-1.5">
          <UiBadge tone="rose">需 2FA</UiBadge>
          <UiBadge v-if="auth.user?.role" tone="violet">{{ auth.user.role }}</UiBadge>
        </div>
      </header>

      <div class="mx-auto w-full max-w-6xl px-4 py-6">
        <div class="mb-4 flex items-stretch border border-ink bg-surface-2">
          <span class="hatch w-2.5 shrink-0 border-r border-ink" aria-hidden="true" />
          <p class="px-3 py-2 text-xs leading-relaxed text-text">
            <span class="stencil mr-2 text-text-2">注意</span>后台为高权限区域：改密钥 / 改价 / 退款需 root 或 step-up 2FA；建议限制 IP 白名单。
          </p>
        </div>
        <slot />
      </div>
    </div>
  </div>
</template>