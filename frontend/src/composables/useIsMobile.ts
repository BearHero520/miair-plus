import { computed, onBeforeUnmount, readonly, ref, type Ref } from 'vue'

/** 移动端断点 (px): 窄于此值视为移动端 */
export const MOBILE_BREAKPOINT = 701
/** 平板端断点 (px): 介于移动端与桌面端之间 */
export const TABLET_BREAKPOINT = 1080

/**
 * 响应式判断当前是否为窄屏 (移动端)。
 * 组件内调用, 自动在卸载时移除 resize 监听; 断点默认 640px, 可按需覆盖。
 */
export function useIsMobile(breakpoint = 640): Readonly<Ref<boolean>> {
  const isMobile = ref(window.innerWidth < breakpoint)

  function onResize() {
    isMobile.value = window.innerWidth < breakpoint
  }

  window.addEventListener('resize', onResize)
  onBeforeUnmount(() => window.removeEventListener('resize', onResize))

  return readonly(isMobile)
}

/**
 * 三端响应式断点（移动端 / 平板端 / PC 桌面端）。
 */
export function useViewport() {
  const width = ref(window.innerWidth)

  function onResize() {
    width.value = window.innerWidth
  }

  window.addEventListener('resize', onResize)
  onBeforeUnmount(() => window.removeEventListener('resize', onResize))

  const isMobile = computed(() => width.value < MOBILE_BREAKPOINT)
  const isTablet = computed(() => width.value >= MOBILE_BREAKPOINT && width.value < TABLET_BREAKPOINT)
  const isDesktop = computed(() => width.value >= TABLET_BREAKPOINT)

  return { width: readonly(width), isMobile, isTablet, isDesktop }
}
