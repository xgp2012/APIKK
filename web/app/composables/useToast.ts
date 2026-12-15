/**
 * 极简 Toast（自研，无第三方依赖）
 *
 * 用法：const toast = useToast(); toast.success('已保存')
 * 渲染：app.vue 中的 <UiToast /> 单例容器
 */
export interface ToastItem {
  id: number
  title: string
  description?: string
  tone: 'info' | 'ok' | 'warn' | 'danger'
  /** 毫秒，默认 3200 */
  duration?: number
}

const items = ref<ToastItem[]>([])
let seq = 0

/** 内部：推入一条 toast */
function push(item: Omit<ToastItem, 'id'>): number {
  const id = ++seq
  items.value = [...items.value, { ...item, id }]
  const duration = item.duration ?? 3200
  if (duration > 0 && import.meta.client) {
    setTimeout(() => dismiss(id), duration)
  }
  return id
}

/** 移除一条 toast */
function dismiss(id: number) {
  items.value = items.value.filter(t => t.id !== id)
}

export function useToast() {
  return {
    items: readonly(items),
    dismiss,
    show: (title: string, options: Partial<Omit<ToastItem, 'id' | 'title'>> = {}) =>
      push({ title, tone: options.tone ?? 'info', description: options.description, duration: options.duration }),
    success: (title: string, description?: string) => push({ title, description, tone: 'ok' }),
    error: (title: string, description?: string) => push({ title, description, tone: 'danger' }),
    warn: (title: string, description?: string) => push({ title, description, tone: 'warn' }),
    info: (title: string, description?: string) => push({ title, description, tone: 'info' }),
  }
}