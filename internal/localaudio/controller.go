package localaudio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/media"
)

// Controller implements dlna.Controller for local ALSA / USB soundcard speakers
// and exposes a lossless direct-PCM output path for AirPlay 1/2 and MiPlay.
type Controller struct {
	mu          sync.Mutex
	sessions    map[string]*localSession
	volumes     map[string]*atomic.Int32
	ffmpegFn    func() string
	runtimeFn   func() string
	processFn   func() media.AudioProcess
	analyzer    *media.Analyzer
	defaultVol  func() int
	delayActive func(did string) bool
	customSink  func(SinkOptions) (io.WriteCloser, error)
}

// SetDelayActiveHook configures whether a local speaker's DelayMS should be applied
// (e.g. only when participating in an active whole-home multi-room group).
func (c *Controller) SetDelayActiveHook(fn func(did string) bool) {
	c.mu.Lock()
	c.delayActive = fn
	c.mu.Unlock()
}

type localSession struct {
	cancel    context.CancelFunc
	done      chan struct{}
	closeOnce sync.Once
	sink      *PCMSink
	paused    *atomic.Bool
	state     atomic.Int32 // 0=STOPPED, 1=PLAYING, 2=PAUSED
	direct    bool
}

func (s *localSession) terminate() {
	s.state.Store(0)
	s.cancel()
	if s.sink != nil {
		s.sink.Close()
	}
	if s.direct {
		s.closeOnce.Do(func() { close(s.done) })
	}
}

// NewController constructs a local ALSA playback controller.
func NewController(
	ffmpegFn func() string,
	runtimeFn func() string,
	processFn func() media.AudioProcess,
	analyzer *media.Analyzer,
	defaultVol func() int,
) *Controller {
	return &Controller{
		sessions:   map[string]*localSession{},
		volumes:    map[string]*atomic.Int32{},
		ffmpegFn:   ffmpegFn,
		runtimeFn:  runtimeFn,
		processFn:  processFn,
		analyzer:   analyzer,
		defaultVol: defaultVol,
	}
}

func (c *Controller) volumeAtom(did string) *atomic.Int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.volumes[did]
	if v == nil {
		v = &atomic.Int32{}
		initial := 60
		if c.defaultVol != nil {
			if dv := c.defaultVol(); dv >= 0 && dv <= 100 {
				initial = dv
			}
		}
		v.Store(int32(initial))
		c.volumes[did] = v
	}
	return v
}

func (c *Controller) stopLocked(did string) {
	if s := c.sessions[did]; s != nil {
		s.state.Store(0)
		s.cancel()
		delete(c.sessions, did)
		// Wait briefly without holding lock if needed by caller; Close is async-safe.
		go func(sess *localSession) {
			if sess.sink != nil {
				sess.sink.Close()
			}
			<-sess.done
		}(s)
	}
}

// Stop stops any active stream on the specified local speaker DID.
func (c *Controller) Stop(did string) {
	c.mu.Lock()
	s := c.sessions[did]
	if s != nil {
		delete(c.sessions, did)
	}
	c.mu.Unlock()
	if s != nil {
		s.terminate()
		<-s.done
	}
}

// CloseAll terminates all active local audio sessions.
func (c *Controller) CloseAll() {
	c.mu.Lock()
	all := make([]*localSession, 0, len(c.sessions))
	for did, s := range c.sessions {
		all = append(all, s)
		delete(c.sessions, did)
	}
	c.mu.Unlock()
	for _, s := range all {
		s.terminate()
		<-s.done
	}
}

// Play implements dlna.Controller.Play by decoding the HTTP/file audio URL via
// FFmpeg into stereo 44.1kHz PCM and routing through PCMSink (DSP + Volume + Delay)
// to the local ALSA soundcard.
func (c *Controller) Play(ctx context.Context, sp config.Speaker, targetURL string) error {
	if strings.TrimSpace(sp.AudioDevice) == "" {
		return errors.New("未配置本机声卡设备")
	}
	if err := ValidateALSADevice(sp.AudioDevice); err != nil {
		return err
	}
	ffmpeg := ""
	if c.ffmpegFn != nil {
		ffmpeg = c.ffmpegFn()
	}
	if ffmpeg == "" {
		return errors.New("本机声卡解码需要 FFmpeg 组件")
	}
	runtimeDir := ""
	if c.runtimeFn != nil {
		runtimeDir = c.runtimeFn()
	}

	c.Stop(sp.DID)

	vol := c.volumeAtom(sp.DID)
	paused := &atomic.Bool{}
	muted := &atomic.Bool{}

	delayMS := sp.DelayMS
	c.mu.Lock()
	delayHook := c.delayActive
	c.mu.Unlock()
	if delayHook != nil && !delayHook(sp.DID) {
		delayMS = 0
	}

	playCtx, cancel := context.WithCancel(context.Background())
	opt := SinkOptions{
		ALSADevice:  sp.AudioDevice,
		SampleRate:  44100,
		Channels:    2,
		DelayMS:     delayMS,
		SpeakerDID:  sp.DID,
		Source:      "dlna",
		FFmpegPath:  ffmpeg,
		RuntimeDir:  runtimeDir,
		ProcessFunc: c.processFn,
		Analyzer:    c.analyzer,
		Volume:      vol,
		Muted:       muted,
		Paused:      paused,
	}
	if c.customSink != nil {
		w, err := c.customSink(opt)
		if err != nil {
			cancel()
			return err
		}
		opt.CustomWriter = w
	}

	sink, err := OpenPCMSink(playCtx, opt)
	if err != nil {
		cancel()
		return err
	}

	decArgs := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-protocol_whitelist", "http,https,tcp,tls,crypto,file,pipe",
		"-i", targetURL,
		"-vn",
		"-ar", "44100",
		"-ac", "2",
		"-c:a", "pcm_s16le",
		"-f", "s16le",
		"pipe:1",
	}
	decCmd := exec.CommandContext(playCtx, ffmpeg, decArgs...)
	decCmd.Stderr = alsaLog{device: sp.AudioDevice + ":decode"}
	decOut, err := decCmd.StdoutPipe()
	if err != nil {
		sink.Close()
		cancel()
		return err
	}
	if err := decCmd.Start(); err != nil {
		_ = decOut.Close()
		sink.Close()
		cancel()
		return fmt.Errorf("启动音频解码失败: %w", err)
	}

	sess := &localSession{
		cancel: cancel,
		done:   make(chan struct{}),
		sink:   sink,
		paused: paused,
	}
	sess.state.Store(1)

	c.mu.Lock()
	c.sessions[sp.DID] = sess
	c.mu.Unlock()

	go func() {
		defer close(sess.done)
		defer func() {
			_ = decCmd.Wait()
			sink.Close()
			sess.state.Store(0)
			c.mu.Lock()
			if c.sessions[sp.DID] == sess {
				delete(c.sessions, sp.DID)
			}
			c.mu.Unlock()
		}()

		buf := make([]byte, 4096)
		var carry []byte
		for {
			for paused.Load() {
				select {
				case <-playCtx.Done():
					return
				case <-time.After(30 * time.Millisecond):
				}
			}
			n, rerr := decOut.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if len(carry) > 0 {
					chunk = append(carry, chunk...)
					carry = nil
				}
				rem := len(chunk) % 4
				if rem > 0 {
					carry = append([]byte(nil), chunk[len(chunk)-rem:]...)
					chunk = chunk[:len(chunk)-rem]
				}
				if len(chunk) > 0 {
					if werr := sink.WritePCM16LE(chunk); werr != nil {
						if playCtx.Err() == nil {
							log.Printf("LocalAudio [%s]: PCM 写入中断: %v", sp.DisplayName(), werr)
						}
						return
					}
				}
			}
			if rerr != nil {
				if rerr != io.EOF && playCtx.Err() == nil {
					log.Printf("LocalAudio [%s]: 解码流读取结束: %v", sp.DisplayName(), rerr)
				}
				if rerr == io.EOF {
					_ = sink.Flush()
				}
				return
			}
		}
	}()
	return nil
}

// OpenDirectPCM opens a lossless direct-PCM output session (bypassing MP3 encoding)
// for AirPlay 1, AirPlay 2, or Xiaomi MiPlay targeting a local ALSA soundcard.
func (c *Controller) OpenDirectPCM(parent context.Context, sp config.Speaker, sampleRate, channels int, source string, applyDelay bool) (*PCMSink, func(), error) {
	if strings.TrimSpace(sp.AudioDevice) == "" {
		return nil, nil, errors.New("未配置本机声卡设备")
	}
	if err := ValidateALSADevice(sp.AudioDevice); err != nil {
		return nil, nil, err
	}
	c.Stop(sp.DID)

	ffmpeg := ""
	if c.ffmpegFn != nil {
		ffmpeg = c.ffmpegFn()
	}
	runtimeDir := ""
	if c.runtimeFn != nil {
		runtimeDir = c.runtimeFn()
	}
	vol := c.volumeAtom(sp.DID)
	paused := &atomic.Bool{}
	muted := &atomic.Bool{}
	delayMS := 0
	if applyDelay {
		delayMS = sp.DelayMS
	}

	playCtx, cancel := context.WithCancel(parent)
	opt := SinkOptions{
		ALSADevice:  sp.AudioDevice,
		SampleRate:  sampleRate,
		Channels:    channels,
		DelayMS:     delayMS,
		SpeakerDID:  sp.DID,
		Source:      source,
		FFmpegPath:  ffmpeg,
		RuntimeDir:  runtimeDir,
		ProcessFunc: c.processFn,
		Analyzer:    c.analyzer,
		Volume:      vol,
		Muted:       muted,
		Paused:      paused,
	}
	if c.customSink != nil {
		w, err := c.customSink(opt)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		opt.CustomWriter = w
	}

	sink, err := OpenPCMSink(playCtx, opt)
	if err != nil {
		cancel()
		return nil, nil, err
	}

	done := make(chan struct{})
	sess := &localSession{
		cancel: cancel,
		done:   done,
		sink:   sink,
		paused: paused,
		direct: true,
	}
	sess.state.Store(1)

	c.mu.Lock()
	c.sessions[sp.DID] = sess
	c.mu.Unlock()

	cleanup := func() {
		sess.terminate()
		c.mu.Lock()
		if c.sessions[sp.DID] == sess {
			delete(c.sessions, sp.DID)
		}
		c.mu.Unlock()
	}
	return sink, cleanup, nil
}

// Operation implements dlna.Controller.Operation ("play", "pause", "stop").
func (c *Controller) Operation(ctx context.Context, sp config.Speaker, op string) error {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "stop":
		c.Stop(sp.DID)
		return nil
	case "pause":
		c.mu.Lock()
		s := c.sessions[sp.DID]
		c.mu.Unlock()
		if s != nil {
			s.paused.Store(true)
			s.state.Store(2)
		}
		return nil
	case "play":
		c.mu.Lock()
		s := c.sessions[sp.DID]
		c.mu.Unlock()
		if s != nil {
			s.paused.Store(false)
			s.state.Store(1)
		}
		return nil
	default:
		return fmt.Errorf("不支持的本地播放操作: %s", op)
	}
}

// Volume implements dlna.Controller.Volume with instant glitch-free software gain updates.
func (c *Controller) Volume(ctx context.Context, sp config.Speaker, volume int) error {
	if volume < 0 {
		volume = 0
	} else if volume > 100 {
		volume = 100
	}
	c.volumeAtom(sp.DID).Store(int32(volume))
	return nil
}

// Status implements dlna.Controller.Status returning the in-memory playback state and volume.
func (c *Controller) Status(ctx context.Context, sp config.Speaker) (map[string]any, error) {
	c.mu.Lock()
	s := c.sessions[sp.DID]
	c.mu.Unlock()
	status := 0
	if s != nil {
		status = int(s.state.Load())
	}
	vol := int(c.volumeAtom(sp.DID).Load())
	return map[string]any{
		"status": status,
		"volume": vol,
	}, nil
}

// UpdateDelay updates the live multi-room delay compensation of an active local speaker session.
func (c *Controller) UpdateDelay(did string, delayMS int) {
	c.mu.Lock()
	s := c.sessions[did]
	c.mu.Unlock()
	if s != nil && s.sink != nil {
		s.sink.SetDelayMS(delayMS)
	}
}
