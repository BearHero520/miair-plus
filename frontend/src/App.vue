<template>
  <n-config-provider :theme="theme" :theme-overrides="overrides" :locale="zhCN" :date-locale="dateZhCN">
    <n-global-style />
    <n-message-provider>
      <n-dialog-provider>
        <router-view />
      </n-dialog-provider>
    </n-message-provider>
  </n-config-provider>
</template>

<script setup lang="ts">
import { computed, watchEffect } from 'vue'
import { NConfigProvider, NGlobalStyle, NMessageProvider, NDialogProvider, darkTheme, zhCN, dateZhCN, type GlobalThemeOverrides } from 'naive-ui'
import { useAppStore } from '@/stores/app'
import '@/styles/island.css'

const app = useAppStore()
const theme = computed(() => (app.dark ? darkTheme : null))
watchEffect(() => {
  document.documentElement.dataset.theme = app.dark ? 'dark' : 'light'
})

const overrides = computed<GlobalThemeOverrides>(() => {
  const dark = app.dark
  const primary = dark ? '#ECEFF5' : '#1B1E24'
  const hover = dark ? '#FFFFFF' : '#313640'
  const pressed = dark ? '#D4D9E3' : '#0E1014'
  const primaryText = dark ? '#121419' : '#FFFFFF'

  return {
    common: {
      primaryColor: primary,
      primaryColorHover: hover,
      primaryColorPressed: pressed,
      primaryColorSuppl: dark ? '#F59E0B' : '#D97706',
      borderRadius: '14px',
      fontFamily: '-apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif',
    },
    Card: {
      borderRadius: '24px',
    },
    Button: {
      borderRadiusMedium: '14px',
      heightMedium: '42px',
      textColorPrimary: primaryText,
      textColorHoverPrimary: primaryText,
      textColorPressedPrimary: primaryText,
      textColorFocusPrimary: primaryText,
    },
    Input: {
      heightMedium: '42px',
      borderRadius: '14px',
      lineHeight: '1.5',
    },
    InternalSelection: {
      heightMedium: '42px',
      borderRadius: '14px',
    },
    Switch: {
      railColorActive: dark ? '#F59E0B' : '#1B1E24',
    },
  }
})
</script>

<style>
html, body, #app { min-height: 100%; margin: 0; }
</style>
