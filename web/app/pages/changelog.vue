<script setup lang="ts">
/**
 * 更新日志（prerender）
 * 数据静态内置：内容是产品里程碑记录，不需要接 API。
 */
const config = useRuntimeConfig()
const siteUrl = String(config.public.siteUrl)

interface Release {
  version: string
  date: string
  tone: 'cyan' | 'violet' | 'amber' | 'emerald' | 'rose'
  tag: string
  items: string[]
}

const releases: Release[] = [
  {
    version: 'v1.4.0',
    date: '2026-12-15',
    tone: 'emerald',
    tag: '当前版本',
    items: [
      '模型页新增 AggregateOffer 结构化数据与「相关模型」内链',
      '价格页支持分组切换，输出价三档对比表上线',
      '静态 preset 下价格页显式展示「价格更新时间」',
      '控制台用量页新增按月汇总与 CSV 导出入口（骨架）',
    ],
  },
  {
    version: 'v1.3.0',
    date: '2026-11-28',
    tone: 'cyan',
    tag: '计费',
    items: [
      '预扣改为「预估输入 + max_tokens」双项计算，减少超额调用',
      '客户端断流按已解析 usage 结算，响应头标记 Usage-Estimated',
      '新增每小时对账任务，差异非零自动告警',
    ],
  },
  {
    version: 'v1.2.0',
    date: '2026-11-10',
    tone: 'violet',
    tag: '路由',
    items: [
      '渠道并发信号量改为 Redis + 本地双计数，修复跨实例超卖',
      '可重试错误在未写出字节前自动切换渠道，最多重试 2 次',
      '新增渠道健康探测，熔断 30s 自动半开',
    ],
  },
  {
    version: 'v1.1.0',
    date: '2026-10-22',
    tone: 'amber',
    tag: '商业化',
    items: [
      '充值支持易支付跳转与异步回调验签',
      '兑换码批量导入、单码禁用',
      '两级分销返佣，佣金进入可提现余额',
    ],
  },
  {
    version: 'v1.0.0',
    date: '2026-10-01',
    tone: 'rose',
    tag: '首发',
    items: [
      'OpenAI 兼容层全量接口上线（chat / completions / embeddings / images / audio）',
      '控制台：仪表盘、令牌、充值、用量、分销、设置',
      '管理后台：渠道、模型定价、订单、用户、系统设置',
    ],
  },
]

useSeoMeta({
  title: '更新日志 · GateHub',
  description: 'GateHub 的版本演进记录：计费、路由、商业化与前端能力的关键变更。',
  ogTitle: 'GateHub 更新日志',
  ogDescription: '版本演进与关键变更记录。',
  ogType: 'website',
})

useHead({
  link: [{ rel: 'canonical', href: `${siteUrl}/changelog` }],
})
</script>

<template>
  <div class="mx-auto w-full max-w-3xl px-4 py-12">
    <header>
      <UiBadge tone="primary">CHANGELOG</UiBadge>
      <h1 class="mt-3 text-2xl font-semibold tracking-tight text-text">更新日志</h1>
      <p class="mt-2 text-sm leading-relaxed text-text-2">
        按版本倒序记录。破坏性变更会单独标注迁移方式；价格调整会同步更新价格页的「价格更新时间」。
      </p>
    </header>

    <ol class="mt-8 space-y-6">
      <li v-for="release in releases" :key="release.version" class="relative border-l border-border pl-5">
        <span class="absolute -left-[5px] top-1.5 size-2.5 rounded-full border-2 border-bg bg-primary" aria-hidden="true" />
        <div class="flex flex-wrap items-center gap-2">
          <h2 class="font-mono text-sm font-semibold tabular-nums text-text">{{ release.version }}</h2>
          <UiBadge :tone="release.tone">{{ release.tag }}</UiBadge>
          <span class="font-mono text-[11px] tabular-nums text-text-3">{{ release.date }}</span>
        </div>
        <ul class="mt-2 space-y-1.5">
          <li v-for="item in release.items" :key="item" class="text-sm leading-relaxed text-text-2">
            {{ item }}
          </li>
        </ul>
      </li>
    </ol>

    <div class="mt-10 border-t border-border pt-4">
      <UiButton to="/docs/quickstart" size="sm" variant="outline">查看文档</UiButton>
    </div>
  </div>
</template>