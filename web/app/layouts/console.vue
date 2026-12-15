<script setup lang="ts">
/**
 * console —— 用户控制台布局
 *
 * 结构：左侧 240px 侧栏 + 顶部面包屑；移动端折叠为抽屉（plan 11.3）
 * 鉴权：控制台路由 routeRules 已设 ssr:false + noindex；会话恢复在 mounted 后执行
 */
const route = useRoute()
const auth = useAuth()
const { isDark, toggle } = useTheme()
const drawerOpen = ref(false)

const nav = [
  { label: '仪表盘', to: '/console', icon: 'grid' },
  { label: 'API 令牌', to: '/console/tokens', icon: 'key' },
  { label: '充值', to: '/console/recharge', icon: 'wallet' },
  { label: '用量明细', to: '/console/usage', icon: 'chart' },
  { label: '推广分销', to: '/console/affiliate', icon: 'share' },
  { label: '账户设置', to: '/console/settings', icon: 'settings' },
] as const

const isActive = (to: string) =>
  to === '/console' ? route.path === '/console' || route.path === '/console/' : route.path.startsWith(to)

/** 面包屑：控制台 / 当前页 */
const crumbs = computed(() => {
  const current = nav.find(item => isActive(item.to) && item.to !== '/console')
  return current ? [{ label: '控制台', to: '/console' }, { label: current.label, to: current.to }] : []
})

watch(() => route.fullPath, () => (drawerOpen.value = false))

onMounted(() => {
  // 首次进入控制台恢复会话（refresh token 换 access token）
  auth.restore()
})
</script>

<template>
  <div class="min-h-dvh bg-bg">
    <!-- 侧栏（桌面固定 / 移动抽屉） -->
    <aside
      class="fixed inset-y-0 left-0 z-50 w-60 border-r border-border bg-surface transition-transform duration-200 lg:translate-x-0"
      :class="drawerOpen ? 'translate-x-0' : '-translate-x-full'"
      aria-label="控制台导航"
    >
      <div class="flex h-14 items-center justify-between border-b border-border px-4">
        <NuxtLink to="/" class="flex items-center gap-2">
          <span class="flex size-6 items-center justify-center rounded-[var(--radius-sm)] bg-primary text-[13px] font-bold text-white">G</span>
          <span class="text-sm font-semibold text-text">GateHub</span>
          <UiBadge tone="primary">控制台</UiBadge>
        </NuxtLink>
        <button
          type="button"
          class="rounded-[var(--radius-sm)] p-1 text-text-3 hover:text-text lg:hidden"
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
          class="flex h-9 items-center gap-2.5 rounded-[var(--radius-sm)] px-2.5 text-sm transition-colors duration-150"
          :class="
            isActive(item.to)
              ? 'bg-primary-soft font-medium text-primary'
              : 'text-text-2 hover:bg-surface-2 hover:text-text'
          "
          :aria-current="isActive(item.to) ? 'page' : undefined"
        >
          <svg v-if="item.icon === 'grid'" viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <rect x="3.5" y="3.5" width="7" height="7" rx="1.5" stroke="currentColor" stroke-width="1.6" />
            <rect x="13.5" y="3.5" width="7" height="7" rx="1.5" stroke="currentColor" stroke-width="1.6" />
            <rect x="3.5" y="13.5" width="7" height="7" rx="1.5" stroke="currentColor" stroke-width="1.6" />
            <rect x="13.5" y="13.5" width="7" height="7" rx="1.5" stroke="currentColor" stroke-width="1.6" />
          </svg>
          <svg v-else-if="item.icon === 'key'" viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <circle cx="8" cy="12" r="3.5" stroke="currentColor" stroke-width="1.6" />
            <path d="M11.5 12H21M18 12v3M15 12v2" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
          </svg>
          <svg v-else-if="item.icon === 'wallet'" viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <rect x="3" y="6" width="18" height="13" rx="2.5" stroke="currentColor" stroke-width="1.6" />
            <path d="M3 10h18M16 14.5h2" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
          </svg>
          <svg v-else-if="item.icon === 'chart'" viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <path d="M4 19V5m0 14h16" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
            <path d="M7.5 15l3.5-4 3 2.5L18 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
          <svg v-else-if="item.icon === 'share'" viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <circle cx="6.5" cy="12" r="2.5" stroke="currentColor" stroke-width="1.6" />
            <circle cx="17.5" cy="6.5" r="2.5" stroke="currentColor" stroke-width="1.6" />
            <circle cx="17.5" cy="17.5" r="2.5" stroke="currentColor" stroke-width="1.6" />
            <path d="M8.8 10.8l6.4-3.1M8.8 13.2l6.4 3.1" stroke="currentColor" stroke-width="1.6" />
          </svg>
          <svg v-else viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <circle cx="12" cy="12" r="3" stroke="currentColor" stroke-width="1.6" />
            <path d="M12 3v2m0 14v2m9-9h-2M5 12H3m12.7-6.7-1.4 1.4m-4.6 10.6-1.4 1.4m0-13.4 1.4 1.4m4.6 10.6 1.4 1.4" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
          </svg>
          {{ item.label }}
        </NuxtLink>
      </nav>

      <div class="absolute inset-x-0 bottom-0 border-t border-border p-2">
        <NuxtLink
          to="/docs/quickstart"
          class="flex h-9 items-center gap-2 rounded-[var(--radius-sm)] px-2.5 text-sm text-text-2 hover:bg-surface-2 hover:text-text"
        >
          <svg viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
            <path d="M4 5.5A1.5 1.5 0 0 1 5.5 4H19v16H5.5A1.5 1.5 0 0 1 4 18.5v-13Z" stroke="currentColor" stroke-width="1.6" />
            <path d="M8 8h7M8 12h7" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
          </svg>
          开发者文档
        </NuxtLink>
      </div>
    </aside>

    <!-- 移动端遮罩 -->
    <div
      v-if="drawerOpen"
      class="fixed inset-0 z-40 bg-black/30 lg:hidden"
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
          <NuxtLink to="/console" class="hover:text-text-2">控制台</NuxtLink>
          <template v-for="crumb in crumbs" :key="crumb.to">
            <span aria-hidden="true">/</span>
            <NuxtLink :to="crumb.to" class="text-text-2 hover:text-text">{{ crumb.label }}</NuxtLink>
          </template>
        </nav>

        <div class="ml-auto flex items-center gap-1.5">
          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-[var(--radius-sm)] text-text-2 hover:bg-surface-2 hover:text-text"
            :aria-label="isDark ? '切换到浅色' : '切换到深色'"
            @click="toggle()"
          >
            <svg viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
              <path v-if="!isDark" d="M12 3v2m0 14v2M5 12H3m18 0h-2M6.3 6.3 4.9 4.9m14.2 14.2-1.4-1.4M6.3 17.7l-1.4 1.4M19.1 4.9l-1.4 1.4" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
              <path v-else d="M20 14.2A8.2 8.2 0 0 1 9.8 4a8.4 8.4 0 1 0 10.2 10.2Z" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" />
            </svg>
          </button>
          <UiBadge v-if="auth.user?.group" tone="cyan">{{ auth.user.group }} 分组</UiBadge>
          <UiButton v-if="auth.isAuthenticated" size="sm" variant="ghost" @click="auth.logout()">退出</UiButton>
          <UiButton v-else size="sm" to="/login" variant="solid">登录</UiButton>
        </div>
      </header>

      <div class="mx-auto w-full max-w-5xl px-4 py-6">
        <slot />
      </div>
    </div>
  </div>
</template>