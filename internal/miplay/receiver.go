package miplay

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BearHero520/miair-plus/internal/airplay"
	"github.com/BearHero520/miair-plus/internal/diagnostics"
	"github.com/BearHero520/miair-plus/internal/media"
)

// DirectPCMOpener opens a lossless direct PCM sink (e.g. local USB ALSA soundcard)
// when MiPlay targets a local soundcard speaker.
type DirectPCMOpener func(ctx context.Context, sampleRate, channels int, source string) (writePCM func([]byte) error, closePCM func(), err error)

// Options configures the Xiaomi MiPlay receiver lifecycle and audio target.
type Options struct {
	Host             string
	Port             int
	Name             string
	DeviceType       DeviceType
	Directory        string
	FFmpeg           string
	InitialVolume    int
	NoDiscovery      bool
	SpeakerDID       string
	Target           airplay.Target
	DirectPCM        DirectPCMOpener
	Publish          func(*media.Live) (string, func())
	Process          func() media.AudioProcess
	Analyzer         *media.Analyzer
	HasMultiRoomPeer func() bool
}

// Receiver runs mDNS Lyra/Mi-Connect discovery, Lyra UDP handshake, TCP control,
// and WFD/RTSP media streaming for Xiaomi MiPlay.
type Receiver struct {
	cancel    context.CancelFunc
	done      chan struct{}
	mu        sync.Mutex
	failure   string
	discovery *DiscoveryResponder
	lyra      *lyraServer
	listener  net.Listener
	hub       *controlHub
	source    string
	active    atomic.Bool
}

// Start launches the Xiaomi MiPlay receiver and returns once the TCP control port is bound.
func Start(parent context.Context, o Options) (*Receiver, error) {
	if o.Port == 0 {
		o.Port = DefaultControlPort
	}
	if o.Port < 1024 || o.Port > 65535 {
		return nil, errors.New("小米妙播端口范围为 1024–65535")
	}
	if o.FFmpeg == "" {
		return nil, errors.New("小米妙播需要 FFmpeg 音频组件")
	}
	if o.Target == nil {
		return nil, errors.New("请先选择一台已启用的目标音箱或 USB 声卡")
	}
	ip := net.ParseIP(o.Host)
	if ip == nil || ip.To4() == nil {
		return nil, errors.New("小米妙播需要有效的 NAS 局域网 IPv4 地址")
	}
	ip4 := ip.To4()
	name := o.Name
	if name == "" {
		name = "MiAir Plus"
	}
	id, err := LoadOrCreateIdentity(o.Directory)
	if err != nil {
		return nil, fmt.Errorf("初始化小米妙播身份失败: %w", err)
	}
	derived := DeriveIDM(id.IDMInstanceID)
	iface, linkLocalV6, globalV6, hwAddr, hasMAC := resolveInterfaceForIP(ip4)

	listener, err := net.Listen("tcp4", net.JoinHostPort(o.Host, strconv.Itoa(o.Port)))
	if err != nil {
		return nil, fmt.Errorf("小米妙播 TCP %d 无法监听，请检查端口占用: %w", o.Port, err)
	}

	ctx, cancel := context.WithCancel(parent)
	hub := newControlHub(o.InitialVolume)
	r := &Receiver{
		cancel:   cancel,
		done:     make(chan struct{}),
		listener: listener,
		hub:      hub,
	}

	hub.onSource = func(src string) {
		r.mu.Lock()
		r.source = src
		r.mu.Unlock()
	}
	hub.onMetadata = func(title, artist string) {
		o.Target.Metadata(title, artist)
	}
	hub.onVolume = func(vol int) {
		vctx, vcancel := context.WithTimeout(ctx, 5*time.Second)
		defer vcancel()
		_ = o.Target.SetVolume(vctx, vol)
	}
	hub.onState = func(playing bool) {
		r.active.Store(playing)
	}
	hub.onMediaOpen = func(sessCtx context.Context, host string, port int, keys *StreamKeys, paused *atomic.Bool, gen uint64) {
		r.mu.Lock()
		client := r.source
		r.mu.Unlock()
		if client == "" {
			client = "小米妙播"
		} else {
			client = "小米妙播 · " + client
		}
		r.active.Store(true)
		defer r.active.Store(false)
		diagnostics.Event("info", "小米妙播", "收到妙播音频流", map[string]string{"来源": client, "地址": fmt.Sprintf("%s:%d", host, port)})

		err := runRTSPMediaSession(sessCtx, host, port, keys, o.FFmpeg, paused, gen, &hub.mediaGen, func(pcmCtx context.Context) (func([]byte) error, func(), error) {
			return openMiPlayAudioBridge(pcmCtx, o, client)
		})
		if err != nil && sessCtx.Err() == nil && hub.mediaGen.Load() == gen {
			diagnostics.Event("warn", "小米妙播", "音频流通道关闭", map[string]string{"原因": err.Error()})
		}
	}

	if !o.NoDiscovery {
		lyraSrv, err := startLyraServer(ctx, ip4, id.LyraInstanceID, name, o.DeviceType, uint16(o.Port))
		if err != nil {
			_ = listener.Close()
			cancel()
			return nil, err
		}
		r.lyra = lyraSrv

		disc, err := startDiscovery(ctx, discoveryConfig{
			ReceiverName: name,
			Identity:     id,
			DeviceType:   o.DeviceType,
			LocalIP:      ip4,
			Iface:        iface,
			LinkLocalV6:  linkLocalV6,
			GlobalV6:     globalV6,
			HardwareAddr: hwAddr,
			HasMAC:       hasMAC,
		})
		if err != nil {
			lyraSrv.Close()
			_ = listener.Close()
			cancel()
			return nil, err
		}
		r.discovery = disc
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		slots := make(chan struct{}, 8)
		for {
			conn, err := listener.Accept()
			if err != nil {
				if ctx.Err() == nil {
					r.fail(err)
				}
				return
			}
			select {
			case slots <- struct{}{}:
			default:
				_ = conn.Close()
				continue
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer func() { <-slots }()
				if err := hub.serveSession(ctx, c, derived.ShortID, o.DeviceType.ModelName(), o.DeviceType); err != nil && ctx.Err() == nil {
					log.Printf("MiPlay 控制会话结束 (%s): %v", c.RemoteAddr(), err)
				}
			}(conn)
		}
	}()

	go func() {
		<-ctx.Done()
		_ = listener.Close()
		hub.closeAll()
	}()
	go func() {
		wg.Wait()
		if r.discovery != nil {
			r.discovery.Close()
		}
		if r.lyra != nil {
			r.lyra.Close()
		}
		cancel()
		close(r.done)
	}()

	return r, nil
}

// openMiPlayAudioBridge routes decoded 44.1kHz stereo S16LE PCM either directly
// (losslessly) to a local USB ALSA soundcard or via MP3 live stream to Xiaomi
// speakers (and whole-home multi-room groups when active).
func openMiPlayAudioBridge(ctx context.Context, o Options, client string) (func([]byte) error, func(), error) {
	multiRoomPeers := o.HasMultiRoomPeer != nil && o.HasMultiRoomPeer()

	// Solo local USB soundcard path: pure lossless 44.1kHz PCM straight to ALSA.
	if o.DirectPCM != nil && !multiRoomPeers {
		writePCM, closePCM, err := o.DirectPCM(ctx, 44100, 2, "miplay")
		if err != nil {
			return nil, nil, err
		}
		if err := o.Target.StartAirPlay(ctx, "", client); err != nil {
			closePCM()
			return nil, nil, err
		}
		var once sync.Once
		cleanup := func() {
			once.Do(func() {
				closePCM()
				endCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				o.Target.EndAirPlay(endCtx)
			})
		}
		return writePCM, cleanup, nil
	}

	// Cloud speaker or mixed multi-room path: Go DSP + Visualizer -> MP3 live ring -> Target.
	// If DirectPCM is also available (local target + Xiaomi multi-room peers), drive both
	// so the local USB soundcard still gets lossless PCM while peers stream MP3.
	var directWrite func([]byte) error
	var directClose func()
	if o.DirectPCM != nil {
		dw, dc, err := o.DirectPCM(ctx, 44100, 2, "miplay")
		if err == nil {
			directWrite, directClose = dw, dc
		}
	}

	live := media.NewLive(2<<20, "audio/mpeg")
	url, unpublish := o.Publish(live)
	ready := make(chan struct{})
	var readyOnce sync.Once
	minReady := 1
	if multiRoomPeers {
		minReady = 8192
	}
	w := &readyWriter{w: live, minBytes: minReady, onFirst: func() { readyOnce.Do(func() { close(ready) }) }}

	var proc media.AudioProcess
	if o.Process != nil {
		proc = o.Process()
	}
	dec, err := airplay.NewDecoderWithOptions(ctx, o.FFmpeg, airplay.SDP{Codec: "L16", Rate: 44100, Channels: 2}, w, airplay.DecoderOptions{
		Process:      proc,
		ProcessFunc:  o.Process,
		Analyzer:     o.Analyzer,
		SpeakerDID:   o.SpeakerDID,
		Source:       "miplay",
		ExtraOutputs: live.ExtraTiers(),
	})
	if err != nil {
		if directClose != nil {
			directClose()
		}
		live.Close()
		unpublish()
		return nil, nil, err
	}

	playDone := make(chan struct{})
	targetStream := url
	if directWrite != nil {
		targetStream = "direct+" + url
	}
	go func() {
		defer close(playDone)
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
		if err := o.Target.StartAirPlay(ctx, targetStream, client); err != nil && ctx.Err() == nil {
			diagnostics.Event("error", "小米妙播", "目标音箱启动播放失败", map[string]string{"原因": err.Error()})
		}
	}()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			dec.Close()
			live.Close()
			unpublish()
			<-playDone
			if directClose != nil {
				directClose()
			}
			endCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			o.Target.EndAirPlay(endCtx)
		})
	}

	writePCM := func(pcmLE []byte) error {
		if directWrite != nil {
			_ = directWrite(pcmLE)
		}
		// Convert S16LE -> S16BE for airplay.Decoder L16 input.
		n := len(pcmLE) &^ 1
		be := make([]byte, n)
		for i := 0; i < n; i += 2 {
			be[i] = pcmLE[i+1]
			be[i+1] = pcmLE[i]
		}
		return dec.WritePacket(be)
	}
	return writePCM, cleanup, nil
}

type readyWriter struct {
	w        *media.Live
	onFirst  func()
	minBytes int
	written  int
}

func (rw *readyWriter) Write(p []byte) (int, error) {
	n, err := rw.w.Write(p)
	if n > 0 && rw.onFirst != nil {
		rw.written += n
		threshold := rw.minBytes
		if threshold < 1 {
			threshold = 1
		}
		if rw.written >= threshold {
			rw.onFirst()
		}
	}
	return n, err
}

func (r *Receiver) fail(err error) {
	r.mu.Lock()
	if r.failure == "" && err != nil {
		r.failure = err.Error()
	}
	r.mu.Unlock()
	r.cancel()
}

// Error returns the fatal startup/runtime error, if any.
func (r *Receiver) Error() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failure
}

// Alive reports whether the MiPlay receiver is running cleanly.
func (r *Receiver) Alive() bool {
	select {
	case <-r.done:
		return false
	default:
		return r.Error() == ""
	}
}

// Active reports whether a MiPlay media stream is currently active.
func (r *Receiver) Active() bool {
	return r != nil && r.active.Load()
}

// SetVolume syncs a receiver-side volume change to the active MiPlay sender.
func (r *Receiver) SetVolume(percent int) {
	if r != nil && r.hub != nil {
		r.hub.SetVolume(percent)
	}
}

// SendAction sends a reverse control command to the active Xiaomi MiPlay sender.
func (r *Receiver) SendAction(action string) error {
	if r == nil || r.hub == nil {
		return errors.New("小米妙播服务未运行")
	}
	return r.hub.SendAction(action)
}

// Close stops discovery, Lyra, and TCP control listeners and waits for cleanup.
func (r *Receiver) Close() {
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
}
