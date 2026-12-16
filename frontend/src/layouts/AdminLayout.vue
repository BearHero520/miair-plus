<template>
  <div class="app-workspace" :class="{ 'is-rail': railMode, 'is-mobile': isMobile }">
    <a class="skip-link" href="#main">跳转到主要内容</a>

    <!-- PC & Tablet iOS Liquid Glass Sidebar / Icon Rail -->
    <aside v-if="!isMobile" class="app-sidebar glass" :class="{ compact: railMode }" aria-label="侧边导航">
      <div class="sidebar-top">
        <router-link to="/dashboard" class="sidebar-brand" aria-label="MiAir Plus 首页">
          <span class="brand-glyph"><n-icon :size="20"><RadioOutline /></n-icon></span>
          <span v-if="!railMode" class="brand-word">MiAir <em>Plus</em></span>
        </router-link>
        <button
          v-if="isDesktop"
          type="button"
          class="rail-toggle"
          :aria-label="collapsed ? '展开侧栏' : '收起侧栏'"
          :title="collapsed ? '展开侧栏' : '收起侧栏'"
          @click="toggleCollapse"
        >
          <n-icon :size="16"><ChevronForwardOutline v-if="collapsed" /><ChevronBackOutline v-else /></n-icon>
        </button>
      </div>

      <div ref="sidebarGroupsRef" class="sidebar-groups">
        <div
          v-show="sidebarPill.ready"
          class="sidebar-active-pill"
          :class="{ animated: sidebarPill.animated }"
          :style="{
            transform: `translate3d(${sidebarPill.x}px, ${sidebarPill.y}px, 0)`,
            width: `${sidebarPill.w}px`,
            height: `${sidebarPill.h}px`,
          }"
          aria-hidden="true"
        />
        <div class="nav-group">
          <span v-if="!railMode" class="nav-group-label">控制</span>
          <nav class="sidebar-nav" aria-label="核心控制导航">
            <router-link v-for="item in primaryNav" :key="item.name" :to="{ name: item.name }" :title="item.label">
              <n-icon :component="item.icon" :size="20" />
              <span v-if="!railMode">{{ item.label }}</span>
              <span v-if="!railMode && item.badge" class="nav-exp-tag">{{ item.badge }}</span>
            </router-link>
          </nav>
        </div>

        <div class="nav-group">
          <span v-if="!railMode" class="nav-group-label">系统</span>
          <nav class="sidebar-nav" aria-label="系统管理导航">
            <router-link v-for="item in systemNav" :key="item.name" :to="{ name: item.name }" :title="item.label">
              <n-icon :component="item.icon" :size="20" />
              <span v-if="!railMode">{{ item.label }}</span>
            </router-link>
          </nav>
        </div>
      </div>

      <div class="sidebar-bottom">
        <button
          v-if="isTablet"
          type="button"
          class="tablet-expand-btn"
          aria-label="展开完整导航菜单"
          title="展开导航"
          @click="showTabletNav = true"
        >
          <n-icon :size="19"><MenuOutline /></n-icon>
        </button>
        <template v-else>
          <span v-if="!railMode" class="sidebar-label">MiAir Plus</span>
          <small>v{{ version }}</small>
        </template>
      </div>
    </aside>

    <!-- Main Content Column -->
    <div class="app-content">
      <header class="app-topbar glass">
        <div class="topbar-left">
          <router-link v-if="isMobile" to="/dashboard" class="mobile-brand" aria-label="MiAir Plus">
            <span class="brand-glyph small"><n-icon :size="16"><RadioOutline /></n-icon></span>
            <span>{{ route.name === 'dashboard' ? 'MiAir Plus' : route.meta.title }}</span>
          </router-link>
          <div v-else class="topbar-crumb">
            <span>MiAir Plus</span>
            <span class="crumb-sep">/</span>
            <strong>{{ route.meta.title }}</strong>
          </div>
        </div>
        <div class="studio-tools">
          <n-button
            quaternary
            circle
            :aria-label="app.dark ? '切换浅色外观' : '切换深色外观'"
            @click="app.theme = app.dark ? 'light' : 'dark'"
          >
            <template #icon><n-icon :component="app.dark ? SunnyOutline : MoonOutline" /></template>
          </n-button>
          <HeaderBar />
        </div>
      </header>

      <main id="main" class="app-main" tabindex="-1">
        <n-alert v-if="updates.info?.update_available" type="info" style="margin-bottom:16px">
          发现新版本 {{ updates.info.latest }}，<router-link to="/about">查看更新</router-link>
        </n-alert>
        <router-view v-slot="{ Component, route: currentRoute }">
          <Transition name="page-flow" mode="out-in">
            <div :key="String(currentRoute.name || currentRoute.path)" class="route-stage">
              <div v-if="currentRoute.name !== 'dashboard'" class="workspace-heading">
                <h1>{{ currentRoute.meta.title }}</h1>
                <p>{{ descriptions[String(currentRoute.name)] }}</p>
              </div>
              <component :is="Component" />
            </div>
          </Transition>
        </router-view>
      </main>
    </div>

    <!-- Tablet Slide-out Glass Drawer (optional full labels on iPad) -->
    <n-drawer v-if="isTablet" v-model:show="showTabletNav" placement="left" :width="260">
      <n-drawer-content title="MiAir Plus" closable>
        <nav class="mobile-more" aria-label="平板完整导航">
          <router-link v-for="item in navigation" :key="item.name" :to="{ name: item.name }" @click="showTabletNav = false">
            <n-icon :component="item.icon" :size="21" />
            <span>{{ item.label }}</span>
          </router-link>
        </nav>
      </n-drawer-content>
    </n-drawer>

    <!-- Mobile Floating iOS Liquid Glass Capsule Tab Bar -->
    <nav v-if="isMobile" ref="mobileNavRef" class="mobile-nav glass" aria-label="主导航">
      <div
        v-show="mobilePill.ready"
        class="mobile-active-pill"
        :class="{ animated: mobilePill.animated }"
        :style="{
          transform: `translate3d(${mobilePill.x}px, ${mobilePill.y}px, 0)`,
          width: `${mobilePill.w}px`,
          height: `${mobilePill.h}px`,
        }"
        aria-hidden="true"
      />
      <router-link v-for="item in mobileNavigation" :key="item.name" :to="{ name: item.name }">
        <n-icon :component="item.icon" :size="21" />
        <span>{{ item.label }}</span>
      </router-link>
      <button
        type="button"
        :class="{ 'is-active': moreActive }"
        :aria-expanded="showMore"
        aria-controls="mobile-more"
        @click="showMore = true"
      >
        <n-icon :component="EllipsisHorizontalOutline" :size="21" />
        <span>更多</span>
      </button>
    </nav>

    <n-drawer v-if="isMobile" v-model:show="showMore" placement="bottom" height="min(360px, 80vh)">
      <n-drawer-content title="更多" closable>
        <nav id="mobile-more" class="mobile-more" aria-label="更多导航">
          <router-link v-for="item in moreNavigation" :key="item.name" :to="{ name: item.name }" @click="showMore = false">
            <n-icon :component="item.icon" :size="21" />
            <span>{{ item.label }}</span>
          </router-link>
        </nav>
      </n-drawer-content>
    </n-drawer>
  </div>
</template>

<script setup lang="ts">
import { useRoute } from 'vue-router'
import { computed, nextTick, reactive, ref, watch, onMounted, onUnmounted } from 'vue'
import { NIcon, NButton, NDrawer, NDrawerContent, NAlert } from 'naive-ui'
import {
  EllipsisHorizontalOutline,
  InformationCircleOutline,
  AlarmOutline,
  GridOutline,
  VolumeHighOutline,
  PersonOutline,
  SettingsOutline,
  DocumentTextOutline,
  SunnyOutline,
  MoonOutline,
  RadioOutline,
  ChevronBackOutline,
  ChevronForwardOutline,
  MenuOutline,
  SparklesOutline,
} from '@vicons/ionicons5'
import { useViewport } from '@/composables/useIsMobile'
import { useAppStore } from '@/stores/app'
import { useUpdateStore } from '@/stores/updates'
import { storage } from '@/utils/storage'
import HeaderBar from './components/HeaderBar.vue'
import { version } from '../../package.json'

const app = useAppStore()
const route = useRoute()
const updates = useUpdateStore()

const sidebarGroupsRef = ref<HTMLElement | null>(null)
const mobileNavRef = ref<HTMLElement | null>(null)
const sidebarPill = reactive({ x: 0, y: 0, w: 0, h: 0, ready: false, animated: false })
const mobilePill = reactive({ x: 0, y: 0, w: 0, h: 0, ready: false, animated: false })

function offsetWithin(el: HTMLElement, ancestor: HTMLElement) {
  let x = 0
  let y = 0
  let cur: HTMLElement | null = el
  while (cur && cur !== ancestor) {
    x += cur.offsetLeft
    y += cur.offsetTop
    cur = cur.offsetParent as HTMLElement | null
  }
  return { x, y, w: el.offsetWidth, h: el.offsetHeight }
}

function measurePill(
  container: HTMLElement | null,
  selector: string,
  pill: { x: number; y: number; w: number; h: number; ready: boolean; animated: boolean },
  allowAnimate: boolean,
) {
  if (!container) {
    pill.ready = false
    return
  }
  const active = container.querySelector<HTMLElement>(selector)
  if (!active) {
    pill.ready = false
    return
  }
  const pos = offsetWithin(active, container)
  const wasReady = pill.ready
  pill.x = pos.x
  pill.y = pos.y
  pill.w = pos.w
  pill.h = pos.h
  pill.ready = true
  if (wasReady && allowAnimate) {
    pill.animated = true
  } else {
    pill.animated = false
    requestAnimationFrame(() => {
      pill.animated = true
    })
  }
}

function syncPills(allowAnimate = true) {
  void nextTick(() => {
    measurePill(sidebarGroupsRef.value, '.sidebar-nav a.router-link-active', sidebarPill, allowAnimate)
    measurePill(mobileNavRef.value, 'a.router-link-active, button.is-active', mobilePill, allowAnimate)
  })
}

let updateTimer: ReturnType<typeof setInterval> | undefined
let resizeObserver: ResizeObserver | null = null
onMounted(() => {
  void updates.automatic()
  updateTimer = setInterval(() => {
    void updates.automatic()
  }, 60 * 60 * 1000)
  syncPills(false)
  if (typeof ResizeObserver !== 'undefined') {
    resizeObserver = new ResizeObserver(() => syncPills(false))
    if (sidebarGroupsRef.value) resizeObserver.observe(sidebarGroupsRef.value)
    if (mobileNavRef.value) resizeObserver.observe(mobileNavRef.value)
  }
})
onUnmounted(() => {
  if (updateTimer) clearInterval(updateTimer)
  resizeObserver?.disconnect()
})

const navigation = [
  { name: 'dashboard', label: '总览', icon: GridOutline, group: 'primary', badge: '' },
  { name: 'devices', label: '音箱', icon: VolumeHighOutline, group: 'primary', badge: '' },
  { name: 'alarms', label: '闹钟', icon: AlarmOutline, group: 'primary', badge: '' },
  { name: 'ai', label: 'AI 问答', icon: SparklesOutline, group: 'primary', badge: '实验' },
  { name: 'account', label: '账号', icon: PersonOutline, group: 'system', badge: '' },
  { name: 'settings', label: '设置', icon: SettingsOutline, group: 'system', badge: '' },
  { name: 'logs', label: '日志', icon: DocumentTextOutline, group: 'system', badge: '' },
  { name: 'about', label: '关于', icon: InformationCircleOutline, group: 'system', badge: '' },
]

const primaryNav = navigation.filter((i) => i.group === 'primary')
const systemNav = navigation.filter((i) => i.group === 'system')

const { isMobile, isTablet, isDesktop } = useViewport()
const collapsed = ref(storage.getItem('miair:rail-collapsed') === '1')
const railMode = computed(() => isTablet.value || (isDesktop.value && collapsed.value))

function toggleCollapse() {
  collapsed.value = !collapsed.value
  storage.setItem('miair:rail-collapsed', collapsed.value ? '1' : '0')
}

const showMore = ref(false)
const showTabletNav = ref(false)
const mobileNavigation = navigation.filter((item) => ['dashboard', 'devices', 'alarms', 'settings'].includes(item.name))
const moreNavigation = navigation.filter((item) => !mobileNavigation.includes(item))
const moreActive = computed(() => moreNavigation.some((item) => item.name === route.name))

watch(() => route.fullPath, () => {
  showMore.value = false
  showTabletNav.value = false
  syncPills(true)
})
watch([isMobile, isTablet, railMode], () => {
  showMore.value = false
  showTabletNav.value = false
  void nextTick(() => {
    if (resizeObserver) {
      resizeObserver.disconnect()
      if (sidebarGroupsRef.value) resizeObserver.observe(sidebarGroupsRef.value)
      if (mobileNavRef.value) resizeObserver.observe(mobileNavRef.value)
    }
    syncPills(false)
    setTimeout(() => syncPills(false), 240)
  })
})

const descriptions: Record<string, string> = {
  about: '项目信息与开发者',
  ai: '实验性 DeepSeek 问答与小爱音箱语音联动',
  alarms: '为日常与假日分别设置提醒',
  devices: '管理音箱与投送名称',
  account: '连接小米账号，选择音箱',
  settings: '投送、音频处理与外观',
  logs: '查看投送记录，定位连接与播放问题',
}
</script>
