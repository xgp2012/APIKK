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

const nav = [
  { label: '仪表盘', to: '/admin' },
  { label: '渠道管理', to: '/admin/channels' },
  { label: '模型定价', to: '/admin/pricing' },
  { label: '订单', to: '/admin/orders' },
  { label: '用户', to: '/admin/users' },
  { label: '系统设置', to: '/admin/settings' },
] as const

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
      class="fixed inset-y-0 left-0 z-50 w-60 border-r border-[#22262e] bg-[#0d0f13] transition-transform duration-200 lg:translate-x-0"
      :class="drawerOpen ? 'translate-x-0' : '-translate-x-full'"
      aria-label="管理后台导航"
    >
      <div class="flex h-14 items-center justify-between border-b border-[#22262e] px-4">
        <NuxtLink to="/admin" class="flex items-center gap-2">
          <span class="flex size-6 items-center justify-center rounded-[var(--radius-sm)] bg-[#6d67f0] text-[13px] font-bold text-white">G</span>
          <span class="text-sm font-semibold text-[#eceef2]">GateHub</span>
          <span class="rounded-[var(--radius-sm)] bg-[#2c1119] px-1.5 py-0.5 text-[11px] font-medium text-[#f0739a]">ADMIN</span>
        </NuxtLink>
        <button
          type="button"
          class="rounded-[var(--radius-sm)] p-1 text-[#6d7481] hover:text-[#cfd3dc] lg:hidden"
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
              ? 'bg-[#1c1f27] font-medium text-[#eceef2]'
              : 'text-[#9aa1ad] hover:bg-[#151822] hover:text-[#eceef2]'
          "
          :aria-current="isActive(item.to) ? 'page' : undefined"
        >
          <span
            class="mr-2 size-1.5 rounded-full"
            :class="isActive(item.to) ? 'bg-[#6d67f0]' : 'bg-[#2f3541]'"
            aria-hidden="true"
          />
          {{ item.label }}
        </NuxtLink>
      </nav>

      <div class="absolute inset-x-0 bottom-0 border-t border-[#22262e] p-2">
        <NuxtLink
          to="/console"
          class="flex h-9 items-center rounded-[var(--radius-sm)] px-2.5 text-sm text-[#9aa1ad] hover:bg-[#151822] hover:text-[#eceef2]"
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
      <header class="sticky top-0 z-30 flex h-14 items-center gap-3 border-b border-border bg-bg/85 px-4 backdrop-blur-sm">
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
        <div class="mb-4 rounded-[var(--radius)] border border-tone-amber-soft bg-tone-amber-soft px-3 py-2 text-xs text-tone-amber">
          后台为高权限区域：改密钥 / 改价 / 退款需 root 或 step-up 2FA；建议限制 IP 白名单。
        </div>
        <slot />
      </div>
    </div>
  </div>
</template>