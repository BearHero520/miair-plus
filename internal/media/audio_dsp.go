package media

import (
	"encoding/binary"
	"math"
	"math/cmplx"
	"strings"
	"sync"
	"time"
)

// AudioProcess controls real-time FFmpeg audio DSP for AirPlay streams.
type AudioProcess struct {
	EQPreset string `json:"audio_eq_preset"`
	Loudness bool   `json:"audio_loudness"`
	Bitrate  int    `json:"audio_bitrate"`
}

// NormalizeAudioProcess returns sanitized values with safe defaults.
func NormalizeAudioProcess(p AudioProcess) AudioProcess {
	if !ValidEQPreset(p.EQPreset) {
		p.EQPreset = "flat"
	}
	if !ValidBitrate(p.Bitrate) {
		p.Bitrate = 192
	}
	return p
}

func ValidEQPreset(preset string) bool {
	switch preset {
	case "", "flat", "bass", "vocal", "bright", "night":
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

// FFmpegFilterChain returns a vetted, constant-only FFmpeg -af filter graph.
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

	for i := 0; i < frames; i++ {
		off := i * frameBytes
		var mono float64
		if channels == 2 {
			l := int16(binary.BigEndian.Uint16(pcm[off : off+2]))
			r := int16(binary.BigEndian.Uint16(pcm[off+2 : off+4]))
			mono = (float64(l) + float64(r)) / 65536.0
		} else {
			s := int16(binary.BigEndian.Uint16(pcm[off : off+2]))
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
