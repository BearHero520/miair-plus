import http from './http'

export interface SpeakerSetting {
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
}

export interface EQProfile {
  id: string
  name: string
  bands: number[]
}

export interface MultiRoomConfig {
  enabled: boolean
  speakers: string[]
}

export interface SleepTimerState {
  active: boolean
  ends_at?: string
  remaining_seconds: number
  duration_minutes: number
}

export interface Settings {
  auto_check_update: boolean
  airplay2_port: number
  airplay2_running?: boolean
  airplay2_error?: string
  miplay_enabled?: boolean
  miplay_name?: string
  miplay_port?: number
  miplay_target?: string
  miplay_device_type?: string
  miplay_running?: boolean
  miplay_active?: boolean
  miplay_error?: string
  version: string
  engine_version: string
  hostname: string
  dlna_port: number
  auto_play_on_set_uri: boolean
  mi_did: string
  has_account: boolean
  cookie: string
  dlna_running: boolean
  renderers_count: number
  auto_resume_on_interrupt: boolean
  resume_delay_seconds: number
  default_volume: number
  follow_device_volume: boolean
  auto_restart: boolean
  default_cover_url: string
  default_audio_id: string
  audio_eq_preset?: string
  audio_eq_bands?: number[]
  audio_eq_profiles?: EQProfile[]
  audio_loudness?: boolean
  audio_bitrate?: number
  multi_room?: MultiRoomConfig
  touchscreen_lyrics: boolean
  notify_type: string
  notify_feishu_webhook: string
  notify_feishu_secret: string
  notify_wxpusher_spt: string
  speakers: Record<string, SpeakerSetting>
  need_use_play_music_api: string[]
  device_list?: { miotDID: string; hardware: string; name: string }[]
}

export async function fetchSettings(needDeviceList = false): Promise<Settings> {
  const { data } = await http.get('/settings', {
    params: { need_device_list: needDeviceList },
  })
  return data
}

export async function saveSettings(payload: Partial<Settings> & { password?: string; account?: string }) {
  const { data } = await http.post('/settings', payload)
  return data
}

export async function stopMultiRoom(): Promise<{ ok: boolean; stopped: number }> {
  const { data } = await http.post('/multiroom/stop')
  return data
}

export async function startMultiRoomCalibration(): Promise<{ ok: boolean; started: number; calibration_active: boolean; message?: string }> {
  const { data } = await http.post('/multiroom/calibrate')
  return data
}

export async function stopMultiRoomCalibration(): Promise<{ ok: boolean; stopped: number; calibration_active: boolean }> {
  const { data } = await http.post('/multiroom/calibrate/stop')
  return data
}

export async function setSleepTimer(minutes: number): Promise<{ ok: boolean; sleep_timer: SleepTimerState }> {
  const { data } = await http.post('/sleep_timer', { minutes })
  return data
}

export interface SystemStatus {
  ffmpeg_available?: boolean
  miplay_enabled?: boolean
  miplay_running?: boolean
  miplay_active?: boolean
  miplay_error?: string
  audio_eq_preset?: string
  audio_eq_bands?: number[]
  audio_eq_profiles?: EQProfile[]
  audio_loudness?: boolean
  audio_bitrate?: number
  multi_room?: MultiRoomConfig
  calibration_active?: boolean
  sleep_timer?: SleepTimerState
  version: string
  dlna_running: boolean
  renderers_count: number
  hostname: string
  dlna_port: number
  has_account: boolean
  logged_in: boolean
  /** serviceToken 剩余有效期 (小时), 负数=已过期; null=未知 */
  service_token_remaining_hours?: number | null
  uptime_seconds: number
  memory_mb: number | null
  /** 内存口径: cgroup=容器(与 docker stats 一致) / pss / rss / peak */
  memory_source?: 'cgroup' | 'pss' | 'rss' | 'peak' | 'unknown'
  /** 进程 CPU 占用率 (%), 轮询窗口均值; 首次调用无基线为 null */
  cpu_percent?: number | null
  /** 数据目录所在文件系统剩余空间 (GB) */
  disk_free_gb?: number | null
  python_version?: string
  arch?: string
}

export async function fetchStatus(): Promise<SystemStatus> {
  const { data } = await http.get('/status')
  return data
}

export async function fetchLogs(limit = 200): Promise<{ lines: string[] }> {
  const { data } = await http.get('/logs', { params: { limit } })
  return data
}

export type LogLevel = 'debug' | 'info' | 'warning' | 'error'

export async function fetchLogLevel(): Promise<{ level: LogLevel }> {
  const { data } = await http.get('/logs/level')
  return data
}

export async function setLogLevel(level: LogLevel) {
  const { data } = await http.post('/logs/level', { level })
  return data
}

/** 下载完整日志文件 (带鉴权头, 以 blob 取回后浏览器另存) */
export async function downloadLogs(): Promise<void> {
  const resp = await http.get('/logs/download', { responseType: 'blob' })
  const url = URL.createObjectURL(resp.data)
  const a = document.createElement('a')
  a.href = url
  a.download = 'miair.log'
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

export interface UpdateInfo {
  checked_at?: string
  current: string
  latest: string | null
  update_available: boolean
  release_url?: string
  release_name?: string
  published_at?: string
  notes?: string
  error?: string
}

export async function checkUpdate(force = false): Promise<UpdateInfo> {
  const { data } = await http.get('/system/check_update', { params: { force } })
  return data
}

export async function restartServices() {
  const { data } = await http.post('/system/restart_services')
  return data
}

export async function restartProcess() {
  const { data } = await http.post('/system/restart_process')
  return data
}

export interface NotifyTestResult {
  ok: boolean
  results: { feishu?: boolean; wxpusher?: boolean }
}

export async function testNotify(): Promise<NotifyTestResult> {
  const { data } = await http.post('/system/notify/test')
  return data
}

export interface ConfigBackup {
  format: 'miair-plus'
  schema_version: number
  app_version: string
  exported_at: string
  settings: Record<string, unknown>
  alarms: unknown[]
}

export async function exportConfig(): Promise<void> {
  const {data} = await http.get('/settings/export')
  const url = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], {type: 'application/json'}))
  const link = document.createElement('a')
  link.href = url
  link.download = `miair-plus-config-${new Date().toISOString().slice(0,10)}.json`
  document.body.appendChild(link)
  link.click()
  link.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export async function importConfig(backup: ConfigBackup): Promise<{message: string; skipped_speakers: number}> {
  return (await http.post('/settings/import', backup)).data
}
