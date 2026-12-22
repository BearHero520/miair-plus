// Package airplay2 supervises native Shairport Sync and NQPTP. Protocol parsing,
// authentication and clock recovery stay in the upstream receiver.
package airplay2

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/BearHero520/miair-plus/internal/airplay"
	"github.com/BearHero520/miair-plus/internal/media"
)

type Options struct {
	Host, Name, Directory, Runtime, FFmpeg string
	Port                                   int
	Target                                 airplay.Target
	DirectPCM                              airplay.DirectPCMOpener
	HasMultiRoomPeer                       func() bool
	Publish                                func(*media.Live) (string, func())
	Process                                func() media.AudioProcess
	Analyzer                               *media.Analyzer
	SpeakerDID                             string
}

type Receiver struct {
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	failure string
}

func RuntimeDir() string {
	if dir := os.Getenv("MIAIR_AUDIO_DIR"); dir != "" {
		return dir
	}
	if exe, e := os.Executable(); e == nil {
		dir := filepath.Join(filepath.Dir(exe), "..", "..", "runtime", runtime.GOARCH)
		if st, e := os.Stat(filepath.Join(dir, "bin", "ffmpeg")); e == nil && !st.IsDir() {
			return filepath.Clean(dir)
		}
	}
	return ""
}

func interfaceName(host string) (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range interfaces {
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ip, _, _ := net.ParseCIDR(addr.String())
			if ip != nil && ip.String() == host {
				return iface.Name, nil
			}
		}
	}
	return "", errors.New("AirPlay 2 找不到所选 NAS 地址对应的网卡")
}

// strconv.Quote produces libconfig-compatible strings for validated UTF-8 names.
func configuration(name, iface string, port, metadataPort int) string {
	return fmt.Sprintf(`general = { name = %s; interface = %s; port = %d; service_type = "airplay2"; output_backend = "stdout"; nqptp_shared_memory_interface_name = "/nqptp"; ignore_volume_control = "yes"; };
stdout = { output_rate = 44100; output_format = "S16_BE"; output_channels = 2; };
metadata = { enabled = "yes"; include_cover_art = "no"; socket_address = "127.0.0.1"; socket_port = %d; socket_msglength = 4096; };
sessioncontrol = { active_state_timeout = 10.0; };
`, strconv.Quote(name), strconv.Quote(iface), port, metadataPort)
}

var volumeSettleDelay = 120 * time.Millisecond

// parseVolume converts Shairport Sync's ssnc/pvol payload
// ("airplay_volume,volume,lowest_volume,highest_volume") into a 0-100 hardware
// speaker volume. Both -144 dB (explicit mute) and <= -30 dB (slider bottom)
// map to 0 so muting from iOS Control Center actually silences the speaker.
func parseVolume(payload string) (int, bool) {
	first, _, _ := strings.Cut(strings.TrimSpace(payload), ",")
	db, err := strconv.ParseFloat(strings.TrimSpace(first), 64)
	if err != nil || math.IsNaN(db) || math.IsInf(db, 0) {
		return 0, false
	}
	if db <= -30 {
		return 0, true
	}
	volume := int(math.Round((db + 30) * 100 / 30))
	if volume < 1 {
		volume = 1
	}
	if volume > 100 {
		volume = 100
	}
	return volume, true
}

func (r *Receiver) fail(err error) {
	r.mu.Lock()
	if r.failure == "" {
		r.failure = err.Error()
		log.Printf("AirPlay 2: %v", err)
	}
	r.mu.Unlock()
	r.cancel()
}
func (r *Receiver) Error() string { r.mu.Lock(); defer r.mu.Unlock(); return r.failure }
func (r *Receiver) Close()        { r.cancel(); <-r.done }
func (r *Receiver) Alive() bool {
	select {
	case <-r.done:
		return false
	default:
		return r.Error() == ""
	}
}

func Start(parent context.Context, o Options) (*Receiver, error) {
	if o.Port == 0 {
		o.Port = 7000
	}
	if o.Port < 1024 || o.Port > 65535 {
		return nil, errors.New("AirPlay 2 端口范围为 1024–65535")
	}
	if runtime.GOOS != "linux" {
		return nil, errors.New("AirPlay 2 原生接收组件仅支持 Linux NAS")
	}
	if o.Runtime == "" || o.FFmpeg == "" {
		return nil, errors.New("缺少 AirPlay 2 原生组件，请安装包含音频组件的通用 FPK")
	}
	for _, bin := range []string{"shairport-sync", "nqptp"} {
		if _, err := exec.LookPath(filepath.Join(o.Runtime, "bin", bin)); err != nil {
			return nil, fmt.Errorf("缺少 %s: %w", bin, err)
		}
	}
	if _, err := os.Stat("/run/dbus/system_bus_socket"); err != nil {
		return nil, errors.New("AirPlay 2 需要 NAS 系统 D-Bus 和 Avahi 服务；DLNA 不受影响")
	}
	iface, err := interfaceName(o.Host)
	if err != nil {
		return nil, err
	}
	// Never connect to, kill, or claim another receiver already using our RTSP port.
	probe, err := net.Listen("tcp4", net.JoinHostPort(o.Host, strconv.Itoa(o.Port)))
	if err != nil {
		return nil, fmt.Errorf("AirPlay 2 TCP %d 无法监听，请检查端口占用: %w", o.Port, err)
	}
	probe.Close()
	metadata, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(o.Directory, 0700); err != nil {
		metadata.Close()
		return nil, err
	}
	configPath := filepath.Join(o.Directory, "shairport-sync.conf")
	if err = os.WriteFile(configPath, []byte(configuration(o.Name, iface, o.Port, metadata.LocalAddr().(*net.UDPAddr).Port)), 0600); err != nil {
		metadata.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	r := &Receiver{cancel: cancel, done: make(chan struct{})}
	var wg sync.WaitGroup
	// NQPTP alone receives CAP_NET_BIND_SERVICE during package startup. The Go
	// service and Shairport Sync retain the unprivileged package account.
	start := func(cmd *exec.Cmd) error {
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 3 * time.Second
		stderr, e := cmd.StderrPipe()
		if e != nil {
			return e
		}
		if e = cmd.Start(); e != nil {
			stderr.Close()
			return e
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			scanner := bufio.NewScanner(stderr)
			for scanner.Scan() {
				line := scanner.Text()
				if len(line) > 2048 {
					line = line[:2048]
				}
				log.Printf("AirPlay 2 %s: %s", filepath.Base(cmd.Path), line)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			e := cmd.Wait()
			if ctx.Err() == nil {
				r.fail(fmt.Errorf("%s 已退出 (%v)，请检查组件日志及 UDP 319/320、Avahi 服务", filepath.Base(cmd.Path), e))
			}
		}()
		return nil
	}
	abort := func(e error) (*Receiver, error) { cancel(); metadata.Close(); wg.Wait(); return nil, e }
	clock := exec.CommandContext(ctx, filepath.Join(o.Runtime, "bin/nqptp"))
	if err = start(clock); err != nil {
		return abort(err)
	}
	select {
	case <-ctx.Done():
		return abort(errors.New(r.Error()))
	case <-time.After(600 * time.Millisecond):
	}
	receiver := exec.CommandContext(ctx, filepath.Join(o.Runtime, "bin/shairport-sync"), "-u", "-v", "-c", configPath)
	pcm, err := receiver.StdoutPipe()
	if err != nil {
		return abort(err)
	}
	if err = start(receiver); err != nil {
		pcm.Close()
		return abort(err)
	}
	wg.Add(1)
	go func() { defer wg.Done(); r.bridge(ctx, o, pcm, metadata) }()
	go func() { <-ctx.Done(); metadata.Close(); pcm.Close() }()
	go func() { wg.Wait(); cancel(); close(r.done) }()
	// Do not report readiness on exec success alone. Detect early native crashes.
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.Close()
			return nil, fmt.Errorf("AirPlay 2 启动失败: %s", r.Error())
		case <-timer.C:
			r.fail(fmt.Errorf("AirPlay 2 未在 TCP %d 就绪", o.Port))
			r.Close()
			return nil, errors.New(r.Error())
		case <-ticker.C:
			c, e := net.DialTimeout("tcp4", net.JoinHostPort(o.Host, strconv.Itoa(o.Port)), 100*time.Millisecond)
			if e == nil {
				c.Close()
				return r, nil
			}
		}
	}
}

// The two producer queues are bounded. A failed decoder cancels the receiver,
// allowing the manager's recovery loop to rebuild the entire audio pipeline.
func (r *Receiver) bridge(ctx context.Context, o Options, pcm io.Reader, metadata *net.UDPConn) {
	chunks := make(chan []byte, 4)
	events := make(chan string, 16)
	var producers sync.WaitGroup
	producers.Add(2)
	go func() {
		defer producers.Done()
		b := make([]byte, 8192)
		for {
			n, e := pcm.Read(b)
			if n > 0 {
				p := append([]byte(nil), b[:n]...)
				select {
				case chunks <- p:
				case <-ctx.Done():
					return
				}
			}
			if e != nil {
				if ctx.Err() == nil {
					r.fail(fmt.Errorf("PCM 输出中断: %w", e))
				}
				return
			}
		}
	}()
	go func() {
		defer producers.Done()
		b := make([]byte, 4096)
		for {
			n, _, e := metadata.ReadFromUDP(b)
			if e != nil {
				return
			}
			if n < 8 {
				continue
			}
			event := string(b[:n])
			select {
			case events <- event:
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		r.cancel()
		metadata.Close()
		if c, ok := pcm.(io.Closer); ok {
			c.Close()
		}
		producers.Wait()
	}()
	var decoder *airplay.Decoder
	var live *media.Live
	var stop context.CancelFunc
	var unpublish func()
	var directClose func()
	var playDone chan struct{}
	var lastPCM time.Time
	volumeCh := make(chan int, 1)
	drainVolume := func() {
		select {
		case <-volumeCh:
		default:
		}
	}
	pushVolume := func(vol int) {
		drainVolume()
		volumeCh <- vol
	}
	ended := false
	muted := false
	hasVol := false
	lastVol := 0
	end := func() {
		if decoder == nil {
			return
		}
		stop()
		decoder.Close()
		if directClose != nil {
			directClose()
			directClose = nil
		}
		if live != nil {
			live.Close()
			live = nil
		}
		if unpublish != nil {
			unpublish()
			unpublish = nil
		}
		<-playDone
		drainVolume()
		endCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		o.Target.EndAirPlay(endCtx)
		cancel()
		decoder = nil
	}
	defer end()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-events:
			if e[:8] == "ssncpend" {
				ended = true
				end()
			}
			if e[:8] == "ssncpbeg" {
				ended = false
			}
			if e[:8] == "ssncpvol" {
				raw := strings.TrimSpace(e[8:])
				if vol, ok := parseVolume(raw); ok {
					newMuted := vol == 0
					if newMuted != muted {
						muted = newMuted
						log.Printf("AirPlay 2: 静音状态更新 muted=%v (pvol=%s)", muted, raw)
					}
					if !hasVol || vol != lastVol {
						lastVol = vol
						hasVol = true
						pushVolume(vol)
					}
				}
			}
			if len(e) <= 2056 && decoder != nil && strings.HasPrefix(e, "core") {
				// Artist/title packets may arrive independently; renderer owns merging.
				if e[4:8] == "minm" {
					o.Target.Metadata(e[8:], "")
				}
			}
		case <-tick.C:
			if decoder != nil && time.Since(lastPCM) > 12*time.Second {
				end()
			}
		case b := <-chunks:
			if ended {
				continue
			}
			lastPCM = time.Now()
			if decoder == nil {
				audioCtx, cancel := context.WithCancel(ctx)
				stop = cancel
				ready := make(chan struct{})
				var rawPCMWriter func([]byte) error
				hasPeers := o.HasMultiRoomPeer != nil && o.HasMultiRoomPeer()
				if o.DirectPCM != nil {
					w, closeFn, e := o.DirectPCM(audioCtx, 44100, 2, "airplay2")
					if e != nil {
						cancel()
						r.fail(fmt.Errorf("打开本机声卡失败: %w", e))
						return
					}
					rawPCMWriter = w
					directClose = closeFn
				}
				var outWriter io.Writer
				streamArg := ""
				if o.DirectPCM == nil || hasPeers {
					live = media.NewLive(2<<20, "audio/mpeg")
					url, remove := o.Publish(live)
					unpublish = remove
					if o.DirectPCM != nil {
						streamArg = "direct+" + url
					} else {
						streamArg = url
					}
					minReady := 1
					if hasPeers {
						minReady = 8192
					}
					outWriter = &audioReady{Writer: live, ready: ready, minBytes: minReady}
				} else {
					close(ready)
				}
				var proc media.AudioProcess
				if o.Process != nil {
					proc = o.Process()
				}
				var extraOutputs []media.BitrateTier
				if live != nil {
					extraOutputs = live.ExtraTiers()
				}
				d, e := airplay.NewDecoderWithOptions(audioCtx, o.FFmpeg, airplay.SDP{Codec: "L16", Rate: 44100, Channels: 2}, outWriter, airplay.DecoderOptions{
					Process:      proc,
					ProcessFunc:  o.Process,
					Analyzer:     o.Analyzer,
					SpeakerDID:   o.SpeakerDID,
					Source:       "airplay2",
					RawPCMWriter: rawPCMWriter,
					ExtraOutputs: extraOutputs,
				})
				if e != nil {
					cancel()
					if directClose != nil {
						directClose()
						directClose = nil
					}
					if live != nil {
						live.Close()
						live = nil
					}
					if unpublish != nil {
						unpublish()
						unpublish = nil
					}
					r.fail(e)
					return
				}
				decoder = d
				playDone = make(chan struct{})
				done := playDone
				go func(targetStream string) {
					defer close(done)
					select {
					case <-ready:
					case <-audioCtx.Done():
						return
					}
					// Ignore Shairport Sync's automatic session-start pvol replay so
					// reconnecting preserves the speaker's current volume instead of
					// clicking or snapping back to a stale low/muted volume.
					drainVolume()
					if audioCtx.Err() != nil {
						return
					}
					if targetStream == "" {
						log.Printf("AirPlay 2: 本机声卡无损直通已就绪")
					} else {
						log.Printf("AirPlay 2: 转码音频已就绪，正在通知音箱播放")
					}
					if e := o.Target.StartAirPlay(audioCtx, targetStream, "AirPlay 2"); e != nil && audioCtx.Err() == nil {
						r.fail(fmt.Errorf("音箱启动播放失败: %w", e))
						return
					}
					// Apply subsequent AirPlay 2 volume changes directly to the speaker's
					// hardware volume, coalescing rapid slider drags so volume jumps promptly
					// instead of ramping slowly through the buffered audio stream.
					for {
						var vol int
						select {
						case <-audioCtx.Done():
							return
						case vol = <-volumeCh:
						}
						if volumeSettleDelay > 0 {
							timer := time.NewTimer(volumeSettleDelay)
						settle:
							for {
								select {
								case <-audioCtx.Done():
									timer.Stop()
									return
								case vol = <-volumeCh:
									if !timer.Stop() {
										select {
										case <-timer.C:
										default:
										}
									}
									timer.Reset(volumeSettleDelay)
								case <-timer.C:
									break settle
								}
							}
						}
						log.Printf("AirPlay 2: 同步音箱音量 -> %d", vol)
						vCtx, vCancel := context.WithTimeout(audioCtx, 5*time.Second)
						if err := o.Target.SetVolume(vCtx, vol); err != nil && audioCtx.Err() == nil {
							log.Printf("AirPlay 2: 音箱音量同步失败: %v", err)
						}
						vCancel()
					}
				}(streamArg)
			}
			// Hard-mute PCM whenever AirPlay volume is 0 so speakers with a non-zero
			// minimum hardware volume (e.g. clamped to 4) still go completely silent.
			if muted {
				clear(b)
			}
			if e := decoder.WritePacket(b); e != nil {
				if ctx.Err() == nil {
					r.fail(fmt.Errorf("音频转码中断: %w", e))
				}
				return
			}
		}
	}
}

// Cloud playback begins only once the decoder has emitted enough MP3 bytes.
type audioReady struct {
	io.Writer
	ready    chan struct{}
	once     sync.Once
	minBytes int
	written  int
}

func (w *audioReady) Write(p []byte) (int, error) {
	n, e := w.Writer.Write(p)
	if n > 0 {
		w.written += n
		threshold := w.minBytes
		if threshold < 1 {
			threshold = 1
		}
		if w.written >= threshold {
			w.once.Do(func() { close(w.ready) })
		}
	}
	return n, e
}
