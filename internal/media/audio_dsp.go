package media

import (
	"encoding/binary"
	"math"
	"math/cmplx"
	"strings"
	"sync"
	"time"
)

const EQBandCount = 5

var (
	EQBandFreqs = [EQBandCount]float64{60, 230, 910, 3600, 14000}
	EQBandQs    = [EQBandCount]float64{1.0, 1.1, 1.1, 1.1, 1.0}
)

// AudioProcess controls real-time audio DSP for AirPlay streams.
type AudioProcess struct {
	EQPreset string    `json:"audio_eq_preset"`
	EQBands  []float64 `json:"audio_eq_bands,omitempty"`
	Loudness bool      `json:"audio_loudness"`
	Bitrate  int       `json:"audio_bitrate"`
}

// NormalizeEQBands returns a 5-band gain slice clamped to [-12, +12] dB in 0.5 dB steps.
func NormalizeEQBands(bands []float64) []float64 {
	out := make([]float64, EQBandCount)
	for i := 0; i < EQBandCount && i < len(bands); i++ {
		v := bands[i]
		if math.IsNaN(v) || math.IsInf(v, 0) {
			v = 0
		}
		if v < -12 {
			v = -12
		} else if v > 12 {
			v = 12
		}
		out[i] = math.Round(v*2) / 2
	}
	return out
}

// NormalizeAudioProcess returns sanitized values with safe defaults.
func NormalizeAudioProcess(p AudioProcess) AudioProcess {
	if !ValidEQPreset(p.EQPreset) || p.EQPreset == "" {
		p.EQPreset = "flat"
	}
	p.EQBands = NormalizeEQBands(p.EQBands)
	if !ValidBitrate(p.Bitrate) || p.Bitrate == 0 {
		p.Bitrate = 192
	}
	return p
}

func ValidEQPreset(preset string) bool {
	switch preset {
	case "", "flat", "bass", "vocal", "bright", "night", "custom":
		return true
	default:
		return false
	}
}

func ValidBitrate(bitrate int) bool {
	switch bitrate {
	case 0, 128, 192, 256, 320:
		return true
	default:
		return false
	}
}

// NeedsDSP reports whether any EQ preset or dynamic loudness processing is active.
func (p AudioProcess) NeedsDSP() bool {
	p = NormalizeAudioProcess(p)
	if p.Loudness {
		return true
	}
	switch p.EQPreset {
	case "", "flat":
		return false
	case "custom":
		for _, g := range p.EQBands {
			if math.Abs(g) >= 0.1 {
				return true
			}
		}
		return false
	default:
		return true
	}
}

// FFmpegFilterChain returns a vetted, constant-only FFmpeg -af filter graph.
// Note: Bundled minimal FFmpeg builds omit equalizer/acompressor/dynaudnorm;
// live AirPlay pipelines use pure-Go DSPProcessor instead of -af.
func FFmpegFilterChain(p AudioProcess) string {
	p = NormalizeAudioProcess(p)
	var filters []string
	switch p.EQPreset {
	case "bass":
		filters = append(filters, "equalizer=f=60:t=q:w=1.1:g=5,equalizer=f=150:t=q:w=1.1:g=3,equalizer=f=400:t=q:w=1.2:g=-1")
	case "vocal":
		filters = append(filters, "equalizer=f=120:t=q:w=1.0:g=-2,equalizer=f=1200:t=q:w=1.2:g=3.5,equalizer=f=3200:t=q:w=1.2:g=2.5")
	case "bright":
		filters = append(filters, "equalizer=f=2400:t=q:w=1.1:g=2.5,equalizer=f=8000:t=q:w=1.0:g=4,equalizer=f=14000:t=q:w=1.0:g=3")
	case "night":
		filters = append(filters, "acompressor=threshold=-22dB:ratio=3.5:attack=15:release=180,equalizer=f=60:t=q:w=1.0:g=-3")
	}
	if p.Loudness {
		filters = append(filters, "dynaudnorm=f=150:g=11:p=0.92:m=6")
	}
	return strings.Join(filters, ",")
}

// VisualizerFrame is pushed over WebSocket to drive real-time bar & wave views.
type VisualizerFrame struct {
	Active     bool      `json:"active"`
	SpeakerDID string    `json:"speaker_did,omitempty"`
	Source     string    `json:"source,omitempty"`
	SampleRate int       `json:"sample_rate"`
	Channels   int       `json:"channels"`
	Level      float64   `json:"level"`
	Bars       []float64 `json:"bars"`
	Wave       []float64 `json:"wave"`
	UpdatedAt  int64     `json:"updated_at"`
}

const (
	fftSize   = 512
	barCount  = 24
	waveCount = 48
)

var hannWindow = func() [fftSize]float64 {
	var w [fftSize]float64
	for i := range w {
		w[i] = 0.5 * (1 - math.Cos(2*math.Pi*float64(i)/float64(fftSize-1)))
	}
	return w
}()

// Analyzer computes real-time spectrum bars and oscilloscope waveforms from PCM.
type Analyzer struct {
	mu         sync.RWMutex
	ring       [fftSize]float64
	ringPos    int
	filled     bool
	bars       [barCount]float64
	wave       [waveCount]float64
	level      float64
	speakerDID string
	source     string
	sampleRate int
	channels   int
	lastFeed   time.Time
	lastCalc   time.Time
}

func NewAnalyzer() *Analyzer {
	return &Analyzer{sampleRate: 44100, channels: 2}
}

// FeedPCM16BE ingests big-endian signed 16-bit interleaved PCM samples.
func (a *Analyzer) FeedPCM16BE(speakerDID, source string, rate, channels int, pcm []byte) {
	a.feedPCM16(speakerDID, source, rate, channels, pcm, true)
}

// FeedPCM16LE ingests little-endian signed 16-bit interleaved PCM samples.
func (a *Analyzer) FeedPCM16LE(speakerDID, source string, rate, channels int, pcm []byte) {
	a.feedPCM16(speakerDID, source, rate, channels, pcm, false)
}

func (a *Analyzer) feedPCM16(speakerDID, source string, rate, channels int, pcm []byte, bigEndian bool) {
	if a == nil || len(pcm) < 4 {
		return
	}
	if channels < 1 || channels > 2 {
		channels = 2
	}
	if rate <= 0 {
		rate = 44100
	}
	frameBytes := channels * 2
	frames := len(pcm) / frameBytes
	if frames == 0 {
		return
	}

	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()

	a.speakerDID = speakerDID
	a.source = source
	a.sampleRate = rate
	a.channels = channels
	a.lastFeed = now

	readSample := func(b []byte) int16 {
		if bigEndian {
			return int16(binary.BigEndian.Uint16(b))
		}
		return int16(binary.LittleEndian.Uint16(b))
	}

	for i := 0; i < frames; i++ {
		off := i * frameBytes
		var mono float64
		if channels == 2 {
			l := readSample(pcm[off : off+2])
			r := readSample(pcm[off+2 : off+4])
			mono = (float64(l) + float64(r)) / 65536.0
		} else {
			s := readSample(pcm[off : off+2])
			mono = float64(s) / 32768.0
		}
		a.ring[a.ringPos] = mono
		a.ringPos++
		if a.ringPos >= fftSize {
			a.ringPos = 0
			a.filled = true
		}
	}

	// Throttle FFT calculation to ~20 Hz to keep CPU negligible on low-power NAS.
	if !a.filled || now.Sub(a.lastCalc) < 45*time.Millisecond {
		return
	}
	a.lastCalc = now

	var samples [fftSize]float64
	for i := 0; i < fftSize; i++ {
		samples[i] = a.ring[(a.ringPos+i)%fftSize]
	}

	// RMS level and 48-point downsampled oscilloscope waveform.
	var sumSq float64
	for i := 0; i < fftSize; i++ {
		sumSq += samples[i] * samples[i]
	}
	rms := math.Sqrt(sumSq / float64(fftSize))
	level := math.Min(1, rms*2.8)
	a.level = a.level*0.35 + level*0.65

	step := float64(fftSize) / float64(waveCount)
	for i := 0; i < waveCount; i++ {
		idx := int(float64(i) * step)
		if idx >= fftSize {
			idx = fftSize - 1
		}
		v := math.Max(-1, math.Min(1, samples[idx]*1.8))
		a.wave[i] = math.Round(v*1000) / 1000
	}

	// Windowed 512-point radix-2 FFT.
	buf := make([]complex128, fftSize)
	for i := 0; i < fftSize; i++ {
		buf[i] = complex(samples[i]*hannWindow[i], 0)
	}
	fftRadix2(buf)

	// Map positive frequency bins (1..255) logarithmically across 24 bands.
	nyquist := float64(rate) / 2.0
	minFreq := 55.0
	maxFreq := math.Min(16000.0, nyquist)
	ratio := maxFreq / minFreq
	half := fftSize / 2

	for b := 0; b < barCount; b++ {
		f0 := minFreq * math.Pow(ratio, float64(b)/float64(barCount))
		f1 := minFreq * math.Pow(ratio, float64(b+1)/float64(barCount))
		k0 := int(math.Floor(f0 * float64(fftSize) / float64(rate)))
		k1 := int(math.Ceil(f1 * float64(fftSize) / float64(rate)))
		if k0 < 1 {
			k0 = 1
		}
		if k1 <= k0 {
			k1 = k0 + 1
		}
		if k1 > half {
			k1 = half
		}
		var mag float64
		for k := k0; k < k1; k++ {
			m := cmplx.Abs(buf[k]) / float64(half)
			if m > mag {
				mag = m
			}
		}
		// Perceptual dB scaling (-54 dB floor to 0 dB ceiling).
		db := 20 * math.Log10(mag+1e-6)
		norm := (db + 54.0) / 50.0
		if norm < 0 {
			norm = 0
		}
		if norm > 1 {
			norm = 1
		}
		// Fast attack, smooth decay.
		if norm > a.bars[b] {
			a.bars[b] = a.bars[b]*0.25 + norm*0.75
		} else {
			a.bars[b] = a.bars[b]*0.65 + norm*0.35
		}
	}
}

// Snapshot returns the current audio telemetry frame; becomes inactive after 1.5s of silence.
func (a *Analyzer) Snapshot() VisualizerFrame {
	if a == nil {
		return VisualizerFrame{SampleRate: 44100, Channels: 2, Bars: make([]float64, barCount), Wave: make([]float64, waveCount)}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()

	active := !a.lastFeed.IsZero() && time.Since(a.lastFeed) < 1500*time.Millisecond
	bars := make([]float64, barCount)
	wave := make([]float64, waveCount)
	if active {
		for i := 0; i < barCount; i++ {
			bars[i] = math.Round(a.bars[i]*1000) / 1000
		}
		copy(wave, a.wave[:])
	}
	return VisualizerFrame{
		Active:     active,
		SpeakerDID: a.speakerDID,
		Source:     a.source,
		SampleRate: a.sampleRate,
		Channels:   a.channels,
		Level:      math.Round(a.level*1000) / 1000,
		Bars:       bars,
		Wave:       wave,
		UpdatedAt:  a.lastFeed.UnixMilli(),
	}
}

func fftRadix2(x []complex128) {
	n := len(x)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		angle := -2 * math.Pi / float64(size)
		wStep := cmplx.Rect(1, angle)
		for i := 0; i < n; i += size {
			w := complex(1, 0)
			for j := 0; j < half; j++ {
				u := x[i+j]
				v := x[i+j+half] * w
				x[i+j] = u + v
				x[i+j+half] = u - v
				w *= wStep
			}
		}
	}
}

// biquad implements a stateful per-channel Direct Form II Transposed biquad filter.
type biquad struct {
	b0, b1, b2 float64
	a1, a2     float64
	z1, z2     [2]float64
}

func peakingBiquad(sampleRate, freq, q, gainDB float64) biquad {
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	if freq >= sampleRate*0.48 {
		freq = sampleRate * 0.48
	}
	A := math.Pow(10, gainDB/40.0)
	w0 := 2.0 * math.Pi * freq / sampleRate
	cosW0 := math.Cos(w0)
	alpha := math.Sin(w0) / (2.0 * q)

	b0 := 1.0 + alpha*A
	b1 := -2.0 * cosW0
	b2 := 1.0 - alpha*A
	a0 := 1.0 + alpha/A
	a1 := -2.0 * cosW0
	a2 := 1.0 - alpha/A

	return biquad{
		b0: b0 / a0,
		b1: b1 / a0,
		b2: b2 / a0,
		a1: a1 / a0,
		a2: a2 / a0,
	}
}

func (f *biquad) process(ch int, x float64) float64 {
	y := f.b0*x + f.z1[ch]
	f.z1[ch] = f.b1*x - f.a1*y + f.z2[ch]
	f.z2[ch] = f.b2*x - f.a2*y
	return y
}

// DSPProcessor applies real-time parametric EQ, night compression, dynamic loudness,
// and soft-knee peak limiting directly to 16-bit PCM streams in pure Go so minimal
// bundled FFmpeg builds never fail with missing avfilter errors.
type DSPProcessor struct {
	mu           sync.Mutex
	rate         int
	channels     int
	proc         AudioProcess
	filters      []biquad
	nightComp    bool
	compEnv      float64
	loudnessEnv  float64
	loudnessGain float64
	scratch      []byte
}

func NewDSPProcessor(sampleRate, channels int, proc AudioProcess) *DSPProcessor {
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	if channels < 1 || channels > 2 {
		channels = 2
	}
	d := &DSPProcessor{
		rate:         sampleRate,
		channels:     channels,
		loudnessGain: 1.0,
	}
	d.Update(proc)
	return d
}

// Update hot-swaps EQ preset, custom bands, and dynamic loudness settings without recreating the pipeline.
func (d *DSPProcessor) Update(proc AudioProcess) {
	if d == nil {
		return
	}
	proc = NormalizeAudioProcess(proc)
	d.mu.Lock()
	defer d.mu.Unlock()
	bandsSame := len(d.proc.EQBands) == len(proc.EQBands)
	if bandsSame {
		for i := range proc.EQBands {
			if d.proc.EQBands[i] != proc.EQBands[i] {
				bandsSame = false
				break
			}
		}
	}
	eqChanged := d.proc.EQPreset != proc.EQPreset || (proc.EQPreset == "custom" && !bandsSame)
	if !eqChanged && d.proc.Loudness == proc.Loudness && d.proc.Bitrate == proc.Bitrate && (d.filters != nil || proc.EQPreset == "flat" || proc.EQPreset == "custom") {
		return
	}
	d.proc = proc
	if !eqChanged {
		return
	}
	sr := float64(d.rate)
	d.nightComp = false
	switch proc.EQPreset {
	case "bass":
		d.filters = []biquad{
			peakingBiquad(sr, 60, 1.1, 5.0),
			peakingBiquad(sr, 150, 1.1, 3.0),
			peakingBiquad(sr, 400, 1.2, -1.0),
		}
	case "vocal":
		d.filters = []biquad{
			peakingBiquad(sr, 120, 1.0, -2.0),
			peakingBiquad(sr, 1200, 1.2, 3.5),
			peakingBiquad(sr, 3200, 1.2, 2.5),
		}
	case "bright":
		d.filters = []biquad{
			peakingBiquad(sr, 2400, 1.1, 2.5),
			peakingBiquad(sr, 8000, 1.0, 4.0),
			peakingBiquad(sr, 14000, 1.0, 3.0),
		}
	case "night":
		d.nightComp = true
		d.filters = []biquad{
			peakingBiquad(sr, 60, 1.0, -3.0),
		}
	case "custom":
		var custom []biquad
		for i := 0; i < EQBandCount && i < len(proc.EQBands); i++ {
			if math.Abs(proc.EQBands[i]) >= 0.1 {
				custom = append(custom, peakingBiquad(sr, EQBandFreqs[i], EQBandQs[i], proc.EQBands[i]))
			}
		}
		d.filters = custom
	default:
		d.filters = nil
	}
}

func (d *DSPProcessor) ProcessPCM16BE(src []byte) []byte {
	return d.processPCM16(src, true)
}

func (d *DSPProcessor) ProcessPCM16LE(src []byte) []byte {
	return d.processPCM16(src, false)
}

func (d *DSPProcessor) processPCM16(src []byte, bigEndian bool) []byte {
	if d == nil || len(src) < 2 {
		return src
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.proc.NeedsDSP() {
		return src
	}

	frameBytes := d.channels * 2
	frames := len(src) / frameBytes
	if frames == 0 {
		return src
	}
	totalBytes := frames * frameBytes
	if cap(d.scratch) < totalBytes {
		d.scratch = make([]byte, totalBytes)
	}
	out := d.scratch[:totalBytes]

	// Time constants for night compressor and dynamic loudness envelope follower.
	sr := float64(d.rate)
	compAtk := 1.0 - math.Exp(-1.0/(0.015*sr))
	compRel := 1.0 - math.Exp(-1.0/(0.180*sr))
	const compThresh = 0.07943282347 // -22 dBFS
	const compRatio = 3.5

	loudEnvAlpha := 1.0 - math.Exp(-1.0/(0.120*sr))
	loudGainAtk := 1.0 - math.Exp(-1.0/(0.025*sr))
	loudGainRel := 1.0 - math.Exp(-1.0/(0.280*sr))
	const targetRMS = 0.22
	const noiseGate = 0.008

	for i := 0; i < frames; i++ {
		off := i * frameBytes
		var s [2]float64
		for ch := 0; ch < d.channels; ch++ {
			b := src[off+ch*2 : off+ch*2+2]
			var raw int16
			if bigEndian {
				raw = int16(binary.BigEndian.Uint16(b))
			} else {
				raw = int16(binary.LittleEndian.Uint16(b))
			}
			v := float64(raw) / 32768.0
			for fi := range d.filters {
				v = d.filters[fi].process(ch, v)
			}
			s[ch] = v
		}

		// Night mode dynamic range compressor.
		if d.nightComp {
			peak := math.Abs(s[0])
			if d.channels == 2 {
				if p1 := math.Abs(s[1]); p1 > peak {
					peak = p1
				}
			}
			if peak > d.compEnv {
				d.compEnv += (peak - d.compEnv) * compAtk
			} else {
				d.compEnv += (peak - d.compEnv) * compRel
			}
			if d.compEnv > compThresh {
				over := d.compEnv / compThresh
				gain := math.Pow(over, 1.0/compRatio-1.0)
				for ch := 0; ch < d.channels; ch++ {
					s[ch] *= gain
				}
			}
		}

		// Dynamic loudness normalization (smooth RMS AGC).
		if d.proc.Loudness {
			var sq float64
			if d.channels == 2 {
				sq = 0.5 * (s[0]*s[0] + s[1]*s[1])
			} else {
				sq = s[0] * s[0]
			}
			d.loudnessEnv += (sq - d.loudnessEnv) * loudEnvAlpha
			rms := math.Sqrt(d.loudnessEnv)
			desired := 1.0
			if rms > noiseGate {
				desired = targetRMS / rms
				if desired > 2.8 {
					desired = 2.8 // +9 dB max boost
				} else if desired < 0.5 {
					desired = 0.5 // -6 dB max cut
				}
			}
			if desired < d.loudnessGain {
				d.loudnessGain += (desired - d.loudnessGain) * loudGainAtk
			} else {
				d.loudnessGain += (desired - d.loudnessGain) * loudGainRel
			}
			for ch := 0; ch < d.channels; ch++ {
				s[ch] *= d.loudnessGain
			}
		}

		// Soft-knee peak limiter & int16 quantization.
		for ch := 0; ch < d.channels; ch++ {
			v := softLimit(s[ch])
			q := int(math.Round(v * 32767.0))
			if q > 32767 {
				q = 32767
			} else if q < -32768 {
				q = -32768
			}
			u := uint16(int16(q))
			dst := out[off+ch*2 : off+ch*2+2]
			if bigEndian {
				binary.BigEndian.PutUint16(dst, u)
			} else {
				binary.LittleEndian.PutUint16(dst, u)
			}
		}
	}
	return out
}

func softLimit(x float64) float64 {
	const knee = 0.90
	const headroom = 0.095
	ax := math.Abs(x)
	if ax <= knee {
		return x
	}
	limited := knee + headroom*math.Tanh((ax-knee)/headroom)
	if x < 0 {
		return -limited
	}
	return limited
}
