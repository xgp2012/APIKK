<script setup lang="ts">
/**
 * TrendChart —— 趋势图（ECharts 按需引入）
 *
 * - 只在客户端挂载后初始化，避免 SSR 阶段无 DOM 报错
 * - 按需注册 LineChart / Grid / Tooltip / CanvasRenderer，不引入完整 echarts 包
 * - 颜色取自 CSS 变量（--tone-*），深浅色切换时重新读取
 */
interface Props {
  /** 数据点（纵轴） */
  points: number[]
  /** X 轴标签 */
  labels: string[]
  /** 高度 px */
  height?: number
  /** 线条颜色变量名 */
  tone?: 'cyan' | 'violet' | 'amber' | 'emerald' | 'rose'
  /** 单位后缀（tooltip 展示） */
  unit?: string
}

const props = withDefaults(defineProps<Props>(), {
  height: 180,
  tone: 'cyan',
  unit: '',
})

const el = ref<HTMLDivElement | null>(null)
let chart: { setOption: (o: unknown) => void; resize: () => void; dispose: () => void } | null = null

async function render() {
  if (!el.value) return
  const [{ init, use }, { LineChart }, { GridComponent, TooltipComponent, CanvasRenderer }] = await Promise.all([
    import('echarts/core'),
    import('echarts/charts'),
    import('echarts/components'),
  ])
  use([LineChart, GridComponent, TooltipComponent, CanvasRenderer])

  if (!chart) {
    chart = init(el.value, undefined, { renderer: 'canvas' }) as unknown as typeof chart
  }

  const style = getComputedStyle(document.documentElement)
  const line = style.getPropertyValue(`--tone-${props.tone}`).trim() || '#0ea5b7'
  const textColor = style.getPropertyValue('--text-3').trim() || '#8b92a0'
  const borderColor = style.getPropertyValue('--border').trim() || '#e6e8ec'

  chart?.setOption({
    animationDuration: 180,
    grid: { left: 8, right: 8, top: 12, bottom: 20, containLabel: true },
    tooltip: {
      trigger: 'axis',
      backgroundColor: style.getPropertyValue('--surface').trim() || '#fff',
      borderColor,
      borderWidth: 1,
      textStyle: { color: style.getPropertyValue('--text').trim() || '#101114', fontSize: 12 },
      valueFormatter: (value: number) => `${value}${props.unit}`,
    },
    xAxis: {
      type: 'category',
      data: props.labels,
      boundaryGap: false,
      axisLine: { lineStyle: { color: borderColor } },
      axisTick: { show: false },
      axisLabel: { color: textColor, fontSize: 11 },
    },
    yAxis: {
      type: 'value',
      splitLine: { lineStyle: { color: borderColor, type: 'dashed', opacity: 0.6 } },
      axisLabel: { color: textColor, fontSize: 11 },
    },
    series: [
      {
        type: 'line',
        // 工业风：折线不做平滑，读数按线性插值看
        smooth: false,
        data: props.points,
        showSymbol: false,
        lineStyle: { width: 1.5, color: line },
        areaStyle: { color: line, opacity: 0.06 },
      },
    ],
  })
}

onMounted(() => {
  render()
  const onResize = () => chart?.resize()
  window.addEventListener('resize', onResize)
  onBeforeUnmount(() => {
    window.removeEventListener('resize', onResize)
    chart?.dispose()
    chart = null
  })
})

watch(
  () => [props.points, props.labels],
  () => render(),
  { deep: true },
)
</script>

<template>
  <div ref="el" :style="{ height: `${height}px` }" class="w-full" role="img" aria-label="趋势图" />
</template>