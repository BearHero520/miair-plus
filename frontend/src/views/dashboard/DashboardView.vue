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
          <div v-if="controllableSpeaker" class="hero-transport" role="group" aria-label="播放快捷控制">
            <button
              type="button"
              class="hero-ctl-btn"
              :disabled="controlling"
              :aria-label="isControllablePlaying ? '暂停播放' : '继续播放'"
              @click="sendTransport(isControllablePlaying ? 'pause' : 'play')"
            >
              <svg v-if="isControllablePlaying" viewBox="0 0 16 16" width="14" height="14" fill="currentColor" aria-hidden="true">
                <rect x="3" y="2.5" width="3.5" height="11" rx="1.2" />
                <rect x="9.5" y="2.5" width="3.5" height="11" rx="1.2" />
              </svg>
              <svg v-else viewBox="0 0 16 16" width="14" height="14" fill="currentColor" aria-hidden="true">
                <path d="M4 2.8a.9.9 0 0 1 1.38-.76l8.2 5.2a.9.9 0 0 1 0 1.52l-8.2 5.2A.9.9 0 0 1 4 13.2V2.8Z" />
              </svg>
              <span>{{ isControllablePlaying ? '暂停' : '继续' }}</span>
            </button>
            <button
              type="button"
              class="hero-ctl-btn hero-ctl-stop"
              :disabled="controlling"
              aria-label="停止播放"
              @click="sendTransport('stop')"
            >
              <svg viewBox="0 0 16 16" width="12" height="12" fill="currentColor" aria-hidden="true">
                <rect x="3" y="3" width="10" height="10" rx="2" />
              </svg>
              <span>停止</span>
            </button>
          </div>
          <n-button secondary :loading="loading" aria-label="刷新总览" @click="refresh">
            <template #icon><n-icon><RefreshOutline /></n-icon></template>
            刷新
          </n-button>
          <router-link v-if="rooms.length" to="/devices" class="stage-cta">管理音箱 →</router-link>
          <router-link v-else to="/devices" class="stage-cta">启用音箱 / USB 声卡 →</router-link>
        </div>
      </div>

      <AudioVisualizer
        :audio="audio"
        :playing="!!activeSpeaker"
        :dark="app.dark"
        :eq-preset="eqPreset"
        :eq-bands="eqBands"
      />

      <div class="sleep-bar" aria-label="睡眠定时关闭">
        <div class="sleep-left">
          <span class="sleep-icon" :class="{ live: sleepActive }" aria-hidden="true">
            <svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79Z" />
            </svg>
          </span>
          <strong>睡眠定时</strong>
          <span class="sleep-countdown" :class="{ live: sleepActive }">
            {{ sleepActive ? `${sleepCountdownText} 后自动停止` : '到点自动停止所有播放' }}
          </span>
        </div>
        <GlassSegmented
          :model-value="sleepSelectedMinutes"
          :options="sleepOptions"
          size="sm"
          :disabled="savingSleep"
          aria-label="选择睡眠定时时长"
          @update:model-value="updateSleepTimer"
        />
      </div>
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
            <path :d="item.value === 'custom' ? customMiniCurve : item.curve" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" />
          </svg>
          <strong>{{ item.label }}</strong>
          <span>{{ item.value === 'custom' ? customHint : item.hint }}</span>
        </button>
      </div>

      <!-- Expandable 5-Band Custom Equalizer Studio & Saved Profiles -->
      <div class="eq-collapse" :class="{ open: eqPreset === 'custom' }">
        <div class="eq-collapse-inner">
          <div class="eq-custom-panel" aria-label="自定义 5 段均衡器">
            <div class="eq-custom-head">
              <div class="eq-custom-title">
                <strong>5 段参数均衡器</strong>
                <span>拖动滑块实时生效（±12 dB），支持保存多个听音方案</span>
              </div>
              <div class="eq-custom-actions">
                <button type="button" class="eq-mini-btn" @click="resetCustomBands">归零</button>
              </div>
            </div>

            <!-- Live Smooth Frequency Response SVG Curve -->
            <div class="eq-curve-box" aria-hidden="true">
              <svg viewBox="0 0 500 96" preserveAspectRatio="none" class="eq-response-svg">
                <defs>
                  <linearGradient id="eqAreaGrad" x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stop-color="var(--acoustic)" stop-opacity="0.28" />
                    <stop offset="100%" stop-color="var(--acoustic)" stop-opacity="0.01" />
                  </linearGradient>
                </defs>
                <line x1="0" y1="16" x2="500" y2="16" class="eq-grid-line" />
                <line x1="0" y1="48" x2="500" y2="48" class="eq-grid-zero" />
                <line x1="0" y1="80" x2="500" y2="80" class="eq-grid-line" />
                <path :d="customAreaPath" fill="url(#eqAreaGrad)" />
                <path :d="customCurvePath" fill="none" stroke="var(--acoustic)" stroke-width="2.5" vector-effect="non-scaling-stroke" stroke-linecap="round" stroke-linejoin="round" />
              </svg>
              <span
                v-for="(pt, idx) in customCurvePoints"
                :key="idx"
                class="eq-node-pin"
                :style="{ left: `${(pt.x / 500) * 100}%`, top: `${(pt.y / 96) * 100}%` }"
              ></span>
              <span class="eq-axis-top">+12 dB</span>
              <span class="eq-axis-mid">0 dB</span>
              <span class="eq-axis-bot">-12 dB</span>
            </div>

            <!-- 5 Band Sliders -->
            <div class="eq-sliders">
              <div v-for="(band, idx) in eqBandMeta" :key="band.freq" class="eq-band-col">
                <span class="eq-band-db" :class="{ pos: eqBands[idx] > 0, neg: eqBands[idx] < 0 }">
                  {{ formatDb(eqBands[idx]) }}
                </span>
                <div class="eq-slider-track">
                  <input
                    type="range"
                    min="-12"
                    max="12"
                    step="0.5"
                    :value="eqBands[idx]"
                    :aria-label="`${band.freq} ${band.name} 增益`"
                    class="eq-range"
                    @input="onBandInput(idx, ($event.target as HTMLInputElement).value)"
                  />
                </div>
                <strong class="eq-band-freq">{{ band.freq }}</strong>
                <small class="eq-band-name">{{ band.name }}</small>
              </div>
            </div>

            <!-- Saved Custom EQ Schemes -->
            <div class="eq-profiles-bar">
              <div class="eq-profiles-list">
                <span class="eq-profiles-label">我的方案</span>
                <span v-if="!eqProfiles.length" class="eq-profiles-empty">暂未保存方案，调好后可在右侧命名保存</span>
                <div
                  v-for="prof in eqProfiles"
                  :key="prof.id"
                  class="eq-profile-chip"
                  :class="{ active: activeProfileId === prof.id }"
                >
                  <button type="button" class="eq-profile-apply" @click="applyProfile(prof)">
                    {{ prof.name }}
                  </button>
                  <button
                    type="button"
                    class="eq-profile-del"
                    :aria-label="`删除方案 ${prof.name}`"
                    @click.stop="deleteProfile(prof.id)"
                  >
                    ×
                  </button>
                </div>
              </div>
              <form class="eq-save-form" @submit.prevent="saveCurrentProfile">
                <input
                  v-model="newProfileName"
                  type="text"
                  maxlength="24"
                  placeholder="方案名（如 客厅影院）"
                  class="eq-save-input"
                  aria-label="新均衡器方案名称"
                />
                <button type="submit" class="eq-save-btn" :disabled="!newProfileName.trim() || savingDsp">
                  存为方案
                </button>
              </form>
            </div>
          </div>
        </div>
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

    <!-- Whole-Home Multi-Room Playback Card -->
    <section v-if="rooms.length" class="multiroom-panel glass" aria-label="全屋播放">
      <div class="mr-head">
        <div class="mr-title-wrap">
          <h2>全屋播放</h2>
          <span class="mr-pill" :class="{ live: multiRoomActive }">
            <b></b>
            {{
              multiRoomActive
                ? `已联动 ${multiRoomSelectedRooms.length} 台`
                : multiRoomEnabled
                  ? '请至少选择 2 台音箱'
                  : '未开启'
            }}
          </span>
        </div>
        <div class="mr-actions">
          <button
            v-if="rooms.length >= 2"
            type="button"
            class="eq-mini-btn"
            :disabled="savingMultiRoom"
            @click="selectAllMultiRoom"
          >
            全选
          </button>
          <button
            v-if="multiRoomSpeakers.length"
            type="button"
            class="eq-mini-btn"
            :disabled="savingMultiRoom"
            @click="clearMultiRoom"
          >
            清空
          </button>
          <button
            v-if="rooms.length >= 2"
            type="button"
            class="eq-mini-btn"
            :class="{ active: showDelayControls }"
            @click="showDelayControls = !showDelayControls"
          >
            延迟与码率
          </button>
          <button
            v-if="rooms.length >= 2"
            type="button"
            class="eq-mini-btn mr-cal-btn"
            :class="{ active: calibrationActive }"
            :disabled="calibrating || (!calibrationActive && multiRoomSelectedRooms.length < 2)"
            @click="toggleCalibration"
          >
            <span v-if="calibrationActive" class="mr-cal-dot" aria-hidden="true"></span>
            {{ calibrating ? '准备中…' : calibrationActive ? '停止校准' : '节拍校准' }}
          </button>
          <button
            v-if="multiRoomActive && anyMultiRoomPlaying"
            type="button"
            class="eq-mini-btn mr-stop-btn"
            :disabled="stoppingMultiRoom"
            @click="stopAllMultiRoom"
          >
            {{ stoppingMultiRoom ? '停止中…' : '一键全停' }}
          </button>
          <n-switch
            :value="multiRoomEnabled"
            :disabled="rooms.length < 2 || savingMultiRoom"
            aria-label="开启全屋播放"
            @update:value="toggleMultiRoomEnabled"
          />
        </div>
      </div>

      <div v-if="rooms.length < 2" class="mr-empty-tip">
        <span>当前仅启用了 {{ rooms.length }} 台音箱，全屋播放需要至少 2 台已启用音箱。</span>
        <router-link to="/devices">前往「音箱」启用更多 →</router-link>
      </div>

      <template v-else>
        <div class="mr-cal-collapse" :class="{ open: calibrationActive }">
          <div class="mr-cal-collapse-inner">
            <div class="mr-cal-banner" role="status">
              <div class="mr-cal-text">
                <strong>节拍校准播放中（4 拍循环「叮—哒—哒—哒」）</strong>
                <span>听见回声时，把<strong>先出声音箱</strong>（如有线声卡或 5G 音箱）的延迟滑块往右拖，直至合为一声；调整无线音箱后将自动重播对齐。</span>
              </div>
              <button
                type="button"
                class="eq-mini-btn"
                :disabled="calibrating"
                @click="replayCalibration(false)"
              >
                重播对齐
              </button>
            </div>
          </div>
        </div>

        <div class="mr-grid" role="group" aria-label="选择参与全屋播放的音箱">
          <div
            v-for="sp in rooms"
            :key="sp.did"
            class="mr-card-wrap"
            :class="{ selected: isInMultiRoom(sp.did), playing: isPlaying(sp) }"
          >
            <button
              type="button"
              class="mr-card"
              :aria-pressed="isInMultiRoom(sp.did)"
              :disabled="savingMultiRoom"
              @click="toggleMultiRoomSpeaker(sp.did)"
            >
              <div class="mr-card-thumb">
                <img v-if="getDeviceImageUrl(sp.hardware || '')" :src="getDeviceImageUrl(sp.hardware || '')" :alt="sp.dlna_name" />
                <n-icon v-else-if="sp.type === 'local'" :size="20"><HardwareChipOutline /></n-icon>
                <n-icon v-else :size="20"><RadioOutline /></n-icon>
              </div>
              <div class="mr-card-copy">
                <strong>{{ sp.dlna_name }}</strong>
                <span>
                  {{
                    isPlaying(sp)
                      ? '正在播放'
                      : sp.type === 'local'
                        ? '有线声卡 · 无损 PCM'
                        : '已就绪'
                  }}{{ sp.type !== 'local' && speakerBitrate(sp) > 0 ? ` · ${speakerBitrate(sp)}k` : '' }}
                </span>
              </div>
              <span class="mr-check" aria-hidden="true">
                <svg v-if="isInMultiRoom(sp.did)" viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
                  <path d="M3.2 8.4 6.5 11.6 12.8 4.8" />
                </svg>
              </span>
            </button>
            <div class="mr-vol-row" @click.stop>
              <span class="mr-vol-label">音量</span>
              <input
                type="range"
                min="0"
                max="100"
                step="1"
                :value="speakerVolume(sp)"
                :aria-label="`${sp.dlna_name} 独立音量`"
                class="mr-vol-range"
                @input="onSpeakerVolumeInput(sp.did, ($event.target as HTMLInputElement).value)"
              />
              <span class="mr-vol-val">{{ speakerVolume(sp) }}%</span>
            </div>
            <div v-if="showSpeakerTuneRows(sp)" class="mr-delay-row" @click.stop>
              <span class="mr-vol-label">延迟</span>
              <input
                type="range"
                min="0"
                max="3000"
                step="25"
                :value="speakerDelay(sp)"
                :aria-label="`${sp.dlna_name} 全屋同步延迟`"
                class="mr-vol-range mr-delay-range"
                @input="onSpeakerDelayInput(sp, ($event.target as HTMLInputElement).value)"
              />
              <span class="mr-delay-val">{{ speakerDelay(sp) }}ms</span>
              <button
                v-if="speakerDelay(sp) > 0"
                type="button"
                class="mr-delay-reset"
                title="重置延迟为 0 ms"
                :aria-label="`重置 ${sp.dlna_name} 延迟`"
                @click="resetSpeakerDelay(sp)"
              >
                ×
              </button>
            </div>
            <div v-if="showSpeakerTuneRows(sp)" class="mr-bitrate-row" @click.stop>
              <span class="mr-vol-label">码率</span>
              <span v-if="sp.type === 'local'" class="mr-pcm-tag">无损 PCM 直出</span>
              <div v-else class="mr-bitrate-pills" role="group" :aria-label="`${sp.dlna_name} 专属码率`">
                <button
                  v-for="opt in speakerBitrateOptions"
                  :key="opt.value"
                  type="button"
                  class="mr-br-chip"
                  :class="{ active: speakerBitrate(sp) === opt.value }"
                  :disabled="savingBitrate[sp.did]"
                  @click="updateSpeakerBitrate(sp, opt.value)"
                >
                  {{ opt.label }}
                </button>
              </div>
            </div>
          </div>
        </div>
        <p class="mr-foot">
          开启后自动启用齐步发车门闩与抗抖动大缓冲；可点「延迟与码率」为强设备单独设 320k、为 2.4G 弱设备设 128k（全屋按需分档编码、统一对齐发车），混用有线 / 5G / 2.4G 时点「节拍校准」向右微调先出声音箱即可。
        </p>
      </template>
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
              v-if="getDeviceImageUrl(speaker.hardware || '')"
              :src="getDeviceImageUrl(speaker.hardware || '')"
              :alt="speaker.dlna_name"
              class="speaker-photo"
              loading="lazy"
            />
            <n-icon v-else :size="26" class="speaker-local-icon"><HardwareChipOutline /></n-icon>
          </div>
          <div class="speaker-info">
            <div class="speaker-head">
              <h3>{{ speaker.dlna_name }}</h3>
              <div class="speaker-tags">
                <span v-if="multiRoomActive && isInMultiRoom(speaker.did)" class="mr-member-tag">全屋</span>
                <span v-if="isPlaying(speaker)" class="stage-eq" aria-hidden="true"><i></i><i></i><i></i><i></i></span>
                <span v-else class="status-pill">{{ !connected ? '离线' : '待投送' }}</span>
              </div>
            </div>
            <p class="stage-track">{{ trackLine(speaker) }}</p>
            <div class="speaker-foot">
              <span>{{ isPlaying(speaker) ? protocolLabel(speaker) : speaker.type === 'local' ? 'USB 直出 · 多协议' : 'DLNA / AirPlay' }}</span>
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
import { RefreshOutline, RadioOutline, HardwareChipOutline } from '@vicons/ionicons5'
import AudioVisualizer from '@/components/AudioVisualizer.vue'
import GlassSegmented, { type SegmentedOption } from '@/components/GlassSegmented.vue'
import { useWebSocket, type StatusMessage } from '@/composables/useWebSocket'
import { fetchStatus, saveSettings, setSleepTimer, startMultiRoomCalibration, stopMultiRoom, stopMultiRoomCalibration, type EQProfile, type MultiRoomConfig, type SleepTimerState, type SystemStatus } from '@/api/system'
import { controlSpeaker, setSpeakerBitrate, setSpeakerDelay, setSpeakerVolume } from '@/api/speakers'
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
const eqBands = ref<number[]>([0, 0, 0, 0, 0])
const eqProfiles = ref<EQProfile[]>([])
const newProfileName = ref('')
const audioLoudness = ref(false)
const audioBitrate = ref(192)
const multiRoomEnabled = ref(false)
const multiRoomSpeakers = ref<string[]>([])
const savingMultiRoom = ref(false)
const stoppingMultiRoom = ref(false)
const calibrationActive = ref(false)
const calibrating = ref(false)
const showDelayControls = ref(false)
const controlling = ref(false)
const savingSleep = ref(false)
const sleepEndsAtMs = ref(0)
const sleepDurationMin = ref(0)
const nowTick = ref(Date.now())
const localVolumes = ref<Record<string, number>>({})
const localDelays = ref<Record<string, number>>({})
const localBitrates = ref<Record<string, number>>({})
const savingBitrate = ref<Record<string, boolean>>({})
const speakerBitrateOptions = [
  { label: '全局', value: 0 },
  { label: '128k', value: 128 },
  { label: '192k', value: 192 },
  { label: '256k', value: 256 },
  { label: '320k', value: 320 },
] as const
const volTimers = new Map<string, ReturnType<typeof setTimeout>>()
const delayTimers = new Map<string, ReturnType<typeof setTimeout>>()
let calRestartTimer: ReturnType<typeof setTimeout> | undefined
let bandSaveTimer: ReturnType<typeof setTimeout> | undefined

const sleepOptions: SegmentedOption[] = [
  { label: '关闭', value: 0 },
  { label: '15分', value: 15 },
  { label: '30分', value: 30 },
  { label: '60分', value: 60 },
]

const eqBandMeta = [
  { freq: '60Hz', name: '超低音' },
  { freq: '230Hz', name: '低频' },
  { freq: '910Hz', name: '中频' },
  { freq: '3.6kHz', name: '中高音' },
  { freq: '14kHz', name: '高音' },
] as const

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
  { value: 'custom', label: '自定义', hint: '5 段手动调音', curve: 'M4 12 L60 12' },
] as const

function normalizeBands(inBands?: number[]): number[] {
  const out = [0, 0, 0, 0, 0]
  if (!Array.isArray(inBands)) return out
  for (let i = 0; i < 5 && i < inBands.length; i++) {
    const v = Number(inBands[i])
    out[i] = Number.isFinite(v) ? Math.max(-12, Math.min(12, Math.round(v * 2) / 2)) : 0
  }
  return out
}

function bandsEqual(a: number[], b: number[]): boolean {
  if (a.length !== 5 || b.length !== 5) return false
  for (let i = 0; i < 5; i++) {
    if (Math.abs(a[i] - b[i]) > 0.01) return false
  }
  return true
}

const activeProfileId = computed(() => {
  if (eqPreset.value !== 'custom') return ''
  const hit = eqProfiles.value.find((p) => bandsEqual(normalizeBands(p.bands), eqBands.value))
  return hit ? hit.id : ''
})

const customHint = computed(() => {
  const hit = eqProfiles.value.find((p) => p.id === activeProfileId.value)
  return hit ? `方案 · ${hit.name}` : '5 段手动调音'
})

function buildSmoothPath(pts: { x: number; y: number }[]): string {
  if (!pts.length) return ''
  let d = `M ${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`
  for (let i = 0; i < pts.length - 1; i++) {
    const p0 = pts[Math.max(0, i - 1)]
    const p1 = pts[i]
    const p2 = pts[i + 1]
    const p3 = pts[Math.min(pts.length - 1, i + 2)]
    const cp1x = p1.x + (p2.x - p0.x) / 6
    const cp1y = p1.y + (p2.y - p0.y) / 6
    const cp2x = p2.x - (p3.x - p1.x) / 6
    const cp2y = p2.y - (p3.y - p1.y) / 6
    d += ` C ${cp1x.toFixed(1)} ${cp1y.toFixed(1)}, ${cp2x.toFixed(1)} ${cp2y.toFixed(1)}, ${p2.x.toFixed(1)} ${p2.y.toFixed(1)}`
  }
  return d
}

const customCurvePoints = computed(() =>
  eqBands.value.map((g, i) => ({
    x: 40 + i * 105,
    y: 48 - (g / 12) * 32,
  })),
)

const customCurvePath = computed(() => buildSmoothPath(customCurvePoints.value))

const customAreaPath = computed(() => {
  const pts = customCurvePoints.value
  return `${customCurvePath.value} L ${pts[pts.length - 1].x.toFixed(1)} 92 L ${pts[0].x.toFixed(1)} 92 Z`
})

const customMiniCurve = computed(() => {
  const pts = eqBands.value.map((g, i) => ({
    x: 4 + i * 14,
    y: 12 - (g / 12) * 7.5,
  }))
  return buildSmoothPath(pts)
})

function formatDb(v: number): string {
  if (Math.abs(v) < 0.05) return '0.0 dB'
  return `${v > 0 ? '+' : ''}${v.toFixed(1)} dB`
}

watch(
  () => state.value,
  (s) => {
    if (!s || savingDsp.value || bandSaveTimer) return
    if (s.audio_eq_preset) eqPreset.value = s.audio_eq_preset
    if (Array.isArray(s.audio_eq_bands) && s.audio_eq_bands.length === 5) eqBands.value = normalizeBands(s.audio_eq_bands)
    if (Array.isArray(s.audio_eq_profiles)) eqProfiles.value = s.audio_eq_profiles
    if (typeof s.audio_loudness === 'boolean') audioLoudness.value = s.audio_loudness
    if (s.audio_bitrate) audioBitrate.value = s.audio_bitrate
    if (s.multi_room && !savingMultiRoom.value) {
      multiRoomEnabled.value = Boolean(s.multi_room.enabled)
      multiRoomSpeakers.value = Array.isArray(s.multi_room.speakers) ? [...s.multi_room.speakers] : []
    }
    if (typeof s.calibration_active === 'boolean' && !calibrating.value) {
      calibrationActive.value = s.calibration_active
    }
    if (s.sleep_timer && !savingSleep.value) {
      applySleepState(s.sleep_timer)
    }
  },
)

const rooms = computed(() => state.value?.speakers.filter((s) => s.enabled) || [])
const isPlaying = (s: RoomSpeaker) =>
  connected.value && (s.transport_state === 'PLAYING' || s.airplay_active || !!s.now_playing?.playing)
const activeSpeaker = computed(() => rooms.value.find(isPlaying) || null)
const controllableSpeaker = computed(
  () => activeSpeaker.value || rooms.value.find((s) => connected.value && s.transport_state === 'PAUSED_PLAYBACK') || null,
)
const isControllablePlaying = computed(() => Boolean(controllableSpeaker.value && isPlaying(controllableSpeaker.value)))

function applySleepState(st?: SleepTimerState) {
  if (st?.active && st.ends_at) {
    const ms = Date.parse(st.ends_at)
    if (Number.isFinite(ms) && ms > Date.now()) {
      sleepEndsAtMs.value = ms
      sleepDurationMin.value = st.duration_minutes || 0
      return
    }
  }
  sleepEndsAtMs.value = 0
  sleepDurationMin.value = 0
}

const sleepRemainingSec = computed(() => {
  if (!sleepEndsAtMs.value) return 0
  return Math.max(0, Math.ceil((sleepEndsAtMs.value - nowTick.value) / 1000))
})
const sleepActive = computed(() => sleepRemainingSec.value > 0)
const sleepSelectedMinutes = computed(() => {
  if (!sleepActive.value) return 0
  return [15, 30, 60].includes(sleepDurationMin.value) ? sleepDurationMin.value : 0
})
const sleepCountdownText = computed(() => {
  const sec = sleepRemainingSec.value
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = sec % 60
  const pad = (n: number) => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${pad(m)}:${pad(s)}`
})

async function sendTransport(action: 'play' | 'pause' | 'stop') {
  const target = controllableSpeaker.value
  if (!target || controlling.value) return
  controlling.value = true
  try {
    await controlSpeaker(target.did, action)
    const label = action === 'pause' ? '已暂停播放' : action === 'play' ? '已恢复播放' : '已停止播放'
    message.success(multiRoomActive.value && isInMultiRoom(target.did) ? `${label}（全屋同步）` : label)
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '播控指令失败')
  } finally {
    controlling.value = false
  }
}

async function updateSleepTimer(minutes: number) {
  if (savingSleep.value) return
  savingSleep.value = true
  try {
    const res = await setSleepTimer(minutes)
    applySleepState(res.sleep_timer)
    message.success(minutes > 0 ? `睡眠定时已设为 ${minutes} 分钟后自动停止` : '睡眠定时已关闭')
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '睡眠定时设置失败')
  } finally {
    savingSleep.value = false
  }
}

const isInMultiRoom = (did: string) => multiRoomSpeakers.value.includes(did)
const multiRoomSelectedRooms = computed(() => rooms.value.filter((s) => isInMultiRoom(s.did)))
const multiRoomActive = computed(() => multiRoomEnabled.value && multiRoomSelectedRooms.value.length >= 2)
const anyMultiRoomPlaying = computed(() => multiRoomSelectedRooms.value.some(isPlaying))

async function persistMultiRoom(next: MultiRoomConfig, toast?: string) {
  savingMultiRoom.value = true
  try {
    const res = await saveSettings({ multi_room: next })
    if (res?.multi_room) {
      multiRoomEnabled.value = Boolean(res.multi_room.enabled)
      multiRoomSpeakers.value = Array.isArray(res.multi_room.speakers) ? [...res.multi_room.speakers] : []
    }
    if (toast) message.success(toast)
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '全屋播放保存失败')
    await refresh()
  } finally {
    savingMultiRoom.value = false
  }
}

async function toggleMultiRoomEnabled(val: boolean) {
  let speakers = [...multiRoomSpeakers.value].filter((did) => rooms.value.some((r) => r.did === did))
  if (val && speakers.length < 2) {
    speakers = rooms.value.map((r) => r.did)
  }
  multiRoomEnabled.value = val
  multiRoomSpeakers.value = speakers
  await persistMultiRoom(
    { enabled: val, speakers },
    val ? `全屋播放已开启，已联动 ${speakers.length} 台音箱` : '全屋播放已关闭',
  )
}

async function toggleMultiRoomSpeaker(did: string) {
  const exists = multiRoomSpeakers.value.includes(did)
  const next = exists
    ? multiRoomSpeakers.value.filter((id) => id !== did)
    : [...multiRoomSpeakers.value, did]
  multiRoomSpeakers.value = next
  const enabled = multiRoomEnabled.value && next.length >= 2
  multiRoomEnabled.value = enabled
  await persistMultiRoom(
    { enabled, speakers: next },
    enabled ? `全屋成员已更新（${next.length} 台）` : undefined,
  )
}

async function selectAllMultiRoom() {
  const all = rooms.value.map((r) => r.did)
  multiRoomSpeakers.value = all
  await persistMultiRoom(
    { enabled: multiRoomEnabled.value, speakers: all },
    `已全选 ${all.length} 台音箱`,
  )
}

async function clearMultiRoom() {
  multiRoomSpeakers.value = []
  multiRoomEnabled.value = false
  await persistMultiRoom(
    { enabled: false, speakers: [] },
    '已清空全屋播放成员',
  )
}

async function stopAllMultiRoom() {
  if (stoppingMultiRoom.value) return
  stoppingMultiRoom.value = true
  try {
    const res = await stopMultiRoom()
    calibrationActive.value = false
    message.info(`已发送停止指令至 ${res.stopped || multiRoomSelectedRooms.value.length} 台音箱`)
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '一键停止失败')
  } finally {
    stoppingMultiRoom.value = false
  }
}

async function toggleCalibration() {
  if (calibrating.value) return
  if (calibrationActive.value) {
    calibrating.value = true
    if (calRestartTimer) {
      clearTimeout(calRestartTimer)
      calRestartTimer = undefined
    }
    try {
      await stopMultiRoomCalibration()
      calibrationActive.value = false
      message.info('已停止节拍校准')
    } catch (e: any) {
      message.error(e?.response?.data?.detail || '停止校准失败')
    } finally {
      calibrating.value = false
    }
    return
  }
  showDelayControls.value = true
  await replayCalibration()
}

async function replayCalibration(silent = false) {
  if (calibrating.value) return
  calibrating.value = true
  try {
    const res = await startMultiRoomCalibration()
    calibrationActive.value = Boolean(res.calibration_active ?? true)
    if (!silent) {
      message.success(res.message || `已在 ${res.started} 台音箱同步播放节拍校准音`)
    }
  } catch (e: any) {
    calibrationActive.value = false
    message.error(e?.response?.data?.detail || '启动节拍校准失败')
  } finally {
    calibrating.value = false
  }
}

function speakerDelay(sp: RoomSpeaker): number {
  const local = localDelays.value[sp.did]
  if (typeof local === 'number') return local
  return typeof sp.delay_ms === 'number' ? sp.delay_ms : 0
}

function speakerBitrate(sp: RoomSpeaker): number {
  const local = localBitrates.value[sp.did]
  if (typeof local === 'number') return local
  return typeof sp.bitrate === 'number' ? sp.bitrate : 0
}

function showSpeakerTuneRows(sp: RoomSpeaker): boolean {
  return showDelayControls.value || calibrationActive.value || speakerDelay(sp) > 0 || speakerBitrate(sp) > 0
}

async function updateSpeakerBitrate(sp: RoomSpeaker, br: number) {
  if (savingBitrate.value[sp.did] || speakerBitrate(sp) === br) return
  localBitrates.value = { ...localBitrates.value, [sp.did]: br }
  savingBitrate.value = { ...savingBitrate.value, [sp.did]: true }
  try {
    await setSpeakerBitrate(sp.did, br)
    message.success(
      br === 0
        ? `「${sp.dlna_name}」已恢复跟随全局码率（新会话生效）`
        : `「${sp.dlna_name}」专属码率已设为 ${br}k（新会话生效）`,
    )
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '专属码率保存失败')
  } finally {
    savingBitrate.value = { ...savingBitrate.value, [sp.did]: false }
    const next = { ...localBitrates.value }
    delete next[sp.did]
    localBitrates.value = next
  }
}

function onSpeakerDelayInput(sp: RoomSpeaker, raw: string) {
  const snapped = Math.max(0, Math.min(3000, Math.round((Number(raw) || 0) / 25) * 25))
  localDelays.value = { ...localDelays.value, [sp.did]: snapped }
  const prev = delayTimers.get(sp.did)
  if (prev) clearTimeout(prev)
  delayTimers.set(
    sp.did,
    setTimeout(async () => {
      delayTimers.delete(sp.did)
      try {
        await setSpeakerDelay(sp.did, snapped, sp.type === 'local' ? false : undefined)
        if (calibrationActive.value && sp.type !== 'local') {
          if (calRestartTimer) clearTimeout(calRestartTimer)
          calRestartTimer = setTimeout(() => {
            calRestartTimer = undefined
            if (calibrationActive.value) void replayCalibration(true)
          }, 700)
        }
      } catch (e: any) {
        message.error(e?.response?.data?.detail || '延迟微调保存失败')
      } finally {
        const next = { ...localDelays.value }
        delete next[sp.did]
        localDelays.value = next
      }
    }, 220),
  )
}

function resetSpeakerDelay(sp: RoomSpeaker) {
  onSpeakerDelayInput(sp, '0')
}

function speakerVolume(sp: RoomSpeaker): number {
  const local = localVolumes.value[sp.did]
  if (typeof local === 'number') return local
  return typeof sp.volume === 'number' ? sp.volume : 40
}

function onSpeakerVolumeInput(did: string, raw: string) {
  const vol = Math.max(0, Math.min(100, Math.round(Number(raw) || 0)))
  localVolumes.value = { ...localVolumes.value, [did]: vol }
  const prev = volTimers.get(did)
  if (prev) clearTimeout(prev)
  volTimers.set(
    did,
    setTimeout(async () => {
      volTimers.delete(did)
      try {
        await setSpeakerVolume(did, vol)
      } catch (e: any) {
        message.error(e?.response?.data?.detail || '音量调节失败')
      } finally {
        const next = { ...localVolumes.value }
        delete next[did]
        localVolumes.value = next
      }
    }, 180),
  )
}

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
  if (s.now_playing?.source === 'miplay') return '小米妙播'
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
    ? '在手机中选择 DLNA、AirPlay 或小米妙播即可投送，AirPlay 与本机声卡会自动驱动上方实时频谱。'
    : '插入 USB 声卡或连接小米账号，启用第一台投送音箱。'
})

async function persistDsp(
  patch: {
    audio_eq_preset?: string
    audio_eq_bands?: number[]
    audio_eq_profiles?: EQProfile[]
    audio_loudness?: boolean
    audio_bitrate?: number
  },
  toast = '音频处理已实时生效',
) {
  savingDsp.value = true
  try {
    await saveSettings(patch)
    if (toast) message.success(toast)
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
  const payload: { audio_eq_preset: string; audio_eq_bands?: number[] } = { audio_eq_preset: next }
  if (next === 'custom') payload.audio_eq_bands = [...eqBands.value]
  await persistDsp(payload, next === 'custom' ? '' : '均衡器已实时生效')
}

function onBandInput(idx: number, raw: string) {
  const val = Math.max(-12, Math.min(12, Math.round(Number(raw) * 2) / 2))
  const next = [...eqBands.value]
  next[idx] = Number.isFinite(val) ? val : 0
  eqBands.value = next
  eqPreset.value = 'custom'
  if (bandSaveTimer) clearTimeout(bandSaveTimer)
  bandSaveTimer = setTimeout(() => {
    bandSaveTimer = undefined
    void persistDsp({ audio_eq_preset: 'custom', audio_eq_bands: [...eqBands.value] }, '')
  }, 180)
}

async function resetCustomBands() {
  eqBands.value = [0, 0, 0, 0, 0]
  eqPreset.value = 'custom'
  await persistDsp({ audio_eq_preset: 'custom', audio_eq_bands: [0, 0, 0, 0, 0] }, '自定义均衡器已归零')
}

async function applyProfile(prof: EQProfile) {
  eqBands.value = normalizeBands(prof.bands)
  eqPreset.value = 'custom'
  await persistDsp(
    { audio_eq_preset: 'custom', audio_eq_bands: [...eqBands.value] },
    `已切换至方案「${prof.name}」`,
  )
}

async function saveCurrentProfile() {
  const name = newProfileName.value.trim()
  if (!name) return
  const existingIdx = eqProfiles.value.findIndex((p) => p.name === name)
  const nextProfiles = [...eqProfiles.value]
  if (existingIdx >= 0) {
    nextProfiles[existingIdx] = { ...nextProfiles[existingIdx], bands: [...eqBands.value] }
  } else {
    if (nextProfiles.length >= 12) {
      message.warning('最多保存 12 个自定义方案，请先删除旧方案')
      return
    }
    nextProfiles.push({
      id: `eq-${Date.now().toString(36)}`,
      name,
      bands: [...eqBands.value],
    })
  }
  eqProfiles.value = nextProfiles
  newProfileName.value = ''
  await persistDsp(
    { audio_eq_preset: 'custom', audio_eq_bands: [...eqBands.value], audio_eq_profiles: nextProfiles },
    `已保存方案「${name}」`,
  )
}

async function deleteProfile(id: string) {
  const nextProfiles = eqProfiles.value.filter((p) => p.id !== id)
  eqProfiles.value = nextProfiles
  await persistDsp({ audio_eq_profiles: nextProfiles }, '已删除自定义方案')
}

async function updateLoudness(next: boolean) {
  if (savingDsp.value) return
  audioLoudness.value = next
  await persistDsp({ audio_loudness: next }, next ? '动态响度已实时开启' : '动态响度已关闭')
}

async function updateBitrate(next: number) {
  if (audioBitrate.value === next || savingDsp.value) return
  audioBitrate.value = next
  await persistDsp({ audio_bitrate: next }, '转码码率已保存，将在新投送会话中生效')
}

async function refresh() {
  if (loading.value) return
  loading.value = true
  try {
    const data = await fetchStatus()
    system.value = data
    if (data.audio_eq_preset) eqPreset.value = data.audio_eq_preset
    if (Array.isArray(data.audio_eq_bands) && data.audio_eq_bands.length === 5) eqBands.value = normalizeBands(data.audio_eq_bands)
    if (Array.isArray(data.audio_eq_profiles)) eqProfiles.value = data.audio_eq_profiles
    if (typeof data.audio_loudness === 'boolean') audioLoudness.value = data.audio_loudness
    if (data.audio_bitrate) audioBitrate.value = data.audio_bitrate
    if (data.multi_room && !savingMultiRoom.value) {
      multiRoomEnabled.value = Boolean(data.multi_room.enabled)
      multiRoomSpeakers.value = Array.isArray(data.multi_room.speakers) ? [...data.multi_room.speakers] : []
    }
    if (typeof data.calibration_active === 'boolean' && !calibrating.value) {
      calibrationActive.value = data.calibration_active
    }
    if (data.sleep_timer && !savingSleep.value) {
      applySleepState(data.sleep_timer)
    }
    error.value = ''
  } catch {
    error.value = '读取状态失败，请检查服务连接。'
  } finally {
    loading.value = false
  }
}

let timer: ReturnType<typeof setInterval>
let countdownTick: ReturnType<typeof setInterval>
onMounted(() => {
  void refresh()
  timer = setInterval(() => void refresh(), 15000)
  countdownTick = setInterval(() => {
    nowTick.value = Date.now()
  }, 1000)
})
onUnmounted(() => {
  clearInterval(timer)
  clearInterval(countdownTick)
  if (bandSaveTimer) clearTimeout(bandSaveTimer)
  if (calRestartTimer) clearTimeout(calRestartTimer)
  for (const t of volTimers.values()) clearTimeout(t)
  volTimers.clear()
  for (const t of delayTimers.values()) clearTimeout(t)
  delayTimers.clear()
})
</script>
