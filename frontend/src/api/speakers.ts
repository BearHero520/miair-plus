import http from './http'

export interface SpeakerStatus {
  did: string
  name: string
  dlna_name: string
  hardware: string
  type?: string
  audio_device?: string
  audio_bus?: string
  delay_ms?: number
  auto_delay?: boolean
  bitrate?: number
  enabled: boolean
  compatibility_mode: boolean
  udn: string
  transport_state: string
  current_uri: string
  airplay_active: boolean
  airplay_client: string
  volume?: number
  name_sync?: "idle" | "pending" | "synced" | "failed"
  name_sync_error?: string
}

export interface LocalAudioDevice {
  did: string
  card_index: number
  card_id: string
  device_index: number
  name: string
  card_name: string
  pcm_name: string
  alsa_name: string
  alsa_device?: string
  bus: 'usb' | 'pci' | 'hdmi' | 'virtual' | 'other' | string
  is_usb?: boolean
  hardware?: string
  usb_vendor?: string
  usb_product?: string
}

export interface SavedLocalSpeaker {
  did: string
  name: string
  dlna_name?: string
  hardware?: string
  type?: string
  audio_device?: string
  audio_bus?: string
  delay_ms?: number
  auto_delay?: boolean
  bitrate?: number
  enabled: boolean
}

export interface LocalAudioDiagnostics {
  platform: string
  supported: boolean
  dev_snd_exists: boolean
  dev_snd_accessible: boolean
  alsa_config_path: string
  backend: string
  backend_ready: boolean
  devices: LocalAudioDevice[]
  status: string
  hint: string
  saved_speakers: Record<string, SavedLocalSpeaker>
}

export interface CloudDevice {
  miotDID: string
  hardware: string
  name: string
}

export async function fetchSpeakers(): Promise<SpeakerStatus[]> {
  const { data } = await http.get('/speakers')
  return data
}

export async function fetchCloudDevices(): Promise<{ devices: CloudDevice[]; error?: string }> {
  const { data } = await http.get('/devices')
  return data
}

export async function renameSpeaker(did: string, dlnaName: string) {
  const { data } = await http.post(`/speakers/${did}/rename`, { dlna_name: dlnaName })
  return data
}

// 切换音箱兼容模式 (写入配置并热重启 DLNA/AirPlay 服务)
export async function setCompatibilityMode(did: string, value: boolean) {
  const { data } = await http.post('/settings', {
    speakers: { [did]: { compatibility_mode: value } },
  })
  return data
}

// 单独调节某台音箱的音量（0-100），不干扰全屋其他房间音量
export async function setSpeakerVolume(did: string, volume: number) {
  const { data } = await http.post(`/speakers/${did}/volume`, { volume })
  return data
}

// 快捷控制音箱播放状态（play / pause / stop），全屋开启时自动联动成员
export async function controlSpeaker(did: string, action: 'play' | 'pause' | 'stop') {
  const { data } = await http.post(`/speakers/${did}/control`, { action })
  return data
}

export async function fetchLocalAudioDevices(): Promise<LocalAudioDiagnostics> {
  const { data } = await http.get('/local-audio/devices')
  return data
}

export async function toggleLocalAudioDevice(payload: {
  did: string
  name?: string
  dlna_name?: string
  audio_device?: string
  audio_bus?: string
  hardware?: string
  enabled: boolean
  delay_ms?: number
  auto_delay?: boolean
}) {
  const { data } = await http.post('/local-audio/enable', payload)
  return data
}

export async function removeLocalAudioDevice(did: string) {
  const { data } = await http.delete(`/local-audio/${encodeURIComponent(did)}`)
  return data
}

export async function testLocalAudioDevice(audioDevice: string): Promise<{ ok: boolean; message?: string }> {
  const { data } = await http.post('/local-audio/test', { audio_device: audioDevice })
  return data
}

export interface LocalDelayCalibration {
  ok: boolean
  recommended_ms: number
  method: 'live_stream' | 'rpc_probe' | 'bitrate_estimate' | string
  bitrate_kbps: number
  peer_count: number
  detail: string
}

export async function calibrateLocalAudioDelay(did: string): Promise<LocalDelayCalibration> {
  const { data } = await http.post('/local-audio/calibrate', { did })
  return data
}

export async function setSpeakerDelay(did: string, delayMs: number, autoDelay?: boolean) {
  const payload: Record<string, unknown> = { delay_ms: delayMs }
  if (typeof autoDelay === 'boolean') payload.auto_delay = autoDelay
  const { data } = await http.post(`/speakers/${encodeURIComponent(did)}/delay`, payload)
  return data
}

export async function setSpeakerBitrate(did: string, bitrate: number) {
  const { data } = await http.post(`/speakers/${encodeURIComponent(did)}/bitrate`, { bitrate })
  return data
}
