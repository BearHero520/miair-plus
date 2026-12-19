import http from './http'
import { appURL } from '@/utils/basePath'
import { useAuthStore } from '@/stores/auth'

export interface AITurn {
  id: string
  time: string
  source: 'web' | 'voice'
  speaker?: string
  query: string
  reasoning?: string
  answer: string
  spoken: boolean
  error?: string
}

export interface AIEngineStatus {
  active: boolean
  speaker_did?: string
  speaker_name?: string
  last_poll?: string
  last_error?: string
  last_heard_query?: string
  last_heard_time?: string
  trigger_count: number
  keep_alive_active?: boolean
  keep_alive_until?: string
  recent_turns: AITurn[]
}

export interface AIConfigResponse {
  enabled: boolean
  base_url: string
  has_api_key: boolean
  api_key_masked: string
  model: string
  system_prompt: string
  auto_speak: boolean
  stream_speak: boolean
  default_speaker: string
  voice_takeover: boolean
  trigger_prefixes: string[]
  exit_keywords: string[]
  interrupt_prompt: string
  keep_alive_sec: number
  poll_seconds: number
  include_context: boolean
  tts_mode: 'xiaoai' | 'openai'
  tts_base_url: string
  has_tts_api_key: boolean
  tts_api_key_masked: string
  tts_model: string
  tts_voice: string
  status: AIEngineStatus
}

export interface AIConfigPatch {
  enabled?: boolean
  base_url?: string
  api_key?: string
  clear_api_key?: boolean
  model?: string
  system_prompt?: string
  auto_speak?: boolean
  stream_speak?: boolean
  default_speaker?: string
  voice_takeover?: boolean
  trigger_prefixes?: string[]
  exit_keywords?: string[]
  interrupt_prompt?: string
  keep_alive_sec?: number
  poll_seconds?: number
  include_context?: boolean
  tts_mode?: 'xiaoai' | 'openai'
  tts_base_url?: string
  tts_api_key?: string
  clear_tts_api_key?: boolean
  tts_model?: string
  tts_voice?: string
}

export interface ChatMessage {
  role: 'user' | 'assistant'
  content: string
}

export interface StreamEvent {
  status?: string
  model?: string
  delta?: string
  reasoning?: string
  done?: boolean
  error?: string
  spoken?: boolean
  speaker_name?: string
  speak_error?: string
}

export async function fetchAIConfig(): Promise<AIConfigResponse> {
  const { data } = await http.get('/ai/config')
  return data
}

export async function saveAIConfig(patch: AIConfigPatch): Promise<AIConfigResponse> {
  const { data } = await http.post('/ai/config', patch)
  return data
}

export async function fetchAIModels(params?: { base_url?: string; api_key?: string }): Promise<string[]> {
  const { data } = await http.post('/ai/models', params || {})
  return Array.isArray(data?.models) ? data.models : []
}

export async function speakAIText(speakerDid: string, text: string): Promise<{ ok: boolean; speaker_name: string; message: string }> {
  const { data } = await http.post('/ai/speak', { speaker_did: speakerDid, text })
  return data
}

export async function stopAISpeak(speakerDid: string): Promise<{ ok: boolean; message: string }> {
  const { data } = await http.post('/ai/stop', { speaker_did: speakerDid })
  return data
}

export async function clearAIHistory(): Promise<void> {
  await http.delete('/ai/history')
}

export async function streamAIChat(
  payload: {
    messages: ChatMessage[]
    model?: string
    speaker_did?: string
    auto_speak?: boolean
    include_context?: boolean
  },
  onEvent: (ev: StreamEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const auth = useAuthStore()
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
    Accept: 'text/event-stream',
  }
  if (auth.token) {
    headers.Authorization = `Bearer ${auth.token}`
    headers['X-Miair-Authorization'] = `Bearer ${auth.token}`
  }

  const resp = await fetch(appURL('api/v1/ai/chat'), {
    method: 'POST',
    headers,
    body: JSON.stringify(payload),
    signal,
  })

  if (!resp.ok) {
    let detail = `请求失败（HTTP ${resp.status}）`
    try {
      const errJson = await resp.json()
      detail = errJson.detail || errJson.error || detail
    } catch {
      /* ignore */
    }
    throw new Error(detail)
  }

  const reader = resp.body?.getReader()
  if (!reader) throw new Error('浏览器不支持流式读取')

  const decoder = new TextDecoder()
  let buffer = ''

  const dispatchBlock = (block: string) => {
    const dataLines = block
      .split('\n')
      .map((l) => l.trim())
      .filter((l) => l.startsWith('data:'))
      .map((l) => l.slice(5).trim())
    if (!dataLines.length) return
    const raw = dataLines.join('\n')
    if (!raw || raw === '[DONE]') return
    try {
      onEvent(JSON.parse(raw) as StreamEvent)
    } catch {
      /* ignore malformed SSE chunk */
    }
  }

  while (true) {
    const { value, done } = await reader.read()
    if (done) break
    buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n')
    const parts = buffer.split('\n\n')
    buffer = parts.pop() || ''
    for (const part of parts) {
      dispatchBlock(part)
    }
  }
  buffer += decoder.decode().replace(/\r\n/g, '\n')
  if (buffer.trim()) {
    for (const part of buffer.split('\n\n')) {
      dispatchBlock(part)
    }
  }
}
