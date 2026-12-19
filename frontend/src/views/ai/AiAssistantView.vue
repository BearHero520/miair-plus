<template>
  <div class="ai-workspace">
    <!-- Top Experimental Status Banner -->
    <section class="glass ai-banner">
      <div class="ai-banner-left">
        <span class="ai-exp-badge">实验性</span>
        <span class="ai-banner-text">
          接入 DeepSeek 流式问答、一键小爱音箱朗读，以及可选的音箱语音触发接管。
        </span>
      </div>
      <div class="ai-banner-right">
        <span v-if="engineStatus?.keep_alive_active" class="ai-live-chip live">
          <b></b>连续对话保持中
        </span>
        <span class="ai-live-chip" :class="{ live: engineStatus?.active }">
          <b></b>
          {{ engineStatus?.active ? `语音接管监听中 · ${engineStatus.speaker_name}` : cfg.enabled ? '网页问答已就绪' : '功能未开启' }}
        </span>
      </div>
    </section>

    <!-- Mobile Tab Switcher (Chat vs Config/Voice Takeover) -->
    <GlassSegmented
      v-if="isMobile"
      v-model="mobileTab"
      :options="mobileTabOptions"
      block
      class="ai-mobile-seg"
      aria-label="AI 问答视图切换"
    />

    <div class="ai-grid">
      <!-- Left: Streaming Chat Console -->
      <section v-show="!isMobile || mobileTab === 'chat'" class="glass ai-chat-panel">
        <div class="ai-chat-head">
          <div class="ai-chat-controls">
            <n-select
              v-model:value="activeModel"
              :options="modelOptions"
              :consistent-menu-width="false"
              :title="activeModel"
              size="small"
              class="ai-model-select"
              aria-label="选择 DeepSeek 模型"
            />
            <n-select
              v-model:value="selectedSpeaker"
              :options="speakerOptions"
              :consistent-menu-width="false"
              size="small"
              class="ai-speaker-select"
              placeholder="播报音箱"
              aria-label="选择播报音箱"
            />
          </div>
          <div class="ai-chat-actions">
            <label class="ai-inline-toggle">
              <span>自动朗读</span>
              <n-switch v-model:value="cfg.auto_speak" size="small" @update:value="quickSaveToggle('auto_speak', $event)" />
            </label>
            <n-button size="small" quaternary :disabled="streaming" @click="resetChat">清空</n-button>
          </div>
        </div>

        <n-alert v-if="!cfg.enabled || !hasApiKey" type="info" class="ai-setup-tip">
          <template v-if="!cfg.enabled">请先在{{ isMobile ? '「配置与语音接管」' : '右侧配置面板' }}开启实验性总开关并填写 DeepSeek API Key。</template>
          <template v-else>请先填写并保存 DeepSeek API Key 后开始对话。</template>
        </n-alert>

        <div ref="feedRef" class="ai-feed">
          <div v-if="!messages.length" class="ai-empty">
            <div class="ai-empty-icon"><n-icon :size="28"><SparklesOutline /></n-icon></div>
            <h3>向 DeepSeek 提问，或让小爱音箱朗读回答</h3>
            <p>支持 DeepSeek-V3 对话与 R1 深度思考，可选带入当前音箱与服务状态辅助排查。</p>
            <div class="ai-quick-prompts">
              <button v-for="prompt in quickPrompts" :key="prompt" type="button" class="ai-prompt-chip" @click="usePrompt(prompt)">
                {{ prompt }}
              </button>
            </div>
          </div>

          <article
            v-for="msg in messages"
            :key="msg.id"
            class="ai-bubble-row"
            :class="[msg.role, { voice: msg.source === 'voice' }]"
          >
            <div class="ai-bubble">
              <div class="ai-bubble-meta">
                <span>{{ msg.role === 'user' ? (msg.source === 'voice' ? `音箱语音 · ${msg.speaker || '小爱'}` : '你') : activeModelLabel(msg.model) }}</span>
                <span v-if="msg.streaming" class="ai-streaming-tag">
                  <b></b>{{ msg.statusText || (msg.content ? '流式输出中' : '等待响应…') }}
                </span>
                <span v-if="msg.spoken" class="ai-spoken-tag">已朗读</span>
              </div>

              <details v-if="msg.reasoning" class="ai-reasoning" :open="msg.streaming && !msg.content">
                <summary>思考过程</summary>
                <p>{{ msg.reasoning }}</p>
              </details>

              <div v-if="msg.content || msg.streaming" class="ai-bubble-text">
                {{ msg.content || (msg.streaming ? (msg.statusText || '正在连接模型…') : '') }}<span v-if="msg.streaming && msg.content" class="ai-caret" aria-hidden="true"></span>
              </div>
              <p v-if="msg.error" class="ai-bubble-err">{{ msg.error }}</p>

              <div v-if="msg.role === 'assistant' && msg.content && !msg.streaming" class="ai-bubble-tools">
                <button type="button" class="ai-mini-btn" :disabled="speakingId === msg.id" @click="speakMessage(msg)">
                  <n-icon :size="14"><VolumeHighOutline /></n-icon>
                  {{ speakingId === msg.id ? '发送中…' : '音箱朗读' }}
                </button>
                <button type="button" class="ai-mini-btn" @click="stopPlayback">
                  <n-icon :size="14"><StopCircleOutline /></n-icon>
                  停止播报
                </button>
              </div>
            </div>
          </article>
        </div>

        <form class="ai-composer" @submit.prevent="send">
          <n-input
            v-model:value="draft"
            type="textarea"
            :autosize="{ minRows: 1, maxRows: 4 }"
            placeholder="输入问题，Enter 发送，Shift + Enter 换行…"
            :disabled="streaming"
            @keydown.enter.exact.prevent="send"
          />
          <n-button v-if="streaming" type="warning" @click="abortStream">停止</n-button>
          <n-button v-else type="primary" attr-type="submit" :disabled="!draft.trim() || !cfg.enabled || !hasApiKey">发送</n-button>
        </form>
      </section>

      <!-- Right: DeepSeek Config + Tier 2 Voice Takeover -->
      <aside v-show="!isMobile || mobileTab === 'config'" class="ai-side-col">
        <section class="glass ai-config-card">
          <div class="ai-card-head">
            <h2>DeepSeek 接入配置</h2>
            <n-switch v-model:value="cfg.enabled" aria-label="启用 DeepSeek 实验性功能" @update:value="quickSaveToggle('enabled', $event)" />
          </div>

          <n-form label-placement="top" :show-feedback="false" class="ai-form">
            <n-form-item label="DeepSeek API Key">
              <div class="ai-key-row">
                <n-input
                  v-model:value="apiKeyInput"
                  type="password"
                  show-password-on="click"
                  :placeholder="hasApiKey ? `已保存（${apiKeyMasked}），留空保持不变` : '填写 sk- 开头的 DeepSeek API Key'"
                />
                <n-button v-if="hasApiKey" quaternary size="small" @click="clearKey">清除</n-button>
              </div>
            </n-form-item>

            <n-form-item label="API Base URL（兼容 OpenAI 协议）">
              <n-input v-model:value="cfg.base_url" placeholder="https://api.deepseek.com" />
            </n-form-item>

            <n-form-item label="默认模型（支持自动获取或手动输入）">
              <div class="ai-key-row">
                <n-select
                  v-model:value="cfg.model"
                  :options="modelOptions"
                  :consistent-menu-width="false"
                  :title="cfg.model"
                  class="ai-cfg-model-select"
                  filterable
                  tag
                  placeholder="deepseek-chat 或点击右侧获取"
                />
                <n-button secondary :loading="loadingModels" @click="loadModels(false)">获取模型</n-button>
              </div>
            </n-form-item>

            <n-form-item label="系统提示词（约束口语化回答）">
              <n-input
                :key="isMobile ? `prompt-${mobileTab}` : 'prompt-desktop'"
                v-model:value="cfg.system_prompt"
                type="textarea"
                class="ai-system-prompt"
                :autosize="isMobile ? { minRows: 4, maxRows: 8 } : { minRows: 3, maxRows: 5 }"
              />
            </n-form-item>

            <div class="ai-toggle-row">
              <div>
                <strong>流式分句播报</strong>
                <small>DeepSeek 每生成完一句立刻开读，显著压低首句等待时间</small>
              </div>
              <n-switch v-model:value="cfg.stream_speak" />
            </div>

            <div class="ai-toggle-row">
              <div>
                <strong>带入设备与服务状态</strong>
                <small>提问时附带当前音箱和投送状态，方便排查故障</small>
              </div>
              <n-switch v-model:value="cfg.include_context" />
            </div>

            <div class="ai-btn-row">
              <n-button type="primary" :loading="saving" class="ai-btn-grow" @click="saveConfig">保存接入配置</n-button>
              <n-button secondary :loading="testing" @click="testConnection">测试连接</n-button>
            </div>
            <p v-if="testResult" class="ai-test-result" :class="{ ok: testResult.ok, err: !testResult.ok }">
              {{ testResult.text }}
            </p>
          </n-form>
        </section>

        <!-- Optimization 4: Custom OpenAI-Compatible TTS Voice Engine -->
        <section class="glass ai-config-card">
          <div class="ai-card-head">
            <div>
              <h2>播报音色引擎（TTS）</h2>
              <small class="ai-sub-note">可选小爱原生朗读，或接入第三方真人音色经由局域网推流播放</small>
            </div>
            <span class="tts-engine-badge" :class="{ custom: cfg.tts_mode === 'openai' }">
              {{ cfg.tts_mode === 'openai' ? '真人推流' : '原生直连' }}
            </span>
          </div>

          <n-form label-placement="top" :show-feedback="false" class="ai-form">
            <div
              class="tts-mode-switch"
              :class="{ 'is-openai': cfg.tts_mode === 'openai' }"
              role="radiogroup"
              aria-label="播报音色引擎"
            >
              <div class="tts-mode-pill" aria-hidden="true"></div>
              <button
                type="button"
                role="radio"
                class="tts-mode-opt"
                :class="{ active: cfg.tts_mode === 'xiaoai' }"
                :aria-checked="cfg.tts_mode === 'xiaoai'"
                @click="cfg.tts_mode = 'xiaoai'"
              >
                <span class="tts-mode-icon" aria-hidden="true">
                  <svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
                    <path d="M11 5 6 9H3v6h3l5 4V5Z" />
                    <path d="M15.5 8.5a5 5 0 0 1 0 7" />
                    <path d="M18.5 6a8.5 8.5 0 0 1 0 12" />
                  </svg>
                </span>
                <span class="tts-mode-copy">
                  <strong>小爱原生 TTS</strong>
                  <span>低延迟 · 免配置</span>
                </span>
              </button>

              <button
                type="button"
                role="radio"
                class="tts-mode-opt"
                :class="{ active: cfg.tts_mode === 'openai' }"
                :aria-checked="cfg.tts_mode === 'openai'"
                @click="cfg.tts_mode = 'openai'"
              >
                <span class="tts-mode-icon" aria-hidden="true">
                  <svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
                    <path d="M4 12h2" />
                    <path d="M8 8v8" />
                    <path d="M12 5v14" />
                    <path d="M16 9v6" />
                    <path d="M20 11v2" />
                  </svg>
                </span>
                <span class="tts-mode-copy">
                  <strong>第三方真人音色</strong>
                  <span>拟真音色 · 推流</span>
                </span>
              </button>
            </div>

            <div class="tts-collapse" :class="{ open: cfg.tts_mode === 'xiaoai' }">
              <div class="tts-collapse-inner">
                <div class="tts-collapse-body">
                  <div class="tts-native-note">
                    <b aria-hidden="true"></b>
                    <span>直接使用音箱内置小爱声线播报，首句响应最快，无需额外 TTS 服务。</span>
                  </div>
                </div>
              </div>
            </div>

            <div class="tts-collapse" :class="{ open: cfg.tts_mode === 'openai' }">
              <div class="tts-collapse-inner">
                <div class="tts-collapse-body">
                  <div class="tts-preset-row">
                    <span class="tts-preset-label">快捷模板</span>
                    <button type="button" class="tts-preset-chip" @click="applyTtsPreset('edge')">Edge-TTS 本地</button>
                    <button type="button" class="tts-preset-chip" @click="applyTtsPreset('siliconflow')">硅基流动</button>
                    <button type="button" class="tts-preset-chip" @click="applyTtsPreset('openai')">OpenAI TTS</button>
                  </div>

                  <n-form-item label="TTS API 地址（OpenAI /v1/audio/speech 兼容）">
                    <n-input v-model:value="cfg.tts_base_url" placeholder="例如 https://api.siliconflow.cn 或本地 Edge-TTS 网关" />
                  </n-form-item>
                  <n-form-item label="TTS API Key（本地无鉴权网关可留空）">
                    <div class="ai-key-row">
                      <n-input
                        v-model:value="ttsKeyInput"
                        type="password"
                        show-password-on="click"
                        :placeholder="hasTtsApiKey ? `已保存（${ttsApiKeyMasked}），留空保持不变` : '选填，第三方 TTS 密钥'"
                      />
                      <n-button v-if="hasTtsApiKey" quaternary size="small" @click="clearTtsKey">清除</n-button>
                    </div>
                  </n-form-item>
                  <div class="ai-inline-grid">
                    <n-form-item label="TTS 模型">
                      <n-input v-model:value="cfg.tts_model" placeholder="tts-1 / CosyVoice2" />
                    </n-form-item>
                    <n-form-item label="音色 Voice">
                      <n-input v-model:value="cfg.tts_voice" placeholder="zh-CN-XiaoxiaoNeural" />
                    </n-form-item>
                  </div>
                  <p class="ai-caveat">合成的 MP3 通过 MiAir Plus 内置局域网音频服务推送给小爱播放；异常时自动回退小爱原生朗读。</p>
                </div>
              </div>
            </div>

            <n-button secondary block :loading="saving" @click="saveConfig">保存音色设置</n-button>
          </n-form>
        </section>

        <!-- Tier 2: XiaoAI Voice Trigger Takeover + Preemptive Interrupt + Keep-Alive -->
        <section class="glass ai-config-card">
          <div class="ai-card-head">
            <div>
              <h2>小爱语音接管</h2>
              <small class="ai-sub-note">轮询对话记录、抢占打断原声、支持连续对话免前缀</small>
            </div>
            <n-switch v-model:value="cfg.voice_takeover" aria-label="开启小爱语音接管" @update:value="quickSaveToggle('voice_takeover', $event)" />
          </div>

          <n-form label-placement="top" :show-feedback="false" class="ai-form">
            <n-form-item label="触发词（用逗号或顿号分隔，留空则接管全部对话）">
              <n-input v-model:value="prefixText" placeholder="例如：请问、问一下、帮我问、deepseek" />
            </n-form-item>

            <div class="ai-inline-grid">
              <n-form-item label="抢占打断短语">
                <n-input v-model:value="cfg.interrupt_prompt" maxlength="32" placeholder="稍等（留空关闭）" />
              </n-form-item>
              <n-form-item label="连续对话（秒）">
                <n-input-number v-model:value="cfg.keep_alive_sec" :min="0" :max="180" :precision="0" />
              </n-form-item>
            </div>

            <n-form-item label="语音停止 / 退出词">
              <n-input v-model:value="exitText" placeholder="例如：闭嘴、停止、退出对话、退下" />
            </n-form-item>

            <div class="ai-inline-grid">
              <n-form-item label="监听音箱">
                <n-select v-model:value="cfg.default_speaker" :options="speakerOptions" placeholder="自动选择首台" />
              </n-form-item>
              <n-form-item label="轮询间隔（秒）">
                <n-input-number v-model:value="cfg.poll_seconds" :min="1" :max="15" :precision="0" />
              </n-form-item>
            </div>

            <div class="ai-voice-status">
              <div>
                <span>监听状态</span>
                <strong>{{ engineStatus?.active ? `运行中 · ${engineStatus.speaker_name}` : '未启动' }}</strong>
              </div>
              <div>
                <span>已接管次数</span>
                <strong>{{ engineStatus?.trigger_count || 0 }} 次</strong>
              </div>
              <div v-if="engineStatus?.last_poll || engineStatus?.last_heard_query" class="ai-voice-heard">
                <span>最后轮询 {{ formatShortTime(engineStatus?.last_poll) }}</span>
                <strong>{{ engineStatus?.last_heard_query ? `最近监听：「${engineStatus.last_heard_query}」` : '已连接小米云，等待小爱对话记录…' }}</strong>
              </div>
            </div>

            <n-alert v-if="engineStatus?.last_error" type="warning" style="font-size:12px">
              {{ engineStatus.last_error }}
            </n-alert>

            <p class="ai-caveat">
              说明：命中触发词后进入连续对话窗口（设为 0 可关闭），窗口内追问免喊前缀词；说出停止词或超时自动退出。API Key 与 TTS 密钥仅存于后端私有配置，导出备份时自动剔除。
            </p>

            <n-button secondary block :loading="saving" @click="saveConfig">保存语音接管设置</n-button>
          </n-form>
        </section>
      </aside>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref } from 'vue'
import { NAlert, NButton, NForm, NFormItem, NIcon, NInput, NInputNumber, NSelect, NSwitch, useMessage } from 'naive-ui'
import { SparklesOutline, VolumeHighOutline, StopCircleOutline } from '@vicons/ionicons5'
import {
  clearAIHistory,
  fetchAIConfig,
  fetchAIModels,
  saveAIConfig,
  speakAIText,
  stopAISpeak,
  streamAIChat,
  type AIEngineStatus,
  type ChatMessage,
} from '@/api/ai'
import { fetchSpeakers, type SpeakerStatus } from '@/api/speakers'
import GlassSegmented, { type SegmentedOption } from '@/components/GlassSegmented.vue'
import { useViewport } from '@/composables/useIsMobile'

interface UIMessage {
  id: string
  role: 'user' | 'assistant'
  content: string
  reasoning?: string
  model?: string
  source?: 'web' | 'voice'
  speaker?: string
  spoken?: boolean
  streaming?: boolean
  statusText?: string
  error?: string
}

const message = useMessage()
const { isMobile } = useViewport()
const mobileTab = ref<'chat' | 'config'>('chat')
const mobileTabOptions: SegmentedOption[] = [
  { label: 'DeepSeek 对话', value: 'chat' },
  { label: '配置与语音接管', value: 'config' },
]

const cfg = reactive({
  enabled: false,
  base_url: 'https://api.deepseek.com',
  model: 'deepseek-chat',
  system_prompt: '',
  auto_speak: false,
  stream_speak: true,
  default_speaker: '',
  voice_takeover: false,
  interrupt_prompt: '稍等',
  keep_alive_sec: 45,
  poll_seconds: 1,
  include_context: true,
  tts_mode: 'xiaoai' as 'xiaoai' | 'openai',
  tts_base_url: '',
  tts_model: 'tts-1',
  tts_voice: 'zh-CN-XiaoxiaoNeural',
})

const hasApiKey = ref(false)
const apiKeyMasked = ref('')
const apiKeyInput = ref('')
const hasTtsApiKey = ref(false)
const ttsApiKeyMasked = ref('')
const ttsKeyInput = ref('')
const prefixText = ref('请问、问一下、帮我问、deepseek')
const exitText = ref('闭嘴、停止、退出对话、结束对话、退下')
const engineStatus = ref<AIEngineStatus | null>(null)
const speakers = ref<SpeakerStatus[]>([])

const activeModel = ref('deepseek-chat')
const selectedSpeaker = ref('')
const draft = ref('')
const streaming = ref(false)
const saving = ref(false)
const testing = ref(false)
const testResult = ref<{ ok: boolean; text: string } | null>(null)
const loadingModels = ref(false)
const speakingId = ref('')
const fetchedModels = ref<string[]>([])
const messages = ref<UIMessage[]>([])
const feedRef = ref<HTMLElement | null>(null)

let abortController: AbortController | null = null
let pollTimer: ReturnType<typeof setInterval> | undefined

const knownModelLabels: Record<string, string> = {
  'deepseek-chat': 'DeepSeek-V3',
  'deepseek-reasoner': 'DeepSeek-R1 深度思考',
}

const modelOptions = computed(() => {
  const list = fetchedModels.value.length ? [...fetchedModels.value] : ['deepseek-chat', 'deepseek-reasoner']
  for (const extra of [cfg.model, activeModel.value]) {
    if (extra && !list.includes(extra)) list.push(extra)
  }
  return list.map((id) => ({ label: knownModelLabels[id] || id, value: id }))
})

const quickPrompts = [
  '帮我检查当前音箱和投送服务状态',
  '用一句话解释 AirPlay 2 和 DLNA 的区别',
  '帮我写一段 30 字的早安音乐播报词',
]

const speakerOptions = computed(() => [
  { label: '自动选择首台音箱', value: '' },
  ...speakers.value.filter((s) => s.enabled).map((s) => ({ label: s.dlna_name || s.name, value: s.did })),
])

function activeModelLabel(m?: string) {
  if (m === 'deepseek-reasoner') return 'DeepSeek-R1'
  if (!m || m === 'deepseek-chat') return 'DeepSeek-V3'
  return m
}

function applyTtsPreset(kind: 'edge' | 'siliconflow' | 'openai') {
  if (kind === 'edge') {
    cfg.tts_base_url = 'http://127.0.0.1:5050'
    cfg.tts_model = 'tts-1'
    cfg.tts_voice = 'zh-CN-XiaoxiaoNeural'
    message.info('已填入 Edge-TTS 本地网关模板，请按实际地址调整')
  } else if (kind === 'siliconflow') {
    cfg.tts_base_url = 'https://api.siliconflow.cn'
    cfg.tts_model = 'FunAudioLLM/CosyVoice2-0.5B'
    cfg.tts_voice = 'FunAudioLLM/CosyVoice2-0.5B:anna'
    message.info('已填入硅基流动 CosyVoice2 模板，请填写对应 API Key')
  } else {
    cfg.tts_base_url = 'https://api.openai.com'
    cfg.tts_model = 'tts-1'
    cfg.tts_voice = 'nova'
    message.info('已填入 OpenAI TTS 模板')
  }
}

function parsePrefixes(raw: string): string[] {
  return raw
    .split(/[，,、;\n]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

function scrollToBottom() {
  void nextTick(() => {
    if (feedRef.value) {
      feedRef.value.scrollTop = feedRef.value.scrollHeight
    }
  })
}

function applyConfigResponse(data: Awaited<ReturnType<typeof fetchAIConfig>>, hydrateHistory = false) {
  cfg.enabled = data.enabled
  cfg.base_url = data.base_url || 'https://api.deepseek.com'
  cfg.model = data.model || 'deepseek-chat'
  cfg.system_prompt = data.system_prompt || ''
  cfg.auto_speak = data.auto_speak
  cfg.stream_speak = data.stream_speak ?? true
  cfg.default_speaker = data.default_speaker || ''
  cfg.voice_takeover = data.voice_takeover
  cfg.interrupt_prompt = data.interrupt_prompt ?? '稍等'
  cfg.keep_alive_sec = data.keep_alive_sec ?? 45
  cfg.poll_seconds = data.poll_seconds || 1
  cfg.include_context = data.include_context
  cfg.tts_mode = data.tts_mode === 'openai' ? 'openai' : 'xiaoai'
  cfg.tts_base_url = data.tts_base_url || ''
  cfg.tts_model = data.tts_model || 'tts-1'
  cfg.tts_voice = data.tts_voice || 'zh-CN-XiaoxiaoNeural'
  hasApiKey.value = data.has_api_key
  apiKeyMasked.value = data.api_key_masked || ''
  hasTtsApiKey.value = Boolean(data.has_tts_api_key)
  ttsApiKeyMasked.value = data.tts_api_key_masked || ''
  prefixText.value = (data.trigger_prefixes || []).join('、')
  exitText.value = (data.exit_keywords || []).join('、')
  engineStatus.value = data.status
  if (!activeModel.value) activeModel.value = cfg.model
  if (!selectedSpeaker.value && cfg.default_speaker) selectedSpeaker.value = cfg.default_speaker

  if (hydrateHistory && !messages.value.length && data.status?.recent_turns?.length) {
    const restored: UIMessage[] = []
    for (const t of [...data.status.recent_turns].reverse()) {
      restored.push({ id: `${t.id}-u`, role: 'user', content: t.query, source: t.source, speaker: t.speaker })
      restored.push({
        id: `${t.id}-a`,
        role: 'assistant',
        content: t.answer,
        reasoning: t.reasoning,
        source: t.source,
        speaker: t.speaker,
        spoken: t.spoken,
        error: t.error,
      })
    }
    messages.value = restored
    scrollToBottom()
  }
}

async function loadModels(silent = false) {
  if (loadingModels.value) return
  if (!hasApiKey.value && !apiKeyInput.value.trim()) {
    if (!silent) message.warning('请先填写或保存 API Key 再获取模型列表')
    return
  }
  loadingModels.value = true
  try {
    const models = await fetchAIModels({
      base_url: cfg.base_url,
      api_key: apiKeyInput.value.trim() || undefined,
    })
    if (models.length) {
      fetchedModels.value = models
      if (!models.includes(cfg.model)) cfg.model = models[0]
      if (!models.includes(activeModel.value)) activeModel.value = cfg.model
      if (!silent) message.success(`已自动获取到 ${models.length} 个可用模型`)
    }
  } catch (e: any) {
    if (!silent) message.error(e?.response?.data?.detail || '获取模型列表失败')
  } finally {
    loadingModels.value = false
  }
}

async function loadInitial() {
  try {
    const [aiData, spList] = await Promise.all([fetchAIConfig(), fetchSpeakers().catch(() => [] as SpeakerStatus[])])
    speakers.value = spList
    activeModel.value = aiData.model || 'deepseek-chat'
    selectedSpeaker.value = aiData.default_speaker || ''
    applyConfigResponse(aiData, true)
    if (aiData.has_api_key) {
      void loadModels(true)
    }
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '读取 DeepSeek 配置失败')
  }
}

async function refreshStatus() {
  if (streaming.value || saving.value) return
  try {
    const data = await fetchAIConfig()
    engineStatus.value = data.status
  } catch {
    /* silent background refresh */
  }
}

async function saveConfig() {
  saving.value = true
  try {
    const enteredNewKey = Boolean(apiKeyInput.value.trim())
    const nextEnabled = enteredNewKey && !hasApiKey.value && !cfg.enabled ? true : cfg.enabled
    const data = await saveAIConfig({
      enabled: nextEnabled,
      base_url: cfg.base_url,
      api_key: apiKeyInput.value.trim() || undefined,
      model: cfg.model,
      system_prompt: cfg.system_prompt,
      auto_speak: cfg.auto_speak,
      stream_speak: cfg.stream_speak,
      default_speaker: cfg.default_speaker,
      voice_takeover: cfg.voice_takeover,
      trigger_prefixes: parsePrefixes(prefixText.value),
      exit_keywords: parsePrefixes(exitText.value),
      interrupt_prompt: cfg.interrupt_prompt,
      keep_alive_sec: cfg.keep_alive_sec,
      poll_seconds: cfg.poll_seconds,
      include_context: cfg.include_context,
      tts_mode: cfg.tts_mode,
      tts_base_url: cfg.tts_base_url,
      tts_api_key: ttsKeyInput.value.trim() || undefined,
      tts_model: cfg.tts_model,
      tts_voice: cfg.tts_voice,
    })
    apiKeyInput.value = ''
    ttsKeyInput.value = ''
    applyConfigResponse(data)
    activeModel.value = data.model || 'deepseek-chat'
    message.success('DeepSeek、音色与语音接管配置已保存')
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '保存失败')
  } finally {
    saving.value = false
  }
}

function formatShortTime(iso?: string): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '—'
  return d.toLocaleTimeString('zh-CN', { hour12: false })
}

async function testConnection() {
  if (testing.value) return
  if (!hasApiKey.value && !apiKeyInput.value.trim()) {
    testResult.value = { ok: false, text: '请先填写或保存 API Key 再测试连接' }
    message.warning('请先填写 API Key')
    return
  }
  testing.value = true
  testResult.value = null
  const t0 = performance.now()
  try {
    const models = await fetchAIModels({
      base_url: cfg.base_url,
      api_key: apiKeyInput.value.trim() || undefined,
    })
    const ms = Math.round(performance.now() - t0)
    if (models.length) {
      fetchedModels.value = models
      if (!models.includes(cfg.model)) cfg.model = models[0]
      if (!models.includes(activeModel.value)) activeModel.value = cfg.model
    }
    testResult.value = { ok: true, text: `连接成功（${ms} ms · 已识别 ${models.length} 个模型）` }
    message.success(`DeepSeek 接口连通正常（${ms} ms）`)
  } catch (e: any) {
    const reason = e?.response?.data?.detail || e?.message || '连接失败'
    testResult.value = { ok: false, text: `连接失败：${reason}` }
    message.error(reason)
  } finally {
    testing.value = false
  }
}

async function quickSaveToggle(field: 'enabled' | 'auto_speak' | 'voice_takeover', val: boolean) {
  try {
    const data = await saveAIConfig({ [field]: val })
    applyConfigResponse(data)
    if (field === 'voice_takeover') {
      message.success(val ? '小爱语音接管已开启' : '小爱语音接管已关闭')
    }
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '更新失败')
  }
}

async function clearKey() {
  saving.value = true
  try {
    const data = await saveAIConfig({ clear_api_key: true })
    apiKeyInput.value = ''
    applyConfigResponse(data)
    message.success('已清除 API Key')
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '清除失败')
  } finally {
    saving.value = false
  }
}

async function clearTtsKey() {
  saving.value = true
  try {
    const data = await saveAIConfig({ clear_tts_api_key: true })
    ttsKeyInput.value = ''
    applyConfigResponse(data)
    message.success('已清除 TTS API Key')
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '清除失败')
  } finally {
    saving.value = false
  }
}

function usePrompt(p: string) {
  draft.value = p
  if (cfg.enabled && hasApiKey.value && !streaming.value) {
    void send()
  }
}

function abortStream() {
  abortController?.abort()
  abortController = null
  streaming.value = false
}

async function send() {
  const text = draft.value.trim()
  if (!text || streaming.value) return
  if (!cfg.enabled || !hasApiKey.value) {
    message.warning('请先开启实验性开关并保存 DeepSeek API Key')
    return
  }

  draft.value = ''
  const userMsg: UIMessage = { id: `u-${Date.now()}`, role: 'user', content: text, source: 'web' }
  // Use reactive() so streaming mutations trigger immediate Vue re-renders on every chunk.
  const assistantMsg = reactive<UIMessage>({
    id: `a-${Date.now() + 1}`,
    role: 'assistant',
    content: '',
    reasoning: '',
    model: activeModel.value,
    source: 'web',
    streaming: true,
    statusText: `正在请求 ${activeModel.value}…`,
  })
  messages.value.push(userMsg, assistantMsg)
  scrollToBottom()

  const history: ChatMessage[] = messages.value
    .filter((m) => !m.streaming && m.content.trim())
    .slice(-16)
    .map((m) => ({ role: m.role, content: m.content }))

  streaming.value = true
  abortController = new AbortController()
  let receivedAny = false
  try {
    await streamAIChat(
      {
        messages: history,
        model: activeModel.value,
        speaker_did: selectedSpeaker.value,
        auto_speak: cfg.auto_speak,
        include_context: cfg.include_context,
      },
      (ev) => {
        if (ev.status === 'connecting') {
          assistantMsg.statusText = `已连接后端，等待 ${ev.model || activeModel.value} 首字返回…`
        }
        if (ev.reasoning) {
          receivedAny = true
          assistantMsg.statusText = '深度思考中…'
          assistantMsg.reasoning = (assistantMsg.reasoning || '') + ev.reasoning
        }
        if (ev.delta) {
          receivedAny = true
          assistantMsg.statusText = '流式输出中'
          assistantMsg.content += ev.delta
        }
        if (ev.error) {
          receivedAny = true
          assistantMsg.error = ev.error
        }
        if (ev.spoken) assistantMsg.spoken = true
        if (ev.speak_error) message.warning(`音箱朗读失败：${ev.speak_error}`)
        if (ev.done) {
          assistantMsg.streaming = false
          assistantMsg.statusText = ''
        }
        scrollToBottom()
      },
      abortController.signal,
    )
    if (!receivedAny && !assistantMsg.error) {
      assistantMsg.error = '未收到模型回复，请点击右侧「测试连接」或在「日志」页查看调用详情'
    }
  } catch (e: any) {
    if (e?.name !== 'AbortError') {
      assistantMsg.error = e?.message || '请求失败'
    } else if (!assistantMsg.content && !assistantMsg.reasoning) {
      assistantMsg.error = '已手动停止本次生成'
    }
  } finally {
    assistantMsg.streaming = false
    assistantMsg.statusText = ''
    streaming.value = false
    abortController = null
    scrollToBottom()
  }
}

async function speakMessage(msg: UIMessage) {
  speakingId.value = msg.id
  try {
    const res = await speakAIText(selectedSpeaker.value, msg.content)
    msg.spoken = true
    message.success(res.message)
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '音箱朗读失败')
  } finally {
    speakingId.value = ''
  }
}

async function stopPlayback() {
  try {
    const res = await stopAISpeak(selectedSpeaker.value)
    message.info(res.message)
  } catch (e: any) {
    message.error(e?.response?.data?.detail || '停止失败')
  }
}

async function resetChat() {
  messages.value = []
  try {
    await clearAIHistory()
  } catch {
    /* ignore */
  }
}

onMounted(() => {
  void loadInitial()
  pollTimer = setInterval(() => void refreshStatus(), 5000)
})
onUnmounted(() => {
  abortStream()
  if (pollTimer) clearInterval(pollTimer)
})
</script>
