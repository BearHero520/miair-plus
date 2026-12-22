package localaudio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BearHero520/miair-plus/internal/media"
)

// SinkOptions configures a PCM output sink targeting a local ALSA soundcard.
type SinkOptions struct {
	ALSADevice  string
	SampleRate  int
	Channels    int
	DelayMS     int
	SpeakerDID  string
	Source      string
	FFmpegPath  string
	RuntimeDir  string
	AplayPath   string
	ProcessFunc func() media.AudioProcess
	Analyzer    *media.Analyzer
	Volume      *atomic.Int32
	Muted       *atomic.Bool
	Paused      *atomic.Bool
	// CustomWriter overrides spawning ALSA subprocesses (used by unit tests).
	CustomWriter io.WriteCloser
}

// PCMSink processes stereo S16LE/S16BE PCM through pure-Go DSP, software volume,
// visualizer telemetry, and optional multi-room delay buffering before writing
// to an ALSA playback device.
type PCMSink struct {
	mu           sync.Mutex
	writer       io.WriteCloser
	cancel       context.CancelFunc
	done         chan struct{}
	sampleRate   int
	channels     int
	speakerDID   string
	source       string
	dsp          *media.DSPProcessor
	procFn       func() media.AudioProcess
	analyzer     *media.Analyzer
	volume       *atomic.Int32
	muted        *atomic.Bool
	paused       *atomic.Bool
	delayBuf     []byte
	delayTarget  int
	delayEnabled bool
	closed       bool
	err          error
}

// OpenPCMSink starts an ALSA playback subprocess (or binds CustomWriter) and
// returns a ready PCMSink.
func OpenPCMSink(parent context.Context, opt SinkOptions) (*PCMSink, error) {
	rate := opt.SampleRate
	if rate <= 0 {
		rate = 44100
	}
	channels := opt.Channels
	if channels < 1 || channels > 2 {
		channels = 2
	}
	source := opt.Source
	if source == "" {
		source = "local"
	}
	vol := opt.Volume
	if vol == nil {
		vol = &atomic.Int32{}
		vol.Store(100)
	}
	muted := opt.Muted
	if muted == nil {
		muted = &atomic.Bool{}
	}
	paused := opt.Paused
	if paused == nil {
		paused = &atomic.Bool{}
	}
	var proc media.AudioProcess
	if opt.ProcessFunc != nil {
		proc = opt.ProcessFunc()
	}
	dsp := media.NewDSPProcessor(rate, channels, proc)

	delayMS := opt.DelayMS
	if delayMS < 0 {
		delayMS = 0
	}
	if delayMS > 3000 {
		delayMS = 3000
	}
	frameBytes := channels * 2
	delayTarget := (rate * frameBytes * delayMS / 1000) / frameBytes * frameBytes

	ctx, cancel := context.WithCancel(parent)
	sink := &PCMSink{
		cancel:       cancel,
		done:         make(chan struct{}),
		sampleRate:   rate,
		channels:     channels,
		speakerDID:   opt.SpeakerDID,
		source:       source,
		dsp:          dsp,
		procFn:       opt.ProcessFunc,
		analyzer:     opt.Analyzer,
		volume:       vol,
		muted:        muted,
		paused:       paused,
		delayTarget:  delayTarget,
		delayEnabled: delayTarget > 0,
	}

	if opt.CustomWriter != nil {
		sink.writer = opt.CustomWriter
		close(sink.done)
		return sink, nil
	}

	if err := ValidateALSADevice(opt.ALSADevice); err != nil {
		cancel()
		return nil, err
	}
	if runtime.GOOS != "linux" {
		cancel()
		return nil, fmt.Errorf("当前运行环境（%s）不支持 Linux ALSA 声卡发声，请在飞牛 fnOS / Linux 宿主机上测试", runtime.GOOS)
	}
	backend, exe := DetectBackend(opt.FFmpegPath, opt.AplayPath, opt.RuntimeDir)
	if backend == "none" {
		cancel()
		return nil, errors.New("缺少 ALSA 播放组件（FFmpeg ALSA 输出或 aplay 不可用）")
	}

	var cmd *exec.Cmd
	switch backend {
	case "ffmpeg-alsa":
		args := []string{
			"-hide_banner", "-loglevel", "error", "-nostdin",
			"-f", "s16le",
			"-ar", strconv.Itoa(rate),
			"-ac", strconv.Itoa(channels),
			"-i", "pipe:0",
			"-f", "alsa", opt.ALSADevice,
		}
		cmd = exec.CommandContext(ctx, exe, args...)
	case "aplay":
		args := []string{
			"-q",
			"-D", opt.ALSADevice,
			"-t", "raw",
			"-f", "S16_LE",
			"-r", strconv.Itoa(rate),
			"-c", strconv.Itoa(channels),
			"-",
		}
		cmd = exec.CommandContext(ctx, exe, args...)
	}

	if alsaConf := ResolveALSAConfig(opt.RuntimeDir); alsaConf != "" {
		cmd.Env = append(os.Environ(),
			"ALSA_CONFIG_PATH="+alsaConf,
			"ALSA_CONFIG_DIR="+filepath.Dir(alsaConf),
		)
	}
	cmd.Stderr = alsaLog{device: opt.ALSADevice}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cancel()
		return nil, fmt.Errorf("打开本机声卡 %s 失败: %w", opt.ALSADevice, err)
	}
	sink.writer = stdin
	go func() {
		err := cmd.Wait()
		sink.mu.Lock()
		sink.err = err
		sink.mu.Unlock()
		close(sink.done)
	}()
	return sink, nil
}

// WritePCM16BE converts big-endian 16-bit PCM (e.g. AirPlay L16 / Shairport Sync stdout)
// to little-endian and feeds it through the sink pipeline.
func (s *PCMSink) WritePCM16BE(data []byte) error {
	if len(data) < 2 {
		return nil
	}
	n := len(data) &^ 1
	le := make([]byte, n)
	for i := 0; i < n; i += 2 {
		le[i] = data[i+1]
		le[i+1] = data[i]
	}
	return s.WritePCM16LE(le)
}

// WritePCM16LE processes little-endian 16-bit PCM and writes it to the ALSA backend.
func (s *PCMSink) WritePCM16LE(data []byte) error {
	frameBytes := s.channels * 2
	n := (len(data) / frameBytes) * frameBytes
	if n == 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return io.ErrClosedPipe
	}

	if s.paused.Load() {
		// Emit silence while paused to avoid tearing down ALSA hardware clock or playing stale audio.
		return nil
	}

	if s.procFn != nil {
		s.dsp.Update(s.procFn())
	}
	processed := s.dsp.ProcessPCM16LE(data[:n])
	if s.analyzer != nil {
		s.analyzer.FeedPCM16LE(s.speakerDID, s.source, s.sampleRate, s.channels, processed)
	}

	// Apply smooth perceptual software volume gain.
	vol := int(s.volume.Load())
	if vol < 0 {
		vol = 0
	} else if vol > 100 {
		vol = 100
	}
	muted := s.muted.Load() || vol == 0
	scaled := make([]byte, len(processed))
	if !muted {
		if vol == 100 {
			copy(scaled, processed)
		} else {
			gain := volumeGain(vol)
			for i := 0; i+1 < len(processed); i += 2 {
				sample := float64(int16(binary.LittleEndian.Uint16(processed[i : i+2]))) * gain
				if sample > 32767 {
					sample = 32767
				} else if sample < -32768 {
					sample = -32768
				}
				binary.LittleEndian.PutUint16(scaled[i:i+2], uint16(int16(math.Round(sample))))
			}
		}
	}

	out := scaled
	if s.delayEnabled && s.delayTarget > 0 {
		s.delayBuf = append(s.delayBuf, scaled...)
		if len(s.delayBuf) <= s.delayTarget {
			// Still filling delay window: emit silence of equal duration so ALSA clock stays steady.
			out = make([]byte, len(scaled))
		} else {
			emitLen := len(s.delayBuf) - s.delayTarget
			emitLen = (emitLen / frameBytes) * frameBytes
			if emitLen > 0 {
				out = make([]byte, emitLen)
				copy(out, s.delayBuf[:emitLen])
				s.delayBuf = append(s.delayBuf[:0], s.delayBuf[emitLen:]...)
			} else {
				out = nil
			}
		}
	}

	if len(out) == 0 {
		return nil
	}
	_, err := s.writer.Write(out)
	return err
}

// SetDelayMS updates the multi-room alignment delay buffer dynamically.
func (s *PCMSink) SetDelayMS(delayMS int) {
	if delayMS < 0 {
		delayMS = 0
	}
	if delayMS > 3000 {
		delayMS = 3000
	}
	frameBytes := s.channels * 2
	target := (s.sampleRate * frameBytes * delayMS / 1000) / frameBytes * frameBytes
	s.mu.Lock()
	s.delayTarget = target
	s.delayEnabled = target > 0
	if !s.delayEnabled {
		s.delayBuf = nil
	} else if len(s.delayBuf) > target {
		s.delayBuf = append([]byte(nil), s.delayBuf[len(s.delayBuf)-target:]...)
	}
	s.mu.Unlock()
}

// Flush closes stdin and waits for the underlying ALSA subprocess to finish playing buffered PCM.
func (s *PCMSink) Flush() error {
	s.mu.Lock()
	if s.closed {
		err := s.err
		s.mu.Unlock()
		return err
	}
	s.closed = true
	w := s.writer
	s.mu.Unlock()

	if w != nil {
		_ = w.Close()
	}
	<-s.done
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close immediately terminates the ALSA playback sink.
func (s *PCMSink) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	w := s.writer
	s.mu.Unlock()

	s.cancel()
	if w != nil {
		_ = w.Close()
	}
	<-s.done
}

// volumeGain maps 0-100 UI percentage to a natural perceptual amplitude multiplier.
func volumeGain(percent int) float64 {
	if percent <= 0 {
		return 0
	}
	if percent >= 100 {
		return 1
	}
	return math.Pow(float64(percent)/100.0, 1.8)
}

// GenerateTestTonePCM synthesizes a pleasant stereo C-major arpeggio chime
// in 44.1kHz 16-bit little-endian stereo PCM (zero external asset dependency).
func GenerateTestTonePCM(sampleRate int, duration time.Duration) []byte {
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	if duration <= 0 {
		duration = 1200 * time.Millisecond
	}
	totalFrames := int(float64(sampleRate) * duration.Seconds())
	buf := make([]byte, totalFrames*4)
	notes := []struct {
		freq  float64
		start float64
		end   float64
	}{
		{523.25, 0.00, 0.45}, // C5
		{659.25, 0.22, 0.72}, // E5
		{783.99, 0.45, 1.15}, // G5
	}
	const amp = 0.24 * 32767.0
	for i := 0; i < totalFrames; i++ {
		t := float64(i) / float64(sampleRate)
		var sample float64
		for _, note := range notes {
			if t < note.start || t > note.end {
				continue
			}
			nt := t - note.start
			dur := note.end - note.start
			env := 1.0
			if nt < 0.025 {
				env = nt / 0.025
			} else if dur-nt < 0.12 {
				env = math.Max(0, (dur-nt)/0.12)
			}
			sample += math.Sin(2*math.Pi*note.freq*nt) * env * 0.55
		}
		v := sample * amp
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		u := uint16(int16(math.Round(v)))
		off := i * 4
		binary.LittleEndian.PutUint16(buf[off:off+2], u)
		binary.LittleEndian.PutUint16(buf[off+2:off+4], u)
	}
	return buf
}

// TestTone plays an in-memory synthesized chime directly to the specified ALSA device.
func TestTone(ctx context.Context, opt SinkOptions) error {
	testCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	opt.SampleRate = 44100
	opt.Channels = 2
	opt.DelayMS = 0
	if opt.Source == "" {
		opt.Source = "test"
	}
	sink, err := OpenPCMSink(testCtx, opt)
	if err != nil {
		return err
	}
	pcm := GenerateTestTonePCM(44100, 1200*time.Millisecond)
	const chunkBytes = 4096
	for off := 0; off < len(pcm); off += chunkBytes {
		end := off + chunkBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		if err := sink.WritePCM16LE(pcm[off:end]); err != nil {
			sink.Close()
			return fmt.Errorf("声卡播放测试失败: %w", err)
		}
	}
	if err := sink.Flush(); err != nil && testCtx.Err() == nil {
		return fmt.Errorf("声卡播放测试异常退出: %w", err)
	}
	return nil
}

type alsaLog struct {
	device string
}

func (l alsaLog) Write(p []byte) (int, error) {
	n := len(p)
	msg := strings.TrimSpace(string(p))
	if len(msg) > 1024 {
		msg = msg[:1024]
	}
	if msg != "" {
		log.Printf("LocalAudio [%s]: %s", l.device, msg)
	}
	return n, nil
}
