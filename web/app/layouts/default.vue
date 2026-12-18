<script setup lang="ts">
/**
 * default —— 营销站布局
 * 顶部极简导航：Logo + 产品/价格/文档/状态 + 登录/控制台（plan 11.3）
 */
const route = useRoute()
const auth = useAuth()
const { isDark, toggle } = useTheme()
// 站点品牌全部来自 /api/v1/site（后台可改：站名 / Logo / 页脚 / 备案号 / 社交链接）
const { name: brandName, footerText, icp, supportEmail, social } = useSiteBranding()

const nav = [
  { label: '产品', to: '/#product' },
  { label: '模型', to: '/models' },
  { label: '价格', to: '/pricing' },
  { label: '文档', to: '/docs/quickstart' },
  { label: '状态', to: '/changelog' },
]

const mobileOpen = ref(false)

const isActive = (to: string) => !to.includes('#') && route.path.startsWith(to)

// 路由切换后收起移动端菜单
watch(() => route.fullPath, () => {
  mobileOpen.value = false
})

</script>

<template>
  <div class="flex min-h-dvh flex-col">
    <header class="sticky top-0 z-40 border-b border-border bg-bg">
      <div class="mx-auto flex h-14 w-full max-w-6xl items-center gap-6 px-4">
        <NuxtLink to="/" class="flex items-center gap-2" :aria-label="`${brandName} 首页`">
          <UiSiteLogo />
          <span class="text-sm font-semibold tracking-tight text-text">{{ brandName }}</span>
        </NuxtLink>

        <nav class="hidden items-center gap-1 md:flex" aria-label="主导航">
          <NuxtLink
            v-for="item in nav"
            :key="item.to"
            :to="item.to"
            class="rounded-[var(--radius-sm)] px-2.5 py-1.5 text-sm transition-colors duration-150"
            :class="
              isActive(item.to)
                ? 'text-text font-medium [box-shadow:inset_0_-2px_0_0_var(--ink)]'
                : 'text-text-2 hover:text-text'
            "
          >
            {{ item.label }}
          </NuxtLink>
        </nav>

        <div class="ml-auto flex items-center gap-1.5">
          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-[var(--radius-sm)] text-text-2 transition-colors hover:bg-surface-2 hover:text-text"
            :aria-label="isDark ? '切换到浅色' : '切换到深色'"
            @click="toggle()"
          >
            <svg v-if="!isDark" viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
              <path d="M12 3v2m0 14v2M5 12H3m18 0h-2M6.3 6.3 4.9 4.9m14.2 14.2-1.4-1.4M6.3 17.7l-1.4 1.4M19.1 4.9l-1.4 1.4" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
              <circle cx="12" cy="12" r="3.6" stroke="currentColor" stroke-width="1.6" />
            </svg>
            <svg v-else viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
              <path d="M20 14.2A8.2 8.2 0 0 1 9.8 4a8.4 8.4 0 1 0 10.2 10.2Z" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" />
            </svg>
          </button>

          <UiButton v-if="auth.isAuthenticated" to="/console" size="sm" variant="solid">控制台</UiButton>
          <template v-else>
            <UiButton to="/login" size="sm" variant="ghost" class="hidden sm:inline-flex">登录</UiButton>
            <UiButton to="/register" size="sm" variant="solid">免费注册</UiButton>
          </template>

          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-[var(--radius-sm)] text-text-2 transition-colors hover:bg-surface-2 hover:text-text md:hidden"
            :aria-expanded="mobileOpen"
            aria-label="打开菜单"
            @click="mobileOpen = !mobileOpen"
          >
            <svg viewBox="0 0 24 24" fill="none" class="size-4" aria-hidden="true">
              <path d="M4 7h16M4 12h16M4 17h16" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
            </svg>
          </button>
        </div>
      </div>

      <!-- 移动端抽屉导航 -->
      <nav v-if="mobileOpen" class="anim-fade-in border-t border-border bg-surface px-4 py-2 md:hidden" aria-label="移动导航">
        <NuxtLink
          v-for="item in nav"
          :key="item.to"
          :to="item.to"
          class="block rounded-[var(--radius-sm)] px-2 py-2 text-sm text-text-2 hover:bg-surface-2 hover:text-text"
        >
          {{ item.label }}
        </NuxtLink>
        <NuxtLink to="/login" class="block rounded-[var(--radius-sm)] px-2 py-2 text-sm text-text-2 hover:bg-surface-2 hover:text-text">
          登录
        </NuxtLink>
      </nav>
    </header>

    <main class="flex-1">
      <slot />
    </main>

    <footer class="mt-16 border-t border-ink bg-surface">
      <div class="mx-auto grid w-full max-w-6xl gap-8 px-4 py-10 sm:grid-cols-2 lg:grid-cols-4">
        <div>
          <div class="flex items-center gap-2">
            <UiSiteLogo size="sm" />
            <span class="text-sm font-semibold tracking-tight text-text">{{ brandName }}</span>
          </div>
          <p class="mt-2 max-w-xs text-xs leading-relaxed text-text-3">
            OpenAI 兼容的多模型 API 网关。统一令牌、按量计费、渠道容错与用量看板。
          </p>
        </div>
        <div>
          <p class="stencil text-text-2">产品</p>
          <ul class="mt-2 space-y-1.5 text-xs text-text-2">
            <li><NuxtLink to="/models" class="hover:text-text">模型目录</NuxtLink></li>
            <li><NuxtLink to="/pricing" class="hover:text-text">价格</NuxtLink></li>
            <li><NuxtLink to="/changelog" class="hover:text-text">更新日志</NuxtLink></li>
          </ul>
        </div>
        <div>
          <p class="stencil text-text-2">开发者</p>
          <ul class="mt-2 space-y-1.5 text-xs text-text-2">
            <li><NuxtLink to="/docs/quickstart" class="hover:text-text">快速开始</NuxtLink></li>
            <li><NuxtLink to="/docs/sdk" class="hover:text-text">SDK 对接</NuxtLink></li>
            <li><NuxtLink to="/docs/errors" class="hover:text-text">错误码</NuxtLink></li>
          </ul>
        </div>
        <div>
          <p class="stencil text-text-2">法律</p>
          <ul class="mt-2 space-y-1.5 text-xs text-text-2">
            <li><NuxtLink to="/legal/terms" class="hover:text-text">服务条款</NuxtLink></li>
            <li><NuxtLink to="/legal/privacy" class="hover:text-text">隐私政策</NuxtLink></li>
            <li><NuxtLink to="/legal/aup" class="hover:text-text">可接受使用政策</NuxtLink></li>
          </ul>
        </div>
      </div>
      <div class="border-t border-ink bg-ink">
        <div class="mx-auto flex w-full max-w-6xl flex-wrap items-center justify-between gap-2 px-4 py-3 text-[11px] text-paper/70">
          <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
            <p>{{ footerText }}</p>
            <a
              v-if="icp"
              href="https://beian.miit.gov.cn/"
              target="_blank"
              rel="noopener noreferrer nofollow"
              class="hover:text-paper"
            >{{ icp }}</a>
            <a v-if="supportEmail" :href="`mailto:${supportEmail}`" class="hover:text-paper">{{ supportEmail }}</a>
          </div>
          <ul v-if="social.length" class="flex flex-wrap items-center gap-x-3 gap-y-1">
            <li v-for="link in social" :key="link.url">
              <a :href="link.url" target="_blank" rel="noopener noreferrer" class="hover:text-paper">{{ link.label }}</a>
            </li>
          </ul>
        </div>
      </div>
    </footer>
  </div>
</template>