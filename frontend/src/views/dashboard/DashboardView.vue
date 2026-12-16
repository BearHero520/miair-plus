<template>
  <div class="dashboard-stage">
    <n-alert v-if="error" type="warning" class="status-error">{{ error }}</n-alert>

    <!-- Flagship iOS Liquid Glass Audio Stage + Live Visualizer -->
    <section class="acoustic-hero glass" :class="{ playing: !!activeSpeaker }" aria-label="实时播放与音频可视化">
      <div class="hero-top">
        <div class="hero-identity">
          <div class="hero-hardware" :class="{ active: !!activeSpeaker }">
            <img
              v-if="heroImageUrl"
              :src="heroImageUrl"
              :alt="activeSpeaker?.dlna_name || '小爱音箱'"
              class="hero-device-img"
            />
            <span v-else class="hero-glyph"><n-icon :size="30"><RadioOutline /></n-icon></span>
            <span v-if="activeSpeaker" class="hero-live-ring" aria-hidden="true"></span>
          </div>
          <div class="hero-copy">
            <div class="hero-badges">
              <span class="stage-kicker" :class="{ live: !!activeSpeaker }"><b></b>{{ heroKicker }}</span>
              <span v-if="activeSpeaker" class="protocol-chip">{{ protocolLabel(activeSpeaker) }}</span>
            </div>
            <h1>{{ heroTitle }}</h1>
            <p class="stage-sub">{{ heroSub }}</p>
          </div>
        </div>

        <div class="hero-actions">
          <n-button secondary :loading="loading" aria-label="刷新总览" @click="refresh">
            <template #icon><n-icon><RefreshOutline /></n-icon></template>
            刷新
          </n-button>
          <router-link v-if="rooms.length" to="/devices" class="stage-cta">管理音箱 →</router-link>
          <router-link v-else to="/account" class="stage-cta">{{ system?.has_account ? '选择音箱 →' : '连接账号 →' }}</router-link>
        </div>
      </div>

      <AudioVisualizer
        :audio="audio"
        :playing="!!activeSpeaker"
        :dark="app.dark"
        :eq-preset="eqPreset"
      />
    </section>

    <!-- Audio Processing & Pipeline Console (FFmpeg DSP + EQ Presets + Bitrate) -->
    <section class="dsp-panel glass" aria-label="音频处理">
      <div class="dsp-header">
        <div class="dsp-title-wrap">
          <h2>音频处理</h2>
          <span class="dsp-meta">
            {{ system?.ffmpeg_available ? 'FFmpeg DSP 已就绪' : '音频组件待检测' }}
            · {{ sampleRateLabel }}
            · MP3 {{ audioBitrate }}k
          </span>
        </div>
        <div class="dsp-toggles">
          <label class="dsp-switch-pill">
            <span>动态响度</span>
            <n-switch
              size="small"
              :value="audioLoudness"
              :loading="savingDsp"
              aria-label="动态响度平衡"
              @update:value="updateLoudness"
            />
          </label>
          <GlassSegmented
            :model-value="audioBitrate"
            :options="bitrateOptions"
            size="sm"
            :disabled="savingDsp"
            aria-label="转码码率"
            @update:model-value="updateBitrate"
          />
        </div>
      </div>

      <div class="eq-grid" role="radiogroup" aria-label="均衡器预设">
        <button
          v-for="item in eqPresets"
          :key="item.value"
          type="button"
          class="eq-card"
          role="radio"
          :aria-checked="eqPreset === item.value"
          :class="{ active: eqPreset === item.value }"
          :disabled="savingDsp"
          @click="updatePreset(item.value)"
        >
          <svg class="eq-curve" viewBox="0 0 64 24" aria-hidden="true">
            <path :d="item.curve" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" />
          </svg>
          <strong>{{ item.label }}</strong>
          <span>{{ item.hint }}</span>
        </button>
      </div>
    </section>

    <!-- Unified 4-cell Frosted System Status Strip -->
    <section class="status-strip glass" aria-label="系统与连接状态">
      <div class="status-cell">
        <span class="cell-label">投送服务</span>
        <strong class="cell-value">
          <span class="status-dot" :class="{ live: connected && state?.dlna_running }"></span>
          {{ !connected ? '连接中' : state?.dlna_running ? '运行中' : '等待配置' }}
        </strong>
      </div>
      <router-link to="/devices" class="status-cell">
        <span class="cell-label">已启用音箱</span>
        <strong class="cell-value">{{ connected ? rooms.length : '—' }} <small>台</small></strong>
      </router-link>
      <router-link to="/account" class="status-cell">
        <span class="cell-label">小米账号</span>
        <strong class="cell-value">
          <span class="status-dot" :class="{ live: !!system?.logged_in }"></span>
          {{ !system ? '读取中' : system.logged_in ? '已连接' : '未连接' }}
        </strong>
      </router-link>
      <div class="status-cell">
        <span class="cell-label">NAS 节点</span>
        <strong class="cell-value">
          {{ system?.hostname || '—' }}
          <small v-if="system?.ffmpeg_available">音频就绪</small>
        </strong>
      </div>
    </section>

    <!-- Hardware Speaker Room Grid (real Xiaomi device photos) -->
    <section v-if="rooms.length" class="stage-rooms" aria-label="我的音箱">
      <div class="section-heading">
        <h2>我的音箱</h2>
        <span class="stage-count">{{ rooms.length }} 台已启用</span>
      </div>
      <div class="stage-grid">
        <router-link
          v-for="speaker in rooms"
          :key="speaker.did"
          to="/devices"
          class="glass speaker-card"
          :class="{ active: isPlaying(speaker) }"
        >
          <div class="speaker-visual">
            <img
              :src="getDeviceImageUrl(speaker.hardware || '')"
              :alt="speaker.dlna_name"
              class="speaker-photo"
              loading="lazy"
            />
          </div>
          <div class="speaker-info">
            <div class="speaker-head">
              <h3>{{ speaker.dlna_name }}</h3>
              <span v-if="isPlaying(speaker)" class="stage-eq" aria-hidden="true"><i></i><i></i><i></i><i></i></span>
              <span v-else class="status-pill">{{ !connected ? '离线' : '待投送' }}</span>
            </div>
            <p class="stage-track">{{ trackLine(speaker) }}</p>
            <div class="speaker-foot">
              <span>{{ isPlaying(speaker) ? protocolLabel(speaker) : 'DLNA / AirPlay' }}</span>
              <span>{{ !connected ? '连接中断' : isPlaying(speaker) ? '播放中' : '已就绪' }}</span>
            </div>
          </div>
        </router-link>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { NAlert, NButton, NIcon, NSwitch, useMessage } from 'naive-ui'
import { RefreshOutline, RadioOutline } from '@vicons/ionicons5'
import AudioVisualizer from '@/components/AudioVisualizer.vue'
import GlassSegmented, { type SegmentedOption } from '@/components/GlassSegmented.vue'
import { useWebSocket, type StatusMessage } from '@/composables/useWebSocket'
import { fetchStatus, saveSettings, type SystemStatus } from '@/api/system'
import { useAppStore } from '@/stores/app'
import { getDeviceImageUrl } from '@/utils/deviceModel'

type RoomSpeaker = StatusMessage['speakers'][number]

const app = useAppStore()
const message = useMessage()
const { connected, status: state, audio } = useWebSocket()

const system = ref<SystemStatus | null>(null)
const loading = ref(false)
const error = ref('')
const savingDsp = ref(false)

const eqPreset = ref('flat')
const audioLoudness = ref(false)
const audioBitrate = ref(192)

const bitrateOptions: SegmentedOption[] = [
  { label: '192k', value: 192 },
  { label: '256k', value: 256 },
  { label: '320k', value: 320 },
]
const eqPresets = [
  { value: 'flat', label: '原声直通', hint: '零染色还原', curve: 'M4 12 L60 12' },
  { value: 'bass', label: '低音增强', hint: '60Hz 澎湃下潜', curve: 'M4 5 C16 5, 22 14, 34 15 C46 16, 52 13, 60 13' },
  { value: 'vocal', label: '人声清晰', hint: '中频贴耳突出', curve: 'M4 15 C16 15, 24 6, 34 6 C44 6, 50 14, 60 14' },
  { value: 'bright', label: '明亮解析', hint: '高频清透细节', curve: 'M4 14 C20 14, 32 12, 44 7 C52 4, 56 5, 60 5' },
  { value: 'night', label: '夜间均衡', hint: '压缩动态护耳', curve: 'M4 16 C16 14, 24 12, 34 12 C44 12, 52 13, 60 14' },
] as const

watch(
  () => state.value,
  (s) => {
    if (!s || savingDsp.value) return
    if (s.audio_eq_preset) eqPreset.value = s.audio_eq_preset
    if (typeof s.audio_loudness === 'boolean') audioLoudness.value = s.audio_loudness
    if (s.audio_bitrate) audioBitrate.value = s.audio_bitrate
  },
)

const rooms = computed(() => state.value?.speakers.filter((s) => s.enabled) || [])
const isPlaying = (s: RoomSpeaker) =>
  connected.value && (s.transport_state === 'PLAYING' || s.airplay_active || !!s.now_playing?.playing)
const activeSpeaker = computed(() => rooms.value.find(isPlaying) || null)

const heroImageUrl = computed(() => {
  const target = activeSpeaker.value || rooms.value[0]
  return target ? getDeviceImageUrl(target.hardware || '') : ''
})

const sampleRateLabel = computed(() => {
  const rate = audio.value?.sample_rate || 44100
  return `${(rate / 1000).toFixed(1)} kHz 立体声`
})

const protocolLabel = (s: RoomSpeaker) => {
  if (s.now_playing?.client) return s.now_playing.client
  if (s.airplay_active || s.now_playing?.source === 'airplay') return 'AirPlay'
  if (s.now_playing?.source === 'dlna') return 'DLNA'
  return 'DLNA / AirPlay'
}

const trackLine = (s: RoomSpeaker) => {
  if (!isPlaying(s)) return s.now_playing?.title || '等待投送'
  const title = s.now_playing?.title || '正在播放'
  return s.now_playing?.artist ? `${title} · ${s.now_playing.artist}` : title
}

const heroKicker = computed(() => {
  if (!connected.value) return '连接状态'
  if (activeSpeaker.value) return '正在播放'
  return rooms.value.length ? '声场已就绪' : '尚未启用音箱'
})

const heroTitle = computed(() => {
  if (!connected.value) return '正在连接投送服务'
  if (activeSpeaker.value) return activeSpeaker.value.now_playing?.title || '正在播放音频'
  return rooms.value.length ? '家里的音箱，随时可投送' : '还没有启用音箱'
})

const heroSub = computed(() => {
  if (!connected.value) return '等待实时状态恢复，请确认服务在线。'
  if (activeSpeaker.value) {
    const artist = activeSpeaker.value.now_playing?.artist
    return artist ? `${artist} · ${activeSpeaker.value.dlna_name}` : activeSpeaker.value.dlna_name
  }
  return rooms.value.length
    ? '在音乐 App 中选择 DLNA 或 AirPlay 即可投送，AirPlay 会自动驱动上方实时频谱。'
    : '连接小米账号后，选择要接收投送的音箱。'
})

async function persistDsp(patch: { audio_eq_preset?: string; audio_loudness?: boolean; audio_bitrate?: number }) {
  savingDsp.value = true
  try {
    await saveSettings(patch)
    message.success('音频处理设置已保存，将在新投送会话中生效')
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '保存失败，请重试')
    await refresh()
  } finally {
    savingDsp.value = false
  }
}

async function updatePreset(next: string) {
  if (eqPreset.value === next || savingDsp.value) return
  eqPreset.value = next
  await persistDsp({ audio_eq_preset: next })
}

async function updateLoudness(next: boolean) {
  if (savingDsp.value) return
  audioLoudness.value = next
  await persistDsp({ audio_loudness: next })
}

async function updateBitrate(next: number) {
  if (audioBitrate.value === next || savingDsp.value) return
  audioBitrate.value = next
  await persistDsp({ audio_bitrate: next })
}

async function refresh() {
  if (loading.value) return
  loading.value = true
  try {
    const data = await fetchStatus()
    system.value = data
    if (data.audio_eq_preset) eqPreset.value = data.audio_eq_preset
    if (typeof data.audio_loudness === 'boolean') audioLoudness.value = data.audio_loudness
    if (data.audio_bitrate) audioBitrate.value = data.audio_bitrate
    error.value = ''
  } catch {
    error.value = '读取状态失败，请检查服务连接。'
  } finally {
    loading.value = false
  }
}

let timer: ReturnType<typeof setInterval>
onMounted(() => {
  void refresh()
  timer = setInterval(() => void refresh(), 15000)
})
onUnmounted(() => clearInterval(timer))
</script>
