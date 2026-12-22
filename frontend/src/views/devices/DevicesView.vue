<template>
  <div class="devices-page">
    <!-- Local / USB ALSA Sound Card Discovery & Quick Control Panel -->
    <section class="local-audio-panel glass" aria-label="本机与 USB 声卡管理">
      <div class="local-audio-head">
        <div class="local-audio-title">
          <span class="local-audio-icon" aria-hidden="true">
            <n-icon :size="20"><HardwareChipOutline /></n-icon>
          </span>
          <div>
            <h2>本机 / USB 声卡直出</h2>
            <p class="local-audio-sub">免登录小米账号，直接作为 AirPlay 1/2、DLNA、小米妙播与闹钟音箱</p>
          </div>
        </div>
        <div class="local-audio-actions">
          <span
            v-if="localStatusLabel"
            class="status-pill"
            :class="{ live: localDiag?.status === 'ready' && (localDiag?.devices?.length || 0) > 0 }"
            :title="localDiag?.hint || ''"
          >
            {{ localStatusLabel }}
          </span>
          <n-button size="small" secondary :loading="localLoading" @click="scanLocalAudio">
            <template #icon><n-icon><RefreshOutline /></n-icon></template>
            扫描声卡
          </n-button>
        </div>
      </div>

      <n-alert
        v-if="localError"
        type="warning"
        closable
        class="local-audio-alert"
        @close="localError = ''"
      >
        {{ localError }}
      </n-alert>

      <n-alert
        v-else-if="showActionableLocalAlert"
        type="warning"
        closable
        class="local-audio-alert"
        @close="dismissedDiagAlert = true"
      >
        {{ localDiag?.hint }}
      </n-alert>

      <p
        v-else-if="localDiag && localDiag.status === 'no_devices' && !localDiag.devices.length"
        class="local-quiet-hint"
      >
        暂未检测到 USB / 本机声卡，插入设备后点击右侧「扫描声卡」即可识别。
      </p>

      <div v-if="localDiag?.devices?.length" class="local-device-list">
        <div
          v-for="dev in localDiag.devices"
          :key="dev.did"
          class="local-device-row"
          :class="{ enabled: isLocalEnabled(dev.did) }"
        >
          <div class="local-device-meta">
            <div class="local-device-name-line">
              <strong>{{ savedLocalName(dev) }}</strong>
              <span class="bus-badge" :class="dev.bus">{{ busLabel(dev.bus) }}</span>
              <span v-if="isLocalEnabled(dev.did)" class="enabled-badge">已启用</span>
            </div>
            <div class="local-device-tech">
              <code>{{ devAlsaName(dev) }}</code>
              <span v-if="dev.card_name && dev.card_name !== dev.name">· {{ dev.card_name }}</span>
            </div>
          </div>
          <div class="local-device-controls">
            <n-button
              size="small"
              secondary
              :loading="testingDevice === devAlsaName(dev)"
              :disabled="!canTestLocalAudio || !!testingDevice"
              :title="testDisabledReason"
              @click="doTestDevice(devAlsaName(dev), savedLocalName(dev))"
            >
              <template #icon><n-icon><MusicalNotesOutline /></n-icon></template>
              测试发声
            </n-button>
            <n-switch
              :value="isLocalEnabled(dev.did)"
              :loading="togglingLocal[dev.did]"
              :aria-label="'启用声卡 ' + dev.name"
              @update:value="(v) => doToggleLocal(dev, v)"
            />
          </div>
        </div>
      </div>

      <div v-if="offlineSavedLocal.length" class="local-offline-list">
        <div v-for="sp in offlineSavedLocal" :key="sp.did" class="local-offline-row">
          <div>
            <strong>{{ sp.dlna_name || sp.name }}</strong>
            <span>已保存但当前未检测到（{{ sp.audio_device || sp.did }}）</span>
          </div>
          <n-button
            size="tiny"
            quaternary
            type="error"
            :loading="removingLocal[sp.did]"
            @click="doRemoveLocal(sp.did, sp.dlna_name || sp.name)"
          >
            移除
          </n-button>
        </div>
      </div>
    </section>

    <!-- Existing Speakers Toolbar -->
    <div class="device-toolbar">
      <n-input v-model:value="query" clearable placeholder="查找音箱名称或型号" aria-label="查找音箱" />
      <n-button :loading="loading" @click="refreshAll">刷新</n-button>
      <n-button type="primary" @click="router.push('/account')">添加小米音箱</n-button>
    </div>

    <n-alert v-if="loadError" type="warning" class="status-error">{{ loadError }}</n-alert>

    <div v-if="!visibleSpeakers.length" class="room-empty glass">
      <span class="tile-icon"><n-icon :size="32"><VolumeHighOutline /></n-icon></span>
      <h2>{{ loading ? '正在读取音箱…' : '还没有启用的音箱' }}</h2>
      <p>在上方开启已接入的 USB / 本机声卡，或在账号页面选择小米音箱，即可设置投送名称。</p>
      <n-button round @click="router.push('/account')">前往选择小米音箱</n-button>
    </div>
    <p v-else-if="!filtered.length" class="muted-note">没有找到匹配的音箱，试试其他名称。</p>

    <div v-else class="device-grid">
      <article v-for="row in filtered" :key="row.did" class="device-tile glass">
        <div class="tile-top">
          <span class="tile-icon" :class="{ local: row.type === 'local' }">
            <img
              v-if="getDeviceImageUrl(row.hardware)"
              :src="getDeviceImageUrl(row.hardware)"
              :alt="row.dlna_name"
              class="device-photo-thumb"
              loading="lazy"
            />
            <n-icon v-else-if="row.type === 'local'" :size="26"><HardwareChipOutline /></n-icon>
            <n-icon v-else :size="28"><VolumeHighOutline /></n-icon>
          </span>
          <div class="tile-badges">
            <span v-if="row.type === 'local'" class="bus-badge" :class="row.audio_bus || 'usb'">
              {{ busLabel(row.audio_bus || 'usb') }}
            </span>
            <span class="status-pill" :class="{ live: row.transport_state === 'PLAYING' || row.airplay_active }">
              {{ row.transport_state === 'PLAYING' || row.airplay_active ? '播放中' : '待投送' }}
            </span>
          </div>
        </div>

        <h2>{{ row.dlna_name }}</h2>
        <p class="device-model">
          {{ getDeviceModelInfo(row.hardware).model }} · {{ row.type === 'local' ? (row.audio_device || row.hardware) : row.hardware }}
        </p>

        <form class="rename-form" @submit.prevent="doRename(row)">
          <label :for="'name-' + row.did">投送时显示的名称</label>
          <div class="rename-input">
            <n-input
              :input-props="{ id: 'name-' + row.did }"
              :value="editing[row.did] ?? row.dlna_name"
              :disabled="saving[row.did]"
              :maxlength="40"
              @update:value="(v) => (editing[row.did] = v)"
            />
            <n-button attr-type="submit" type="primary" :loading="saving[row.did]" :disabled="!canSave(row)">
              {{ row.name_sync === 'failed' && !changed(row) ? '重试同步' : '保存' }}
            </n-button>
          </div>
          <div class="save-feedback" :class="{ failed: row.name_sync === 'failed' }" role="status" aria-live="polite">
            {{
              saving[row.did]
                ? '正在保存名称…'
                : row.name_sync === 'pending'
                  ? '名称已保存 · AirPlay 广播同步中，可继续其他操作'
                  : row.name_sync === 'failed'
                    ? '名称已保存，AirPlay 同步失败，请重试同步。'
                    : feedback[row.did] ||
                      (row.name_sync === 'synced'
                        ? '名称已保存并同步，投送列表可能需要重新打开。'
                        : row.type === 'local'
                          ? '例如：桌面 HiFi · USB 声卡'
                          : '建议使用房间名称，例如：客厅 · 小爱')
            }}
          </div>
        </form>

        <!-- Local USB Soundcard: Adaptive & Manual Multi-Room Delay Alignment -->
        <div v-if="row.type === 'local'" class="local-delay-box">
          <div class="local-delay-head">
            <div>
              <div class="local-delay-title-row">
                <strong>全屋同步延迟补偿</strong>
                <span v-if="isAutoDelay(row)" class="auto-delay-tag">自适应</span>
              </div>
              <p>仅与小爱音箱全屋混播时生效；开启自适应后按实时流窗口与音箱响应自动校准，可随时手动微调。</p>
            </div>
            <div class="local-delay-right">
              <span class="delay-val">{{ delayDraft[row.did] ?? row.delay_ms ?? 0 }} ms</span>
              <label class="auto-delay-switch">
                <span>自动</span>
                <n-switch
                  size="small"
                  :value="isAutoDelay(row)"
                  :loading="calibrating[row.did]"
                  :aria-label="row.dlna_name + ' 自适应延迟'"
                  @update:value="(v) => toggleAutoDelay(row, v)"
                />
              </label>
            </div>
          </div>

          <div class="local-delay-slider-row">
            <input
              type="range"
              min="0"
              max="3000"
              step="50"
              :value="delayDraft[row.did] ?? row.delay_ms ?? 0"
              :aria-label="row.dlna_name + ' 全屋同步延迟补偿'"
              class="delay-range"
              @input="onDelayInput(row, ($event.target as HTMLInputElement).value)"
            />
          </div>

          <p v-if="calibrateHint[row.did]" class="delay-calibrate-note">{{ calibrateHint[row.did] }}</p>

          <div class="local-delay-presets">
            <button
              type="button"
              class="eq-mini-btn auto-calibrate-btn"
              :disabled="calibrating[row.did]"
              @click="runCalibrate(row)"
            >
              {{ calibrating[row.did] ? '测算中…' : '自动检测' }}
            </button>
            <button
              v-for="ms in [0, 600, 900, 1500]"
              :key="ms"
              type="button"
              class="eq-mini-btn"
              :class="{ active: !isAutoDelay(row) && (delayDraft[row.did] ?? row.delay_ms ?? 0) === ms }"
              @click="applyDelayPreset(row, ms)"
            >
              {{ ms === 0 ? '0 ms 独享' : `${ms} ms` }}
            </button>
            <div class="local-tile-quick">
              <button
                v-if="row.audio_device"
                type="button"
                class="eq-mini-btn"
                :disabled="!canTestLocalAudio || testingDevice === row.audio_device"
                :title="testDisabledReason"
                @click="doTestDevice(row.audio_device, row.dlna_name)"
              >
                {{ testingDevice === row.audio_device ? '测试中…' : '测试发声' }}
              </button>
              <button
                type="button"
                class="eq-mini-btn mr-stop-btn"
                :disabled="removingLocal[row.did]"
                @click="doRemoveLocal(row.did, row.dlna_name)"
              >
                移除
              </button>
            </div>
          </div>
        </div>

        <!-- Xiaomi Cloud Speaker: Per-Speaker Dedicated Bitrate & Compatibility Mode -->
        <template v-else>
          <div class="local-delay-box speaker-bitrate-box">
            <div class="local-delay-head">
              <div>
                <div class="local-delay-title-row">
                  <strong>专属转码码率</strong>
                  <span v-if="(row.bitrate || 0) > 0" class="auto-delay-tag">{{ row.bitrate }}k</span>
                </div>
                <p>强设备可单独设 320k 高音质，2.4G 弱设备设 128k 防卡顿；全屋混播时自动按需分档编码。</p>
              </div>
            </div>
            <div class="local-delay-presets">
              <button
                v-for="opt in speakerBitrateOptions"
                :key="opt.value"
                type="button"
                class="eq-mini-btn"
                :class="{ active: (row.bitrate || 0) === opt.value }"
                :disabled="savingBitrate[row.did]"
                @click="applySpeakerBitrate(row, opt.value)"
              >
                {{ opt.label }}
              </button>
            </div>
          </div>

          <div class="compatibility-row">
            <div>
              <strong>兼容模式</strong>
              <p>播放异常时开启，优先使用通用接口。</p>
            </div>
            <n-switch
              :value="row.compatibility_mode"
              :loading="switching[row.did]"
              :disabled="saving[row.did] || row.name_sync === 'pending'"
              :aria-label="row.dlna_name + '兼容模式'"
              @update:value="(v) => toggle(row, v)"
            />
          </div>
        </template>

        <div class="tile-bottom">
          <span>{{ row.type === 'local' ? 'AirPlay / DLNA / 小米妙播' : 'DLNA / AirPlay' }}</span>
          <span>{{ row.type === 'local' ? '无损 PCM 声卡直出' : '在音乐 App 中选择此音箱投送' }}</span>
        </div>
      </article>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NAlert, NInput, NButton, NIcon, NSwitch, useMessage } from 'naive-ui'
import { VolumeHighOutline, HardwareChipOutline, RefreshOutline, MusicalNotesOutline } from '@vicons/ionicons5'
import {
  fetchSpeakers,
  renameSpeaker,
  setCompatibilityMode,
  fetchLocalAudioDevices,
  toggleLocalAudioDevice,
  removeLocalAudioDevice,
  testLocalAudioDevice,
  calibrateLocalAudioDelay,
  setSpeakerDelay,
  setSpeakerBitrate,
  type SpeakerStatus,
  type LocalAudioDevice,
  type LocalAudioDiagnostics,
} from '@/api/speakers'
import { getDeviceImageUrl, getDeviceModelInfo } from '@/utils/deviceModel'

const router = useRouter()
const message = useMessage()

const speakers = ref<SpeakerStatus[]>([])
const loading = ref(false)
const loadError = ref('')
const query = ref('')

const localDiag = ref<LocalAudioDiagnostics | null>(null)
const localLoading = ref(false)
const localError = ref('')
const dismissedDiagAlert = ref(false)
const testingDevice = ref('')
const togglingLocal = ref<Record<string, boolean>>({})
const removingLocal = ref<Record<string, boolean>>({})

const editing = ref<Record<string, string>>({})
const saving = ref<Record<string, boolean>>({})
const switching = ref<Record<string, boolean>>({})
const savingBitrate = ref<Record<string, boolean>>({})
const speakerBitrateOptions = [
  { label: '跟随全局', value: 0 },
  { label: '128k', value: 128 },
  { label: '192k', value: 192 },
  { label: '256k', value: 256 },
  { label: '320k', value: 320 },
] as const
const feedback = ref<Record<string, string>>({})
const delayDraft = ref<Record<string, number>>({})
const autoDelayDraft = ref<Record<string, boolean>>({})
const calibrating = ref<Record<string, boolean>>({})
const calibrateHint = ref<Record<string, string>>({})
const delayTimers = new Map<string, ReturnType<typeof setTimeout>>()

const visibleSpeakers = computed(() =>
  speakers.value.filter((s) => s.type !== 'local' || s.enabled),
)

const filtered = computed(() =>
  visibleSpeakers.value.filter((s) =>
    `${s.dlna_name} ${s.hardware} ${s.audio_device || ''} ${getDeviceModelInfo(s.hardware).model}`
      .toLowerCase()
      .includes(query.value.toLowerCase()),
  ),
)

const showActionableLocalAlert = computed(() => {
  const d = localDiag.value
  if (!d || dismissedDiagAlert.value) return false
  return d.status === 'no_dev_snd' || d.status === 'no_permission' || d.status === 'no_backend'
})

const canTestLocalAudio = computed(() => {
  const d = localDiag.value
  return Boolean(d && d.supported && d.backend_ready)
})

const testDisabledReason = computed(() => {
  const d = localDiag.value
  if (!d) return ''
  if (!d.supported) return '仅 Linux / 飞牛 fnOS 宿主机支持本机声卡发声测试'
  if (!d.backend_ready) return '缺少 ALSA 播放组件（内置 FFmpeg 需启用 ALSA 输出，或系统安装 alsa-utils）'
  return ''
})

const localStatusLabel = computed(() => {
  const d = localDiag.value
  if (!d) return localLoading.value ? '扫描中…' : '待扫描'
  switch (d.status) {
    case 'ready':
      return `已就绪 · ${d.devices.length} 张声卡`
    case 'no_devices':
      return '未检测到声卡'
    case 'no_dev_snd':
      return '未映射 /dev/snd'
    case 'no_permission':
      return '缺少声卡权限'
    case 'no_backend':
      return '缺少 ALSA 组件'
    case 'unsupported_os':
      return ''
    default:
      return d.status
  }
})

const offlineSavedLocal = computed(() => {
  const d = localDiag.value
  if (!d?.saved_speakers) return []
  const present = new Set((d.devices || []).map((x) => x.did))
  return Object.values(d.saved_speakers).filter((sp) => !present.has(sp.did))
})

function busLabel(bus: string): string {
  switch (bus) {
    case 'usb':
      return 'USB 声卡'
    case 'pci':
      return '板载声卡'
    case 'hdmi':
      return 'HDMI 音频'
    case 'virtual':
      return '虚拟设备'
    default:
      return '本机声卡'
  }
}

function isLocalEnabled(did: string): boolean {
  const fromSpeakers = speakers.value.find((s) => s.did === did)
  if (fromSpeakers) return fromSpeakers.enabled
  return !!localDiag.value?.saved_speakers?.[did]?.enabled
}

function savedLocalName(dev: LocalAudioDevice): string {
  const saved = localDiag.value?.saved_speakers?.[dev.did]
  return saved?.dlna_name || saved?.name || dev.name
}

function devAlsaName(dev: LocalAudioDevice): string {
  return dev.alsa_name || dev.alsa_device || ''
}

function isAutoDelay(row: SpeakerStatus): boolean {
  if (typeof autoDelayDraft.value[row.did] === 'boolean') {
    return autoDelayDraft.value[row.did]
  }
  return Boolean(row.auto_delay)
}

const changed = (row: SpeakerStatus) => (editing.value[row.did] ?? row.dlna_name).trim() !== row.dlna_name
const canSave = (row: SpeakerStatus) =>
  !saving.value[row.did] && !switching.value[row.did] && (changed(row) || row.name_sync === 'failed')

let fetching = false
let stopped = false
let timer: ReturnType<typeof setTimeout> | undefined
let revision = 0

function poll() {
  clearTimeout(timer)
  if (!stopped) {
    timer = setTimeout(async () => {
      await load(true)
      poll()
    }, 2500)
  }
}

async function load(silent = false) {
  if (fetching || Object.values(saving.value).some(Boolean) || Object.values(switching.value).some(Boolean)) return
  fetching = true
  if (!silent) loading.value = true
  const started = revision
  try {
    const data = await fetchSpeakers()
    if (!stopped && started === revision) {
      speakers.value = data
      loadError.value = ''
    }
  } catch (e: any) {
    loadError.value = e.response?.data?.detail || '音箱状态读取失败，请检查连接后刷新。'
  } finally {
    fetching = false
    loading.value = false
  }
}

async function loadLocalAudio(notifyIfUnsupported = false) {
  localLoading.value = true
  try {
    const data = await fetchLocalAudioDevices()
    localDiag.value = data
    dismissedDiagAlert.value = false
    localError.value = ''
    if (notifyIfUnsupported && !data.supported) {
      message.info(data.hint || 'USB / 本机声卡直出仅在 Linux / 飞牛 fnOS 环境下可用')
    }
  } catch (e: any) {
    localError.value = e.response?.data?.detail || '本机声卡扫描失败'
  } finally {
    localLoading.value = false
  }
}

async function scanLocalAudio() {
  await loadLocalAudio(true)
}

async function refreshAll() {
  await Promise.all([load(false), loadLocalAudio(false)])
}

async function doToggleLocal(dev: LocalAudioDevice, enabled: boolean) {
  togglingLocal.value[dev.did] = true
  revision++
  try {
    const existing = localDiag.value?.saved_speakers?.[dev.did]
    await toggleLocalAudioDevice({
      did: dev.did,
      name: existing?.name || dev.name,
      dlna_name: existing?.dlna_name || '',
      audio_device: devAlsaName(dev),
      audio_bus: dev.bus,
      hardware: dev.bus === 'usb' ? 'LOCAL_USB' : 'LOCAL_AUDIO',
      enabled,
      delay_ms: existing?.delay_ms,
      auto_delay: existing ? existing.auto_delay : true,
    })
    message.success(enabled ? `已启用声卡「${savedLocalName(dev)}」` : `已停用声卡「${savedLocalName(dev)}」`)
    await Promise.all([load(true), loadLocalAudio(false)])
  } catch (e: any) {
    message.error(e.response?.data?.detail || '更新声卡状态失败')
  } finally {
    revision++
    togglingLocal.value[dev.did] = false
  }
}

async function doRemoveLocal(did: string, name: string) {
  removingLocal.value[did] = true
  revision++
  try {
    await removeLocalAudioDevice(did)
    message.success(`已移除声卡「${name}」`)
    await Promise.all([load(true), loadLocalAudio(false)])
  } catch (e: any) {
    message.error(e.response?.data?.detail || '移除声卡失败')
  } finally {
    revision++
    removingLocal.value[did] = false
  }
}

async function doTestDevice(alsaDevice: string, label: string) {
  if (testingDevice.value) return
  if (!canTestLocalAudio.value) {
    message.info(testDisabledReason.value || '当前环境不支持本机声卡发声测试')
    return
  }
  testingDevice.value = alsaDevice
  try {
    const res = await testLocalAudioDevice(alsaDevice)
    message.success(res.message || `已向「${label}」发送测试提示音`)
  } catch (e: any) {
    message.error(e.response?.data?.detail || '声卡发声测试失败，请检查设备权限或占用状态')
  } finally {
    testingDevice.value = ''
  }
}

async function runCalibrate(row: SpeakerStatus) {
  if (calibrating.value[row.did]) return
  calibrating.value[row.did] = true
  try {
    const res = await calibrateLocalAudioDelay(row.did)
    delayDraft.value = { ...delayDraft.value, [row.did]: res.recommended_ms }
    autoDelayDraft.value = { ...autoDelayDraft.value, [row.did]: true }
    row.delay_ms = res.recommended_ms
    row.auto_delay = true
    calibrateHint.value = { ...calibrateHint.value, [row.did]: res.detail }
    message.success(`已自适应校准为 ${res.recommended_ms} ms`)
  } catch (e: any) {
    message.error(e.response?.data?.detail || '延迟测算失败')
  } finally {
    calibrating.value[row.did] = false
  }
}

async function toggleAutoDelay(row: SpeakerStatus, enabled: boolean) {
  if (enabled) {
    await runCalibrate(row)
    return
  }
  autoDelayDraft.value = { ...autoDelayDraft.value, [row.did]: false }
  const current = delayDraft.value[row.did] ?? row.delay_ms ?? 0
  await commitDelay(row, current, false, true)
}

function onDelayInput(row: SpeakerStatus, raw: string) {
  const ms = Math.max(0, Math.min(3000, Math.round((Number(raw) || 0) / 50) * 50))
  delayDraft.value = { ...delayDraft.value, [row.did]: ms }
  autoDelayDraft.value = { ...autoDelayDraft.value, [row.did]: false }
  const prev = delayTimers.get(row.did)
  if (prev) clearTimeout(prev)
  delayTimers.set(
    row.did,
    setTimeout(() => {
      delayTimers.delete(row.did)
      void commitDelay(row, ms, false, false)
    }, 260),
  )
}

async function applyDelayPreset(row: SpeakerStatus, ms: number) {
  const prev = delayTimers.get(row.did)
  if (prev) {
    clearTimeout(prev)
    delayTimers.delete(row.did)
  }
  delayDraft.value = { ...delayDraft.value, [row.did]: ms }
  autoDelayDraft.value = { ...autoDelayDraft.value, [row.did]: false }
  await commitDelay(row, ms, false, true)
}

async function commitDelay(row: SpeakerStatus, ms: number, autoDelay: boolean, notify: boolean) {
  try {
    await setSpeakerDelay(row.did, ms, autoDelay)
    row.delay_ms = ms
    row.auto_delay = autoDelay
    if (notify) {
      message.success(autoDelay ? `已开启自适应延迟（${ms} ms）` : `已切换为手动延迟 ${ms} ms`)
    }
  } catch (e: any) {
    message.error(e.response?.data?.detail || '延迟补偿保存失败')
  }
}

async function applySpeakerBitrate(row: SpeakerStatus, br: number) {
  if (savingBitrate.value[row.did] || (row.bitrate || 0) === br) return
  savingBitrate.value[row.did] = true
  try {
    await setSpeakerBitrate(row.did, br)
    row.bitrate = br
    message.success(br === 0 ? '已切换为跟随全局码率（新会话生效）' : `专属码率已设为 ${br}k（新会话生效）`)
  } catch (e: any) {
    message.error(e.response?.data?.detail || '专属码率保存失败')
  } finally {
    savingBitrate.value[row.did] = false
  }
}

async function doRename(row: SpeakerStatus) {
  if (!canSave(row)) return
  const name = (editing.value[row.did] ?? row.dlna_name).trim()
  if (!name) {
    message.warning('请输入投送名称')
    return
  }
  if (Array.from(name).length > 40) {
    message.warning('名称最多 40 个字符')
    return
  }
  saving.value[row.did] = true
  revision++
  try {
    const result = await renameSpeaker(row.did, name)
    row.dlna_name = result.dlna_name
    row.name_sync = result.name_sync
    delete editing.value[row.did]
    feedback.value[row.did] = '名称已保存，重新打开投送列表可查看。'
    message.success('投送名称已保存')
  } catch (e: any) {
    message.error(e.response?.data?.detail || '保存失败，请重试')
  } finally {
    revision++
    saving.value[row.did] = false
  }
}

async function toggle(row: SpeakerStatus, value: boolean) {
  switching.value[row.did] = true
  revision++
  try {
    await setCompatibilityMode(row.did, value)
    row.compatibility_mode = value
    message.success('设置已保存，服务正在重新连接')
  } catch (e: any) {
    message.error(e.response?.data?.detail || '切换失败')
  } finally {
    revision++
    switching.value[row.did] = false
  }
}

onMounted(() => {
  void load()
  void loadLocalAudio(false)
  poll()
})

onUnmounted(() => {
  stopped = true
  clearTimeout(timer)
  for (const t of delayTimers.values()) clearTimeout(t)
  delayTimers.clear()
})
</script>
