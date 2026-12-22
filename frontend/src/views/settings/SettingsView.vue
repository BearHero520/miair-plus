<template>
  <n-space vertical :size="16">
    <n-card title="投送与连接">
      <n-spin :show="loading">
        <n-form label-placement="top" :show-feedback="false">
          <n-space vertical :size="20">
            <n-alert v-if="loaded && !form.ffmpeg_available" type="warning">
              音频组件未就绪，请检查安装包是否完整，或清空自定义路径后重试。
            </n-alert>

            <n-form-item label="NAS 局域网 IPv4">
              <n-input v-model:value="form.hostname" placeholder="留空自动选择，例如 192.168.1.10" />
            </n-form-item>

            <n-form-item label="DLNA 音频端口">
              <n-input-number v-model:value="form.dlna_port" :min="1024" :max="65535" />
            </n-form-item>

            <n-form-item label="AirPlay 音频接收">
              <n-switch v-model:value="form.airplay_enabled" />
            </n-form-item>

            <template v-if="form.airplay_enabled">
              <n-form-item label="使用 AirPlay 2 接收组件（预览）">
                <n-switch v-model:value="form.airplay2_enabled" />
              </n-form-item>
              <template v-if="form.airplay2_enabled">
                <n-form-item label="AirPlay 2 TCP 端口">
                  <n-input-number
                    v-model:value="form.airplay2_port"
                    :min="1024"
                    :max="65535"
                    :precision="0"
                    placeholder="默认 7000"
                  />
                </n-form-item>
                <n-text depth="3">
                  默认 7000；如被占用可改为 7001 等空闲端口。请确保防火墙允许该 TCP 端口，保存后重新连接 AirPlay。
                </n-text>
                <n-form-item label="AirPlay 2 目标音箱">
                  <n-select v-model:value="form.airplay2_target" :options="speakerOptions" />
                </n-form-item>
                <n-alert :type="form.airplay2_error ? 'warning' : form.airplay2_running ? 'success' : 'info'">
                  {{
                    form.airplay2_error ||
                    (form.airplay2_running ? '原生接收组件已就绪，等待手机投送' : '保存后在后台启动接收组件')
                  }}
                </n-alert>
                <n-text depth="3">
                  一个 AirPlay 2 入口对应所选音箱（支持 USB 声卡直出），其余音箱保留传统 AirPlay。所有音箱的 DLNA 独立可用。切换目标、名称或端口会重建 AirPlay 2 连接；不支持屏幕镜像。已启用 Apple Home 封面与播放控制（MRP 中继）：若音箱此前已添加到苹果「家庭」App，升级后请先移除再重新添加，并将家庭中的“扬声器与电视”设为“同一网络上的任何人”。
                </n-text>
              </template>
              <n-text v-else depth="3">
                传统 AirPlay 支持 RAOP / ALAC、L16 音频（本机 USB 声卡可无损直出）。启用 AirPlay 2 可使用安装包内的 Shairport Sync 接收组件。
              </n-text>
            </template>

            <!-- Xiaomi MiPlay Receiver Section -->
            <div class="settings-section-divider">
              <strong>小米妙播（MiPlay）</strong>
              <n-tag size="small" :type="form.miplay_running ? 'success' : 'default'">
                {{ form.miplay_active ? '播放中' : form.miplay_running ? '运行中' : '实验性' }}
              </n-tag>
            </div>

            <n-form-item label="启用小米妙播音频接收（实验性）">
              <n-switch v-model:value="form.miplay_enabled" />
            </n-form-item>

            <template v-if="form.miplay_enabled">
              <n-form-item label="妙播显示名称">
                <n-input v-model:value="form.miplay_name" :maxlength="40" placeholder="默认 MiAir Plus" />
              </n-form-item>
              <n-form-item label="小米妙播 TCP 控制端口">
                <n-input-number
                  v-model:value="form.miplay_port"
                  :min="1024"
                  :max="65535"
                  :precision="0"
                  placeholder="默认 8899"
                />
              </n-form-item>
              <n-form-item label="妙播设备类型">
                <n-select v-model:value="form.miplay_device_type" :options="miPlayDeviceTypeOptions" />
              </n-form-item>
              <n-form-item label="小米妙播目标音箱">
                <n-select v-model:value="form.miplay_target" :options="miPlaySpeakerOptions" />
              </n-form-item>
              <n-alert :type="form.miplay_error ? 'warning' : form.miplay_running ? 'success' : 'info'">
                {{
                  form.miplay_error ||
                  (form.miplay_active
                    ? '正在接收小米手机妙播音频流'
                    : form.miplay_running
                      ? '小米妙播接收服务已就绪，请在小米手机控制中心「妙播」中选择'
                      : '保存后在后台启动小米妙播接收服务')
                }}
              </n-alert>
              <n-text depth="3">
                同一台 NAS 默认模拟 1 个小米妙播入口；目标为 USB 声卡时走无损 PCM 直出，也可桥接小爱音箱与全屋播放。需要局域网允许 mDNS（UDP 5353）、Lyra 握手（UDP 55982）及所选 TCP 控制端口（默认 8899）。
              </n-text>
            </template>
            <n-text v-else depth="3">
              开启后，小米手机可在系统控制中心「小米妙播」发现本机并直接投送音乐到 USB 声卡或小爱音箱。
            </n-text>

            <div class="component-status">
              <span>
                <strong>FFmpeg 音频组件</strong>
                <small>{{
                  form.ffmpeg_available
                    ? form.ffmpeg_source === 'bundled'
                      ? '正在使用安装包内置组件'
                      : '正在使用系统或自定义组件'
                    : '组件不可用'
                }}</small>
              </span>
              <n-tag :type="form.ffmpeg_available ? 'success' : 'warning'" size="small">
                {{ form.ffmpeg_available ? '已就绪' : '待检查' }}
              </n-tag>
            </div>

            <n-collapse>
              <n-collapse-item title="高级：自定义 FFmpeg" name="ffmpeg">
                <n-form-item label="可执行文件路径">
                  <n-input v-model:value="form.ffmpeg_path" placeholder="留空优先使用内置 FFmpeg" />
                </n-form-item>
                <n-text depth="3">一般无需修改。自定义路径无效时，请清空并保存。</n-text>
              </n-collapse-item>
            </n-collapse>

            <n-form-item label="收到音频地址后自动播放">
              <n-switch v-model:value="form.auto_play_on_set_uri" />
            </n-form-item>
            <n-form-item label="发现服务失败后自动重试">
              <n-switch v-model:value="form.auto_restart" />
            </n-form-item>
            <n-form-item label="初始音量">
              <n-input-number v-model:value="form.default_volume" :min="0" :max="100" />
            </n-form-item>
            <n-form-item label="AirPlay 音频均衡器（EQ 预设）">
              <n-select v-model:value="form.audio_eq_preset" :options="eqOptions" />
            </n-form-item>
            <n-form-item label="动态响度平衡（FFmpeg 音频处理）">
              <n-switch v-model:value="form.audio_loudness" />
            </n-form-item>
            <n-form-item label="AirPlay 转码码率">
              <GlassSegmented v-model="form.audio_bitrate" :options="bitrateOptions" aria-label="AirPlay 转码码率" />
            </n-form-item>
            <n-form-item label="小米播放接口 audioID">
              <n-input v-model:value="form.default_audio_id" />
            </n-form-item>
            <n-form-item label="外观">
              <GlassSegmented v-model="app.theme" :options="themeOptions" aria-label="外观" />
            </n-form-item>

            <n-space>
              <n-button type="primary" :loading="saving" @click="save">保存设置</n-button>
              <n-button :loading="loading" @click="load">重新读取</n-button>
            </n-space>
          </n-space>
        </n-form>
      </n-spin>
    </n-card>

    <UpdateCard />
    <ConfigBackupCard :disabled="saving || loading" @imported="reloadImported" />
  </n-space>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import {
  NSpace,
  NCard,
  NSpin,
  NForm,
  NFormItem,
  NInput,
  NInputNumber,
  NSwitch,
  NSelect,
  NButton,
  NText,
  NAlert,
  NTag,
  NCollapse,
  NCollapseItem,
  useMessage,
} from 'naive-ui'
import { fetchSettings, saveSettings } from '@/api/system'
import GlassSegmented, { type SegmentedOption } from '@/components/GlassSegmented.vue'
import UpdateCard from '@/components/UpdateCard.vue'
import ConfigBackupCard from '@/components/ConfigBackupCard.vue'
import { useUpdateStore } from '@/stores/updates'
import { useAppStore } from '@/stores/app'

const app = useAppStore()
const message = useMessage()
const loading = ref(false)
const saving = ref(false)
const loaded = ref(false)

const eqOptions = [
  { label: '原声直通（Flat）', value: 'flat' },
  { label: '低音增强（Bass）', value: 'bass' },
  { label: '人声清晰（Vocal）', value: 'vocal' },
  { label: '明亮解析（Bright）', value: 'bright' },
  { label: '夜间均衡（Night）', value: 'night' },
  { label: '自定义（5 段均衡）', value: 'custom' },
]
const bitrateOptions: SegmentedOption[] = [
  { label: '192 kbps', value: 192 },
  { label: '256 kbps', value: 256 },
  { label: '320 kbps', value: 320 },
]
const themeOptions: SegmentedOption[] = [
  { label: '跟随系统', value: 'auto', icon: 'auto' },
  { label: '浅色', value: 'light', icon: 'light' },
  { label: '深色', value: 'dark', icon: 'dark' },
]
const miPlayDeviceTypeOptions = [
  { label: '智能音箱（推荐）', value: 'speaker' },
  { label: '带屏音箱', value: 'display_speaker' },
  { label: '小米电视', value: 'tv' },
]

const form = reactive({
  hostname: '',
  dlna_port: 8311,
  airplay_enabled: true,
  airplay2_enabled: false,
  airplay2_port: 7000,
  airplay2_target: '',
  airplay2_running: false,
  airplay2_error: '',
  miplay_enabled: false,
  miplay_name: 'MiAir Plus',
  miplay_port: 8899,
  miplay_target: '',
  miplay_device_type: 'speaker',
  miplay_running: false,
  miplay_active: false,
  miplay_error: '',
  speakers: {} as Record<string, { enabled: boolean; name: string; dlna_name: string; type?: string }>,
  ffmpeg_path: '',
  ffmpeg_available: false,
  ffmpeg_source: 'missing',
  ffmpeg_resolved: '',
  auto_play_on_set_uri: true,
  auto_restart: true,
  default_volume: 40,
  default_audio_id: '',
  audio_eq_preset: 'flat',
  audio_loudness: false,
  audio_bitrate: 192,
  version: '',
  engine_version: '',
})

function formatSpeakerLabel(s: { name: string; dlna_name: string; type?: string }): string {
  const base = s.dlna_name || s.name
  return s.type === 'local' ? `${base}（USB / 本机声卡）` : base
}

const enabledSpeakerEntries = computed(() =>
  Object.entries(form.speakers)
    .filter(([, s]) => s.enabled)
    .map(([did, s]) => ({ label: formatSpeakerLabel(s), value: did })),
)

const speakerOptions = computed(() => [
  { label: '自动选择第一台已启用音箱', value: '' },
  ...enabledSpeakerEntries.value,
])

const miPlaySpeakerOptions = computed(() => [
  { label: '自动选择（优先 USB 声卡）', value: '' },
  ...enabledSpeakerEntries.value,
])

async function load() {
  loading.value = true
  try {
    const data = await fetchSettings()
    Object.assign(form, data)
    if (!form.miplay_name) form.miplay_name = 'MiAir Plus'
    if (!form.miplay_port) form.miplay_port = 8899
    if (!form.miplay_device_type) form.miplay_device_type = 'speaker'
    loaded.value = true
  } catch (e: any) {
    message.error(e.response?.data?.detail || '读取失败')
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!Number.isInteger(form.airplay2_port) || form.airplay2_port < 1024 || form.airplay2_port > 65535) {
    message.error('AirPlay 2 端口范围为 1024–65535')
    return
  }
  if (!Number.isInteger(form.miplay_port) || form.miplay_port < 1024 || form.miplay_port > 65535) {
    message.error('小米妙播端口范围为 1024–65535')
    return
  }
  saving.value = true
  try {
    const { speakers, ...patch } = form
    const clean = patch as Record<string, unknown>
    delete clean.auto_check_update
    delete clean.multi_room
    delete clean.audio_eq_bands
    delete clean.audio_eq_profiles
    delete clean.airplay2_running
    delete clean.airplay2_error
    delete clean.miplay_running
    delete clean.miplay_active
    delete clean.miplay_error
    await saveSettings(patch)
    message.success('已保存，后台正在应用设置')
  } catch (e: any) {
    message.error(e.response?.data?.detail || '保存失败')
  } finally {
    saving.value = false
  }
}

async function reloadImported() {
  await load()
  await useUpdateStore().automatic()
}

onMounted(load)

const timer = setInterval(async () => {
  try {
    const s = await fetchSettings()
    form.airplay2_running = !!s.airplay2_running
    form.airplay2_error = s.airplay2_error || ''
    form.miplay_running = !!s.miplay_running
    form.miplay_active = !!s.miplay_active
    form.miplay_error = s.miplay_error || ''
  } catch {
    /* ignore transient poll failures */
  }
}, 5000)

onUnmounted(() => clearInterval(timer))
</script>
