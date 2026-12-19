<template>
  <div class="viz-wrap">
    <div class="viz-head">
      <div class="viz-head-left">
        <span class="viz-pill" :class="{ live: isLivePCM, active: playing && !isLivePCM }">
          <b></b>{{ sourceCaption }}
        </span>
        <span class="viz-db-chip" :class="{ active: isLivePCM || playing, hot: dbHot }">
          {{ dbText }}
        </span>
      </div>
      <GlassSegmented
        :model-value="mode"
        :options="vizOptions"
        size="sm"
        class="viz-seg"
        aria-label="音频可视化模式"
        @update:model-value="setMode"
      />
    </div>
    <div ref="stageRef" class="viz-stage" :class="{ 'is-radial': mode === 'radial' }">
      <canvas ref="canvasRef" class="viz-canvas" :aria-label="canvasAriaLabel" />
      <div v-if="mode === 'bars'" class="viz-scale" aria-hidden="true">
        <span>60Hz</span><span>250Hz</span><span>1kHz</span><span>4kHz</span><span>16kHz</span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import GlassSegmented, { type SegmentedOption } from '@/components/GlassSegmented.vue'
import type { AudioTelemetry } from '@/composables/useWebSocket'
import { storage } from '@/utils/storage'

const props = defineProps<{
  audio: AudioTelemetry | null
  playing: boolean
  dark: boolean
  eqPreset?: string
  eqBands?: number[]
}>()

type VizMode = 'bars' | 'wave' | 'radial'
const VALID_MODES = new Set<VizMode>(['bars', 'wave', 'radial'])
const vizOptions: SegmentedOption[] = [
  { label: '柱状频谱', value: 'bars' },
  { label: '波状波形', value: 'wave' },
  { label: '极光声环', value: 'radial' },
]

const STORAGE_KEY = 'miair:viz-mode'
const saved = storage.getItem(STORAGE_KEY) as VizMode | null
const mode = ref<VizMode>(saved && VALID_MODES.has(saved) ? saved : 'bars')

function setMode(next: VizMode) {
  mode.value = next
  storage.setItem(STORAGE_KEY, next)
}

const isLivePCM = computed(() => Boolean(props.audio?.active))
const sourceCaption = computed(() => {
  if (props.audio?.active) {
    const khz = ((props.audio.sample_rate || 44100) / 1000).toFixed(1)
    const proto = props.audio.source === 'airplay2' ? 'AirPlay 2' : 'AirPlay'
    return `实时 PCM · ${proto} · ${khz} kHz`
  }
  if (props.playing) {
    return '流式投送中 · 动态声场'
  }
  return '声场待机 · 等待音频流'
})

const canvasAriaLabel = computed(() => {
  switch (mode.value) {
    case 'wave':
      return '实时音频波状波形图'
    case 'radial':
      return '实时音频极光声环图'
    default:
      return '实时音频柱状频谱图'
  }
})

const dbText = ref('-- dB')
const dbHot = ref(false)

const stageRef = ref<HTMLElement | null>(null)
const canvasRef = ref<HTMLCanvasElement | null>(null)

const BAR_COUNT = 24
const WAVE_COUNT = 48
const curBars = new Float32Array(BAR_COUNT)
const peakBars = new Float32Array(BAR_COUNT)
const curWave = new Float32Array(WAVE_COUNT)

let curEnergy = 0
let curBass = 0
let smoothDb = -60
let lastDbUpdate = 0

let rafId = 0
let observer: ResizeObserver | null = null
let cssWidth = 480
let cssHeight = 136

function resizeCanvas() {
  const stage = stageRef.value
  const canvas = canvasRef.value
  if (!stage || !canvas) return
  const rect = stage.getBoundingClientRect()
  cssWidth = Math.max(180, Math.floor(rect.width))
  cssHeight = Math.max(108, Math.floor(rect.height))
  const dpr = Math.min(window.devicePixelRatio || 1, 2)
  canvas.width = Math.floor(cssWidth * dpr)
  canvas.height = Math.floor(cssHeight * dpr)
  const ctx = canvas.getContext('2d')
  if (ctx) ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
}

function eqShapeGain(i: number, total: number, preset: string, bands?: number[]): number {
  const x = i / Math.max(1, total - 1)
  switch (preset) {
    case 'bass':
      return x < 0.3 ? 1.24 : x > 0.7 ? 0.9 : 0.98
    case 'vocal':
      return x > 0.28 && x < 0.72 ? 1.18 : 0.88
    case 'bright':
      return x > 0.55 ? 1.22 : 0.94
    case 'night':
      return 0.82
    case 'custom': {
      if (!bands || bands.length < 5) return 1
      const pos = x * 4
      const idx = Math.min(3, Math.floor(pos))
      const frac = pos - idx
      const db = bands[idx] + (bands[idx + 1] - bands[idx]) * frac
      return Math.max(0.65, Math.min(1.42, 1 + db * 0.032))
    }
    default:
      return 1
  }
}

// Smooth multi-stop aurora color interpolation around the ring (0..1 -> RGB tuple).
const AURORA_LIGHT: [number, number, number][] = [
  [234, 120, 14],  // Warm Amber
  [236, 72, 126],  // Coral Rose
  [139, 92, 246],  // Electric Violet
  [14, 165, 233],  // Sky Cyan
  [16, 185, 129],  // Emerald Mint
  [234, 120, 14],  // Loop back to Amber
]

const AURORA_DARK: [number, number, number][] = [
  [251, 191, 36],  // Luminous Gold
  [251, 113, 133], // Luminous Rose
  [167, 139, 250], // Soft Lavender Violet
  [56, 189, 248],  // Luminous Cyan
  [52, 211, 153],  // Mint Aqua
  [251, 191, 36],  // Loop back to Gold
]

function sampleAurora(pos: number, dark: boolean): [number, number, number] {
  const stops = dark ? AURORA_DARK : AURORA_LIGHT
  const n = stops.length - 1
  const wrapped = ((pos % 1) + 1) % 1
  const scaled = wrapped * n
  const idx = Math.floor(scaled)
  const frac = scaled - idx
  const a = stops[idx]
  const b = stops[idx + 1]
  return [
    Math.round(a[0] + (b[0] - a[0]) * frac),
    Math.round(a[1] + (b[1] - a[1]) * frac),
    Math.round(a[2] + (b[2] - a[2]) * frac),
  ]
}

function rgba(rgb: [number, number, number], alpha: number): string {
  return `rgba(${rgb[0]}, ${rgb[1]}, ${rgb[2]}, ${alpha})`
}

function drawReferenceGrid(ctx: CanvasRenderingContext2D, dark: boolean) {
  ctx.strokeStyle = dark ? 'rgba(255, 255, 255, 0.06)' : 'rgba(22, 25, 32, 0.06)'
  ctx.lineWidth = 1
  for (let r = 1; r <= 3; r++) {
    const y = Math.round((cssHeight * r) / 4) + 0.5
    ctx.beginPath()
    ctx.moveTo(0, y)
    ctx.lineTo(cssWidth, y)
    ctx.stroke()
  }
}

function drawBars(ctx: CanvasRenderingContext2D, dark: boolean, activeMode: boolean) {
  drawReferenceGrid(ctx, dark)
  const bottomPad = 22
  const topPad = 10
  const availH = cssHeight - bottomPad - topPad
  const gap = cssWidth < 360 ? 4 : 6
  const barW = Math.max(4, (cssWidth - gap * (BAR_COUNT - 1)) / BAR_COUNT)
  const radius = Math.min(barW / 2, 5)

  for (let i = 0; i < BAR_COUNT; i++) {
    const x = i * (barW + gap)
    const h = Math.max(4, curBars[i] * availH)
    const y = cssHeight - bottomPad - h

    const grad = ctx.createLinearGradient(0, y, 0, cssHeight - bottomPad)
    if (activeMode) {
      if (dark) {
        grad.addColorStop(0, '#F6B856')
        grad.addColorStop(0.45, '#E4E7EE')
        grad.addColorStop(1, 'rgba(180, 188, 204, 0.28)')
      } else {
        grad.addColorStop(0, '#D97706')
        grad.addColorStop(0.45, '#2A2F3A')
        grad.addColorStop(1, 'rgba(42, 47, 58, 0.22)')
      }
    } else {
      grad.addColorStop(0, dark ? 'rgba(230, 234, 242, 0.42)' : 'rgba(30, 34, 42, 0.30)')
      grad.addColorStop(1, dark ? 'rgba(230, 234, 242, 0.12)' : 'rgba(30, 34, 42, 0.08)')
    }

    ctx.fillStyle = grad
    ctx.beginPath()
    ctx.roundRect(x, y, barW, h, [radius, radius, 2, 2])
    ctx.fill()

    if (activeMode && peakBars[i] > 0.1) {
      const py = Math.max(topPad, cssHeight - bottomPad - peakBars[i] * availH - 4)
      ctx.fillStyle = dark ? 'rgba(246, 184, 86, 0.85)' : 'rgba(217, 119, 6, 0.85)'
      ctx.beginPath()
      ctx.roundRect(x, py, barW, 2.5, 1.5)
      ctx.fill()
    }
  }
}

function drawWave(ctx: CanvasRenderingContext2D, dark: boolean, activeMode: boolean) {
  drawReferenceGrid(ctx, dark)
  const midY = cssHeight * 0.5
  const amp = cssHeight * 0.39
  const stepX = cssWidth / (WAVE_COUNT - 1)

  const buildCurve = (scale: number) => {
    ctx.beginPath()
    for (let i = 0; i < WAVE_COUNT; i++) {
      const x = i * stepX
      const y = midY - curWave[i] * amp * scale
      if (i === 0) {
        ctx.moveTo(x, y)
      } else {
        const prevX = (i - 1) * stepX
        const prevY = midY - curWave[i - 1] * amp * scale
        const cx = (prevX + x) * 0.5
        ctx.quadraticCurveTo(prevX, prevY, cx, (prevY + y) * 0.5)
        if (i === WAVE_COUNT - 1) ctx.lineTo(x, y)
      }
    }
  }

  buildCurve(-0.48)
  ctx.strokeStyle = activeMode
    ? dark ? 'rgba(245, 158, 11, 0.28)' : 'rgba(217, 119, 6, 0.26)'
    : dark ? 'rgba(255, 255, 255, 0.12)' : 'rgba(28, 32, 40, 0.12)'
  ctx.lineWidth = 1.5
  ctx.stroke()

  buildCurve(1)
  ctx.lineTo(cssWidth, midY)
  ctx.lineTo(0, midY)
  ctx.closePath()
  const areaGrad = ctx.createLinearGradient(0, midY - amp, 0, midY + amp)
  if (activeMode) {
    areaGrad.addColorStop(0, dark ? 'rgba(245, 158, 11, 0.26)' : 'rgba(217, 119, 6, 0.20)')
    areaGrad.addColorStop(0.5, dark ? 'rgba(235, 239, 246, 0.08)' : 'rgba(30, 34, 42, 0.06)')
    areaGrad.addColorStop(1, 'transparent')
  } else {
    areaGrad.addColorStop(0, dark ? 'rgba(255, 255, 255, 0.08)' : 'rgba(30, 34, 42, 0.06)')
    areaGrad.addColorStop(1, 'transparent')
  }
  ctx.fillStyle = areaGrad
  ctx.fill()

  buildCurve(1)
  const strokeGrad = ctx.createLinearGradient(0, 0, cssWidth, 0)
  if (activeMode) {
    if (dark) {
      strokeGrad.addColorStop(0, 'rgba(232, 236, 244, 0.45)')
      strokeGrad.addColorStop(0.5, '#F6B856')
      strokeGrad.addColorStop(1, 'rgba(232, 236, 244, 0.45)')
    } else {
      strokeGrad.addColorStop(0, 'rgba(29, 32, 38, 0.42)')
      strokeGrad.addColorStop(0.5, '#D97706')
      strokeGrad.addColorStop(1, 'rgba(29, 32, 38, 0.42)')
    }
  } else {
    strokeGrad.addColorStop(0, dark ? 'rgba(255, 255, 255, 0.25)' : 'rgba(29, 32, 38, 0.24)')
    strokeGrad.addColorStop(1, dark ? 'rgba(255, 255, 255, 0.25)' : 'rgba(29, 32, 38, 0.24)')
  }
  ctx.strokeStyle = strokeGrad
  ctx.lineWidth = 2.4
  ctx.stroke()
}

function drawRadial(ctx: CanvasRenderingContext2D, dark: boolean, activeMode: boolean, t: number, reduced: boolean) {
  const cx = cssWidth * 0.5
  const cy = cssHeight * 0.5
  const maxR = Math.min(cssWidth, cssHeight) * 0.47
  const breath = activeMode ? curBass * 3.5 : 0
  const baseR = maxR * 0.50 + breath
  const maxSpoke = Math.max(14, maxR - baseR)
  const hueShift = reduced ? 0 : t * 0.055

  // Multi-hue orbiting liquid aurora bloom behind the ring
  const bloomR = maxR * (1.02 + curEnergy * 0.28)
  if (activeMode) {
    const orbitA = reduced ? 0 : t * 0.55
    const blobs = [
      { ox: Math.cos(orbitA) * baseR * 0.42, oy: Math.sin(orbitA) * baseR * 0.42, rgb: sampleAurora(0.05 + hueShift, dark) },
      { ox: Math.cos(orbitA + 2.1) * baseR * 0.42, oy: Math.sin(orbitA + 2.1) * baseR * 0.42, rgb: sampleAurora(0.42 + hueShift, dark) },
      { ox: Math.cos(orbitA + 4.2) * baseR * 0.42, oy: Math.sin(orbitA + 4.2) * baseR * 0.42, rgb: sampleAurora(0.72 + hueShift, dark) },
    ]
    for (const blob of blobs) {
      const g = ctx.createRadialGradient(cx + blob.ox, cy + blob.oy, baseR * 0.15, cx + blob.ox, cy + blob.oy, bloomR)
      g.addColorStop(0, rgba(blob.rgb, dark ? 0.24 : 0.16))
      g.addColorStop(0.55, rgba(blob.rgb, dark ? 0.09 : 0.06))
      g.addColorStop(1, 'transparent')
      ctx.fillStyle = g
      ctx.beginPath()
      ctx.arc(cx + blob.ox, cy + blob.oy, bloomR, 0, Math.PI * 2)
      ctx.fill()
    }
  } else {
    const idleHalo = ctx.createRadialGradient(cx, cy, baseR * 0.4, cx, cy, maxR * 1.05)
    idleHalo.addColorStop(0, dark ? 'rgba(167, 139, 250, 0.12)' : 'rgba(139, 92, 246, 0.09)')
    idleHalo.addColorStop(1, 'transparent')
    ctx.fillStyle = idleHalo
    ctx.beginPath()
    ctx.arc(cx, cy, maxR * 1.05, 0, Math.PI * 2)
    ctx.fill()
  }

  // Subtle concentric guide rings
  ctx.strokeStyle = dark ? 'rgba(255, 255, 255, 0.08)' : 'rgba(22, 25, 32, 0.07)'
  ctx.lineWidth = 1
  for (const frac of [0.50, 0.76, 0.98]) {
    ctx.beginPath()
    ctx.arc(cx, cy, maxR * frac, 0, Math.PI * 2)
    ctx.stroke()
  }

  const spokes = 48
  const rot = activeMode && !reduced ? t * 0.16 : 0

  // Smooth closed aurora liquid contour ribbon behind the spokes
  const pts: { x: number; y: number }[] = []
  for (let i = 0; i < spokes; i++) {
    const bandIdx = i < BAR_COUNT ? i : spokes - 1 - i
    const val = curBars[bandIdx]
    const angle = (i / spokes) * Math.PI * 2 - Math.PI * 0.5 + rot
    const r = baseR + 4 + val * maxSpoke * 0.68
    pts.push({ x: cx + Math.cos(angle) * r, y: cy + Math.sin(angle) * r })
  }
  ctx.beginPath()
  for (let i = 0; i < spokes; i++) {
    const cur = pts[i]
    const next = pts[(i + 1) % spokes]
    const mx = (cur.x + next.x) * 0.5
    const my = (cur.y + next.y) * 0.5
    if (i === 0) {
      const prev = pts[spokes - 1]
      ctx.moveTo((prev.x + cur.x) * 0.5, (prev.y + cur.y) * 0.5)
    }
    ctx.quadraticCurveTo(cur.x, cur.y, mx, my)
  }
  ctx.closePath()
  const ribbonGrad = ctx.createLinearGradient(cx - maxR, cy - maxR, cx + maxR, cy + maxR)
  ribbonGrad.addColorStop(0, rgba(sampleAurora(0.02 + hueShift, dark), activeMode ? (dark ? 0.24 : 0.16) : 0.07))
  ribbonGrad.addColorStop(0.35, rgba(sampleAurora(0.30 + hueShift, dark), activeMode ? (dark ? 0.22 : 0.14) : 0.06))
  ribbonGrad.addColorStop(0.68, rgba(sampleAurora(0.60 + hueShift, dark), activeMode ? (dark ? 0.22 : 0.14) : 0.06))
  ribbonGrad.addColorStop(1, rgba(sampleAurora(0.88 + hueShift, dark), activeMode ? (dark ? 0.24 : 0.16) : 0.07))
  ctx.fillStyle = ribbonGrad
  ctx.fill()

  const ribbonStroke = ctx.createLinearGradient(cx - maxR, cy, cx + maxR, cy)
  ribbonStroke.addColorStop(0, rgba(sampleAurora(0.0 + hueShift, dark), activeMode ? 0.6 : 0.25))
  ribbonStroke.addColorStop(0.33, rgba(sampleAurora(0.33 + hueShift, dark), activeMode ? 0.6 : 0.25))
  ribbonStroke.addColorStop(0.66, rgba(sampleAurora(0.66 + hueShift, dark), activeMode ? 0.6 : 0.25))
  ribbonStroke.addColorStop(1, rgba(sampleAurora(0.95 + hueShift, dark), activeMode ? 0.6 : 0.25))
  ctx.strokeStyle = ribbonStroke
  ctx.lineWidth = 1.4
  ctx.stroke()

  // 48 iridescent multi-hue radial spokes + matching orbiting peak gems
  for (let i = 0; i < spokes; i++) {
    const bandIdx = i < BAR_COUNT ? i : spokes - 1 - i
    const val = curBars[bandIdx]
    const peak = peakBars[bandIdx]
    const angle = (i / spokes) * Math.PI * 2 - Math.PI * 0.5 + rot
    const cos = Math.cos(angle)
    const sin = Math.sin(angle)
    const len = Math.max(3.5, val * maxSpoke * 0.90)
    const r0 = baseR + 2.5
    const r1 = r0 + len

    const colorPos = i / spokes + hueShift
    const rgbRoot = sampleAurora(colorPos - 0.08, dark)
    const rgbTip = sampleAurora(colorPos, dark)

    const grad = ctx.createLinearGradient(cx + cos * r0, cy + sin * r0, cx + cos * r1, cy + sin * r1)
    if (activeMode) {
      grad.addColorStop(0, rgba(rgbRoot, dark ? 0.42 : 0.36))
      grad.addColorStop(0.55, rgba(rgbTip, dark ? 0.92 : 0.88))
      grad.addColorStop(1, rgba(rgbTip, 1))
    } else {
      grad.addColorStop(0, rgba(rgbRoot, 0.20))
      grad.addColorStop(1, rgba(rgbTip, 0.48))
    }

    ctx.strokeStyle = grad
    ctx.lineWidth = cssWidth < 380 ? 2.5 : 3.2
    ctx.lineCap = 'round'
    ctx.beginPath()
    ctx.moveTo(cx + cos * r0, cy + sin * r0)
    ctx.lineTo(cx + cos * r1, cy + sin * r1)
    ctx.stroke()

    if (activeMode && peak > 0.16) {
      const rp = r0 + peak * maxSpoke * 0.90 + 4
      ctx.fillStyle = rgba(rgbTip, 0.92)
      ctx.beginPath()
      ctx.arc(cx + cos * rp, cy + sin * rp, 1.75, 0, Math.PI * 2)
      ctx.fill()
    }
  }

  // Frosted inner glass disc with prismatic aurora rim
  const rimGrad = ctx.createLinearGradient(cx - baseR, cy - baseR, cx + baseR, cy + baseR)
  rimGrad.addColorStop(0, rgba(sampleAurora(0.0 + hueShift, dark), activeMode ? 0.85 : 0.35))
  rimGrad.addColorStop(0.35, rgba(sampleAurora(0.32 + hueShift, dark), activeMode ? 0.85 : 0.35))
  rimGrad.addColorStop(0.7, rgba(sampleAurora(0.65 + hueShift, dark), activeMode ? 0.85 : 0.35))
  rimGrad.addColorStop(1, rgba(sampleAurora(0.95 + hueShift, dark), activeMode ? 0.85 : 0.35))

  ctx.fillStyle = dark ? 'rgba(20, 23, 30, 0.78)' : 'rgba(255, 255, 255, 0.84)'
  ctx.strokeStyle = rimGrad
  ctx.lineWidth = 1.8
  ctx.beginPath()
  ctx.arc(cx, cy, baseR - 1.5, 0, Math.PI * 2)
  ctx.fill()
  ctx.stroke()

  ctx.textAlign = 'center'
  ctx.textBaseline = 'middle'
  ctx.fillStyle = dark ? '#F3F5F9' : '#15171C'
  ctx.font = `650 ${Math.max(12, Math.round(baseR * 0.33))}px ui-monospace, SFMono-Regular, monospace`
  ctx.fillText(dbText.value, cx, cy - 5)

  ctx.fillStyle = dark ? 'rgba(167, 175, 190, 0.92)' : 'rgba(97, 103, 115, 0.92)'
  ctx.font = `600 ${Math.max(9, Math.round(baseR * 0.2))}px -apple-system, BlinkMacSystemFont, sans-serif`
  ctx.fillText(activeMode ? 'LIVE PCM' : 'STANDBY', cx, cy + Math.max(10, baseR * 0.28))
}

function drawFrame(nowMs: number) {
  const canvas = canvasRef.value
  const ctx = canvas?.getContext('2d')
  if (!ctx) {
    rafId = requestAnimationFrame(drawFrame)
    return
  }

  const t = nowMs * 0.001
  const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
  const live = props.audio
  const preset = props.eqPreset || 'flat'

  let lowSum = 0
  let highSum = 0

  for (let i = 0; i < BAR_COUNT; i++) {
    let target = 0.05
    if (live?.active && live.bars?.length) {
      const idx = Math.min(live.bars.length - 1, Math.floor((i * live.bars.length) / BAR_COUNT))
      target = Math.max(0.04, Math.min(1, live.bars[idx] * eqShapeGain(i, BAR_COUNT, preset, props.eqBands)))
    } else if (props.playing) {
      const phase = reduced ? 0 : t * 3.1
      const env = 0.42 + 0.34 * Math.sin(i * 0.46 + phase) * Math.cos(i * 0.21 - phase * 0.65)
      const harmonic = 0.14 * Math.sin(i * 0.92 - phase * 1.4)
      target = Math.max(0.08, Math.min(0.92, (env + harmonic) * eqShapeGain(i, BAR_COUNT, preset, props.eqBands)))
    } else {
      const idlePhase = reduced ? 0 : t * 1.15
      target = 0.055 + 0.03 * Math.sin(i * 0.35 + idlePhase)
    }
    const ease = target > curBars[i] ? 0.32 : 0.14
    curBars[i] += (target - curBars[i]) * ease
    if (curBars[i] >= peakBars[i]) {
      peakBars[i] = curBars[i]
    } else {
      peakBars[i] = Math.max(curBars[i], peakBars[i] - 0.0065)
    }
    if (i < 8) lowSum += curBars[i]
    else highSum += curBars[i]
  }

  for (let i = 0; i < WAVE_COUNT; i++) {
    let target = 0
    if (live?.active && live.wave?.length) {
      const idx = Math.min(live.wave.length - 1, Math.floor((i * live.wave.length) / WAVE_COUNT))
      target = Math.max(-1, Math.min(1, live.wave[idx]))
    } else if (props.playing) {
      const x = i / (WAVE_COUNT - 1)
      const windowEnv = Math.sin(x * Math.PI)
      const p = reduced ? 0 : t * 4.2
      target = windowEnv * (0.52 * Math.sin(x * Math.PI * 5 - p) + 0.26 * Math.sin(x * Math.PI * 11 + p * 1.3))
    } else {
      const x = i / (WAVE_COUNT - 1)
      const p = reduced ? 0 : t * 1.2
      target = Math.sin(x * Math.PI) * 0.09 * Math.sin(x * Math.PI * 3 - p)
    }
    curWave[i] += (target - curWave[i]) * 0.26
  }

  const lowAvg = Math.min(1, (lowSum / 8) * 1.15)
  const highAvg = Math.min(1, (highSum / (BAR_COUNT - 8)) * 1.25)
  curBass += (lowAvg - curBass) * 0.24

  const rawEnergy = live?.active && typeof live.level === 'number' && live.level > 0
    ? Math.min(1, live.level * 1.35)
    : (lowAvg * 0.55 + highAvg * 0.45)
  curEnergy += (rawEnergy - curEnergy) * 0.22

  const activeMode = props.playing || Boolean(live?.active)
  const targetDb = activeMode && rawEnergy > 0.004
    ? Math.max(-48, Math.min(0, 20 * Math.log10(rawEnergy)))
    : -60
  smoothDb += (targetDb - smoothDb) * 0.18

  if (nowMs - lastDbUpdate > 110) {
    lastDbUpdate = nowMs
    if (activeMode) {
      dbText.value = `${smoothDb.toFixed(1)} dB`
      dbHot.value = smoothDb > -4.5
    } else {
      dbText.value = '-- dB'
      dbHot.value = false
    }
  }

  ctx.clearRect(0, 0, cssWidth, cssHeight)

  const dark = props.dark
  switch (mode.value) {
    case 'wave':
      drawWave(ctx, dark, activeMode)
      break
    case 'radial':
      drawRadial(ctx, dark, activeMode, t, reduced)
      break
    default:
      drawBars(ctx, dark, activeMode)
      break
  }

  rafId = requestAnimationFrame(drawFrame)
}

onMounted(() => {
  resizeCanvas()
  if (stageRef.value && typeof ResizeObserver !== 'undefined') {
    observer = new ResizeObserver(() => resizeCanvas())
    observer.observe(stageRef.value)
  }
  rafId = requestAnimationFrame(drawFrame)
})

onBeforeUnmount(() => {
  cancelAnimationFrame(rafId)
  observer?.disconnect()
})
</script>
