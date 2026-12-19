package server

import (
	"bytes"
	"context"
	"fmt"
	"github.com/BearHero520/miair-plus/internal/ai"
	"github.com/BearHero520/miair-plus/internal/airplay"
	"github.com/BearHero520/miair-plus/internal/airplay2"
	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/diagnostics"
	"github.com/BearHero520/miair-plus/internal/dlna"
	"github.com/BearHero520/miair-plus/internal/media"
	"github.com/BearHero520/miair-plus/internal/xiaomi"
	"log"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type ttsClip struct {
	data    []byte
	expires time.Time
}

type Manager struct {
	alarms      *AlarmEngine
	mu          sync.RWMutex
	applyMu     sync.Mutex
	ctx         context.Context
	store       *config.Store
	client      *xiaomi.Client
	renderers   map[string]*dlna.Renderer
	air         map[string]*airplay.Server
	ap2         *airplay2.Receiver
	ap2Key      string
	ap2Error    string
	ap2Running  bool
	ap2Status   *airplay2.Receiver
	live        map[string]*media.Live
	names       map[string]string
	errors      map[string]string
	proxy       *media.Proxy
	events      *dlna.Events
	discovery   *dlna.Discovery
	http        *http.Server
	host        string
	port        int
	ffmpeg      string
	noDiscovery bool
	wake        chan struct{}
	closed      bool
	analyzer    *media.Analyzer
	aiEngine    *ai.Engine
	ttsClips    map[string]ttsClip
	sleepMu     sync.Mutex
	sleepEnd    time.Time
	sleepMins   int
	sleepGen    uint64
	sleepTimer  *time.Timer
}

type SleepTimerState struct {
	Active           bool   `json:"active"`
	EndsAt           string `json:"ends_at,omitempty"`
	RemainingSeconds int    `json:"remaining_seconds"`
	DurationMinutes  int    `json:"duration_minutes"`
}

func NewManager(ctx context.Context, store *config.Store, client *xiaomi.Client, noDiscovery bool) *Manager {
	m := &Manager{ctx: ctx, store: store, client: client, noDiscovery: noDiscovery, renderers: map[string]*dlna.Renderer{}, air: map[string]*airplay.Server{}, live: map[string]*media.Live{}, names: map[string]string{}, errors: map[string]string{}, wake: make(chan struct{}, 1), events: dlna.NewEvents(ctx), analyzer: media.NewAnalyzer(), ttsClips: map[string]ttsClip{}}
	m.aiEngine = ai.NewEngine(store, client, m.publishTTS)
	m.alarms = newAlarms(store, m)
	return m
}

func (m *Manager) publishTTS(mp3 []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.host == "" || m.port == 0 {
		return "", fmt.Errorf("局域网音频服务尚未启动")
	}
	now := time.Now()
	for k, c := range m.ttsClips {
		if now.After(c.expires) {
			delete(m.ttsClips, k)
		}
	}
	if len(m.ttsClips) >= 32 {
		// Evict earliest expiring clip to stay bounded.
		var oldestKey string
		var oldestTime time.Time
		for k, c := range m.ttsClips {
			if oldestKey == "" || c.expires.Before(oldestTime) {
				oldestKey = k
				oldestTime = c.expires
			}
		}
		delete(m.ttsClips, oldestKey)
	}
	id := config.Random(16)
	m.ttsClips[id] = ttsClip{data: mp3, expires: now.Add(3 * time.Minute)}
	return fmt.Sprintf("http://%s:%d/ai-tts/%s.mp3", m.host, m.port, id), nil
}

func (m *Manager) AudioProcess() media.AudioProcess {
	s := m.store.Snapshot()
	return media.NormalizeAudioProcess(media.AudioProcess{
		EQPreset: s.AudioEQPreset,
		EQBands:  s.AudioEQBands,
		Loudness: s.AudioLoudness,
		Bitrate:  s.AudioBitrate,
	})
}

func (m *Manager) MultiRoom() config.MultiRoomConfig {
	s := m.store.Snapshot()
	speakers := make([]string, 0, len(s.MultiRoom.Speakers))
	seen := map[string]bool{}
	for _, did := range s.MultiRoom.Speakers {
		if sp, ok := s.Speakers[did]; ok && sp.Enabled && !seen[did] {
			seen[did] = true
			speakers = append(speakers, did)
		}
	}
	return config.MultiRoomConfig{
		Enabled:  s.MultiRoom.Enabled,
		Speakers: speakers,
	}
}

func (m *Manager) multiRoomPeers(selfDID string) []*dlna.Renderer {
	mr := m.MultiRoom()
	if !mr.Enabled || len(mr.Speakers) < 2 {
		return nil
	}
	inGroup := false
	for _, did := range mr.Speakers {
		if did == selfDID {
			inGroup = true
			break
		}
	}
	if !inGroup {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	peers := make([]*dlna.Renderer, 0, len(mr.Speakers)-1)
	for _, did := range mr.Speakers {
		if did == selfDID {
			continue
		}
		if r := m.renderers[did]; r != nil {
			peers = append(peers, r)
		}
	}
	return peers
}

// SyncMultiRoom live-joins newly added members to an already-playing stream and stops removed followers.
func (m *Manager) SyncMultiRoom() {
	mr := m.MultiRoom()
	selected := map[string]bool{}
	for _, did := range mr.Speakers {
		selected[did] = true
	}

	m.mu.RLock()
	all := make(map[string]*dlna.Renderer, len(m.renderers))
	for did, r := range m.renderers {
		all[did] = r
	}
	m.mu.RUnlock()

	ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
	defer cancel()

	// Stop follower renderers that are no longer part of an active multi-room group.
	var wg sync.WaitGroup
	for did, r := range all {
		info := r.ActivePlayback()
		if info.Follower && (!mr.Enabled || !selected[did]) {
			wg.Add(1)
			go func(pr *dlna.Renderer) {
				defer wg.Done()
				_ = pr.StopAsPeer(ctx)
			}(r)
		}
	}

	if !mr.Enabled || len(mr.Speakers) < 2 {
		wg.Wait()
		return
	}

	// Find an active playback source among the selected speakers to live-join idle members.
	var source *dlna.Renderer
	var sourceInfo dlna.PlaybackInfo
	for _, did := range mr.Speakers {
		r := all[did]
		if r == nil {
			continue
		}
		info := r.ActivePlayback()
		if !info.Playing {
			continue
		}
		if source == nil || (!info.Follower && sourceInfo.Follower) {
			source = r
			sourceInfo = info
		}
	}
	if source == nil {
		wg.Wait()
		return
	}

	for _, did := range mr.Speakers {
		r := all[did]
		if r == nil || r == source {
			continue
		}
		info := r.ActivePlayback()
		if info.Playing {
			continue
		}
		wg.Add(1)
		go func(pr *dlna.Renderer) {
			defer wg.Done()
			if sourceInfo.AirPlay && sourceInfo.AirPlayStream != "" {
				if err := pr.StartAirPlayAsPeer(ctx, sourceInfo.AirPlayStream, sourceInfo.AirPlayClient); err != nil {
					diagnostics.Event("warn", "全屋播放", "加入当前 AirPlay 播放失败", map[string]string{"音箱": pr.Config().DisplayName(), "原因": err.Error()})
					return
				}
				pr.MetadataAsPeer(sourceInfo.Title, sourceInfo.Artist)
			} else if sourceInfo.URI != "" {
				if err := pr.PlayURIAsPeer(ctx, sourceInfo.URI, sourceInfo.Metadata, ""); err != nil {
					diagnostics.Event("warn", "全屋播放", "加入当前 DLNA 播放失败", map[string]string{"音箱": pr.Config().DisplayName(), "原因": err.Error()})
				}
			}
		}(r)
	}
	wg.Wait()
}

// StopMultiRoom stops every speaker currently selected in the whole-home group.
func (m *Manager) StopMultiRoom(ctx context.Context) int {
	mr := m.MultiRoom()
	m.mu.RLock()
	targets := make([]*dlna.Renderer, 0, len(mr.Speakers))
	for _, did := range mr.Speakers {
		if r := m.renderers[did]; r != nil {
			targets = append(targets, r)
		}
	}
	m.mu.RUnlock()
	var wg sync.WaitGroup
	for _, r := range targets {
		wg.Add(1)
		go func(pr *dlna.Renderer) {
			defer wg.Done()
			_ = pr.StopAsPeer(ctx)
		}(r)
	}
	wg.Wait()
	return len(targets)
}

// SetSpeakerVolume adjusts a single speaker's volume independently without overriding other multi-room members.
func (m *Manager) SetSpeakerVolume(ctx context.Context, did string, volume int) (string, error) {
	if volume < 0 || volume > 100 {
		return "", fmt.Errorf("音量范围为 0–100")
	}
	m.mu.RLock()
	r := m.renderers[did]
	m.mu.RUnlock()
	if r != nil {
		return r.Config().DisplayName(), r.SetVolumeAsPeer(ctx, volume)
	}
	sp, ok := m.store.Snapshot().Speakers[did]
	if !ok {
		return "", fmt.Errorf("音箱不存在")
	}
	return sp.DisplayName(), m.client.Volume(ctx, sp, volume)
}

// ControlSpeaker dispatches play/pause/stop on a speaker (automatically mirroring whole-home peers when active).
func (m *Manager) ControlSpeaker(ctx context.Context, did, action string) (string, error) {
	m.mu.RLock()
	var r *dlna.Renderer
	if did != "" {
		r = m.renderers[did]
	} else {
		for _, cand := range m.renderers {
			st := cand.Snapshot().State
			if st == "PLAYING" || st == "PAUSED_PLAYBACK" {
				r = cand
				break
			}
		}
	}
	m.mu.RUnlock()
	if r == nil {
		return "", fmt.Errorf("未找到可控制的音箱")
	}
	name := r.Config().DisplayName()
	switch action {
	case "play":
		return name, r.Play(ctx)
	case "pause":
		return name, r.Pause(ctx)
	case "stop":
		return name, r.Stop(ctx)
	default:
		return name, fmt.Errorf("不支持的播放控制动作")
	}
}

// StopAllPlaying stops every active or paused renderer concurrently.
func (m *Manager) StopAllPlaying(ctx context.Context) int {
	m.mu.RLock()
	targets := make([]*dlna.Renderer, 0, len(m.renderers))
	for _, r := range m.renderers {
		st := r.Snapshot().State
		if st == "PLAYING" || st == "PAUSED_PLAYBACK" {
			targets = append(targets, r)
		}
	}
	m.mu.RUnlock()
	var wg sync.WaitGroup
	for _, r := range targets {
		wg.Add(1)
		go func(pr *dlna.Renderer) {
			defer wg.Done()
			_ = pr.StopAsPeer(ctx)
		}(r)
	}
	wg.Wait()
	return len(targets)
}

// SleepTimer returns the live countdown state of the whole-system sleep timer.
func (m *Manager) SleepTimer() SleepTimerState {
	m.sleepMu.Lock()
	defer m.sleepMu.Unlock()
	if m.sleepEnd.IsZero() {
		return SleepTimerState{}
	}
	rem := int(time.Until(m.sleepEnd).Seconds() + 0.5)
	if rem <= 0 {
		m.sleepEnd = time.Time{}
		m.sleepMins = 0
		return SleepTimerState{}
	}
	return SleepTimerState{
		Active:           true,
		EndsAt:           m.sleepEnd.UTC().Format(time.RFC3339),
		RemainingSeconds: rem,
		DurationMinutes:  m.sleepMins,
	}
}

// SetSleepTimer configures or cancels the auto-stop sleep timer (minutes <= 0 cancels).
func (m *Manager) SetSleepTimer(minutes int) SleepTimerState {
	m.sleepMu.Lock()
	if m.sleepTimer != nil {
		m.sleepTimer.Stop()
		m.sleepTimer = nil
	}
	m.sleepGen++
	gen := m.sleepGen
	if minutes <= 0 {
		m.sleepEnd = time.Time{}
		m.sleepMins = 0
		m.sleepMu.Unlock()
		diagnostics.Event("info", "系统", "睡眠定时已取消", nil)
		return SleepTimerState{}
	}
	if minutes > 240 {
		minutes = 240
	}
	dur := time.Duration(minutes) * time.Minute
	m.sleepEnd = time.Now().Add(dur)
	m.sleepMins = minutes
	m.sleepTimer = time.AfterFunc(dur, func() {
		m.sleepMu.Lock()
		if m.sleepGen != gen {
			m.sleepMu.Unlock()
			return
		}
		m.sleepEnd = time.Time{}
		m.sleepMins = 0
		m.sleepTimer = nil
		m.sleepMu.Unlock()
		ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
		defer cancel()
		stopped := m.StopAllPlaying(ctx)
		diagnostics.Event("info", "系统", "睡眠定时已到期，已自动停止播放", map[string]string{"停止音箱数": fmt.Sprintf("%d", stopped)})
	})
	state := SleepTimerState{
		Active:           true,
		EndsAt:           m.sleepEnd.UTC().Format(time.RFC3339),
		RemainingSeconds: int(dur.Seconds()),
		DurationMinutes:  minutes,
	}
	m.sleepMu.Unlock()
	diagnostics.Event("info", "系统", "睡眠定时已开启", map[string]string{"时长": fmt.Sprintf("%d 分钟", minutes)})
	return state
}

func (m *Manager) Visualizer() media.VisualizerFrame {
	return m.analyzer.Snapshot()
}
func LANHost(configured string) (string, error) {
	if configured != "" {
		ip := net.ParseIP(configured)
		if ip == nil || ip.To4() == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return "", fmt.Errorf("请输入有效的 NAS IPv4 地址")
		}
		return ip.String(), nil
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if ip != nil && ip.To4() != nil && ip.IsPrivate() {
				return ip.String(), nil
			}
		}
	}
	return "", fmt.Errorf("未找到局域网 IPv4 地址，请在设置中填写")
}
func findFFmpeg(path string) string {
	if path != "" {
		if p, e := exec.LookPath(path); e == nil {
			return p
		}
		return ""
	}
	candidates := []string{"ffmpeg", "/usr/bin/ffmpeg", "/usr/trim/bin/ffmpeg", "/var/apps/ffmpeg/target/bin/ffmpeg"}
	if dir := airplay2.RuntimeDir(); dir != "" {
		candidates = append([]string{filepath.Join(dir, "bin/ffmpeg")}, candidates...)
	}
	for _, candidate := range candidates {
		if p, e := exec.LookPath(candidate); e == nil {
			return p
		}
	}
	return ""
}
func (m *Manager) Schedule() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}
func (m *Manager) Run() {
	go m.alarms.Run(m.ctx)
	go m.aiEngine.Run(m.ctx)
	m.Schedule()
	retry := time.NewTicker(30 * time.Second)
	defer retry.Stop()
	for {
		select {
		case <-m.ctx.Done():
			m.Close()
			return
		case <-m.wake:
			if err := m.Apply(); err != nil {
				log.Printf("服务配置生效失败: %v", err)
			}
		case <-retry.C:
			if m.store.Snapshot().AutoRecover {
				if err := m.Apply(); err != nil {
					log.Printf("服务恢复重试: %v", err)
				}
			}
		}
	}
}
func (m *Manager) publish(live *media.Live) (string, func()) {
	id := config.Random(24)
	m.mu.Lock()
	m.live[id] = live
	base := fmt.Sprintf("http://%s:%d", m.host, m.port)
	m.mu.Unlock()
	return base + "/live/" + id, func() { m.mu.Lock(); delete(m.live, id); m.mu.Unlock() }
}
func (m *Manager) Apply() error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	if m.closed {
		return context.Canceled
	}
	state := m.store.Snapshot()
	host, err := LANHost(state.Hostname)
	if err != nil {
		return err
	}
	ffmpeg := findFFmpeg(state.FFmpeg)
	if m.host != host || m.port != state.DLNAPort {
		m.stop()
		listener, err := net.Listen("tcp4", net.JoinHostPort(host, fmt.Sprint(state.DLNAPort)))
		if err != nil {
			return err
		}
		m.mu.Lock()
		m.host = host
		m.port = state.DLNAPort
		m.proxy = media.NewProxy(fmt.Sprintf("http://%s:%d", host, state.DLNAPort), state.Secret)
		m.mu.Unlock()
		mux := http.NewServeMux()
		diagnostics.Event("info", "DLNA", "投送服务已启动", map[string]string{"地址": host, "端口": fmt.Sprint(state.DLNAPort)})
		mux.Handle("/media/", m.proxy)
		mux.Handle("/alarm-audio/", m.alarms)
		mux.HandleFunc("GET /ai-tts/{file}", func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("file")
			if len(id) > 4 && id[len(id)-4:] == ".mp3" {
				id = id[:len(id)-4]
			}
			m.mu.RLock()
			clip, ok := m.ttsClips[id]
			m.mu.RUnlock()
			if !ok || time.Now().After(clip.expires) {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			http.ServeContent(w, r, id+".mp3", time.Now(), bytes.NewReader(clip.data))
		})
		mux.HandleFunc("GET /live/{id}", func(w http.ResponseWriter, r *http.Request) {
			m.mu.RLock()
			live := m.live[r.PathValue("id")]
			m.mu.RUnlock()
			if live == nil {
				http.NotFound(w, r)
				return
			}
			live.ServeHTTP(w, r)
		})
		mux.Handle("/dlna/", &dlna.HTTPHandler{Lookup: m.Lookup, Events: m.events, AutoPlay: func() bool { return m.store.Snapshot().AutoPlay }})
		m.http = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32768, BaseContext: func(net.Listener) context.Context { return m.ctx }}
		httpServer := m.http
		go func() {
			if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
				log.Printf("DLNA HTTP: %v", err)
			}
		}()
	}
	m.mu.Lock()
	previousFFmpeg := m.ffmpeg
	m.ffmpeg = ffmpeg
	m.mu.Unlock()
	if previousFFmpeg != ffmpeg {
		level, message := "info", "音频组件已检测到"
		if ffmpeg == "" {
			level, message = "error", "音频组件不可用"
		}
		diagnostics.Event(level, "FFmpeg", message, map[string]string{"路径": ffmpeg})
	}
	target := airPlay2Target(state)
	key := ""
	if target != "" {
		key = target + "\x00" + state.Speakers[target].DisplayName() + "\x00" + ffmpeg + fmt.Sprintf("\x00%d", state.AirPlay2Port)
	}
	if m.ap2 != nil && (key != m.ap2Key || !m.ap2.Alive()) {
		m.ap2.Close()
		m.ap2 = nil
	}
	// Protocol registration may take seconds; API writes return before this worker.
	for did, r := range m.renderers {
		sp, exists := state.Speakers[did]
		if !exists || !sp.Enabled || state.Xiaomi.UserID == "" {
			if a := m.air[did]; a != nil {
				a.Close()
				delete(m.air, did)
			}
			r.Close()
			m.mu.Lock()
			delete(m.renderers, did)
			m.mu.Unlock()
		}
	}
	for did, sp := range state.Speakers {
		if !sp.Enabled || state.Xiaomi.UserID == "" {
			continue
		}
		r := m.Lookup(dlna.UUID(did))
		if r == nil {
			r = dlna.NewRenderer(m.ctx, sp, m.client, m.proxy, state.DefaultVolume)
			r.Notify = func() { m.events.Changed(r) }
			r.Transcode = m.seekURL
			r.GroupPeers = m.multiRoomPeers
			go r.Poll(m.ctx)
			m.mu.Lock()
			m.renderers[did] = r
			m.mu.Unlock()
		} else {
			r.Update(sp)
		}
		nameError := ""
		if state.AirPlay && ffmpeg != "" && did != target {
			if a := m.air[did]; a != nil {
				if err = a.Rename(sp.DisplayName()); err != nil {
					nameError = err.Error()
				}
			} else {
				a, e := airplay.Start(m.ctx, host, sp.DisplayName(), did, ffmpeg, r, m.publish, !m.noDiscovery)
				if e != nil {
					nameError = e.Error()
				} else {
					a.SetAudioHooks(m.AudioProcess, m.analyzer)
					m.air[did] = a
				}
			}
		} else if a := m.air[did]; a != nil {
			a.Close()
			delete(m.air, did)
		}
		m.mu.Lock()
		oldName, oldError := m.names[did], m.errors[did]
		m.names[did] = sp.DisplayName()
		m.errors[did] = nameError
		m.mu.Unlock()
		if oldName != sp.DisplayName() {
			diagnostics.Event("info", "发现服务", "音箱投送名称已更新", map[string]string{"音箱": sp.DisplayName()})
		}
		if nameError != "" && oldError != nameError {
			diagnostics.Event("error", "发现服务", "广播更新失败", map[string]string{"音箱": sp.DisplayName(), "原因": nameError})
		}
	}
	ap2Error := ""
	if target != "" && m.ap2 == nil && !m.noDiscovery {
		m.ap2, err = airplay2.Start(m.ctx, airplay2.Options{Host: host, Port: state.AirPlay2Port, Name: state.Speakers[target].DisplayName(), Directory: filepath.Join(m.store.Directory(), "airplay2"), Runtime: airplay2.RuntimeDir(), FFmpeg: ffmpeg, Target: m.Lookup(dlna.UUID(target)), Publish: m.publish, Process: m.AudioProcess, Analyzer: m.analyzer, SpeakerDID: target})
		if err != nil {
			ap2Error = err.Error()
		} else {
			m.ap2Key = key
		}
	}
	if state.AirPlay && state.AirPlay2 && target == "" {
		ap2Error = "请选择一台已启用的音箱并登录小米账号"
	}
	m.mu.Lock()
	previousError, previousRunning := m.ap2Error, m.ap2Running
	m.ap2Error, m.ap2Running = ap2Error, m.ap2 != nil && m.ap2.Alive()
	m.ap2Status = m.ap2
	m.mu.Unlock()
	if ap2Error != "" && previousError != ap2Error {
		level := "error"
		if target == "" {
			level = "warn"
		}
		diagnostics.Event(level, "AirPlay 2", "接收组件未就绪", map[string]string{"原因": ap2Error})
	} else if m.ap2 != nil && !previousRunning {
		diagnostics.Event("info", "AirPlay 2", "接收组件已就绪", nil)
	}
	if !m.noDiscovery {
		if m.discovery == nil {
			d := dlna.NewDiscovery(host, state.DLNAPort)
			d.Set(m.ids())
			if err = d.Start(m.ctx); err != nil {
				return err
			}
			m.discovery = d
		} else {
			m.discovery.Set(m.ids())
			m.discovery.Announce()
		}
	}
	return nil
}
func (m *Manager) ids() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ids := []string{}
	for did := range m.renderers {
		ids = append(ids, dlna.UUID(did))
	}
	return ids
}
func (m *Manager) Lookup(id string) *dlna.Renderer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for did, r := range m.renderers {
		if dlna.UUID(did) == id {
			return r
		}
	}
	return nil
}
func (m *Manager) Snapshots() []dlna.Snapshot {
	state := m.store.Snapshot()
	out := []dlna.Snapshot{}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for did, sp := range state.Speakers {
		var s dlna.Snapshot
		if r := m.renderers[did]; r != nil {
			s = r.Snapshot()
		} else {
			s = dlna.Snapshot{DID: did, Name: sp.Name, DLNAName: sp.DisplayName(), Hardware: sp.Hardware, Enabled: sp.Enabled, Compatibility: sp.Compatibility, State: "STOPPED", UDN: dlna.UUID(did)}
		}
		s.DLNAName = sp.DisplayName()
		s.NameSync = "synced"
		if m.names[did] != sp.DisplayName() && sp.Enabled {
			s.NameSync = "pending"
		}
		if m.errors[did] != "" {
			s.NameSync = "failed"
			s.Error = m.errors[did]
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DID < out[j].DID })
	return out
}
func (m *Manager) Info() (host string, port, count int, running, codec bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.host, m.port, len(m.renderers), m.host != "", m.ffmpeg != ""
}
func (m *Manager) stop() {
	if m.ap2 != nil {
		m.ap2.Close()
		m.ap2 = nil
	}
	for did, a := range m.air {
		a.Close()
		delete(m.air, did)
	}
	if m.discovery != nil {
		m.discovery.Stop()
		m.discovery = nil
	}
	if m.http != nil {
		m.http.Close()
		m.http = nil
	}
	m.mu.Lock()
	for _, r := range m.renderers {
		r.Close()
	}
	m.renderers = map[string]*dlna.Renderer{}
	for _, l := range m.live {
		l.Close()
	}
	m.live = map[string]*media.Live{}
	m.host = ""
	m.port = 0
	m.ap2Status = nil
	m.ap2Running = false
	m.mu.Unlock()
}
func airPlay2Target(s config.State) string {
	if !s.AirPlay || !s.AirPlay2 || s.Xiaomi.UserID == "" {
		return ""
	}
	if s.AirPlay2Target != "" {
		if sp, ok := s.Speakers[s.AirPlay2Target]; ok && sp.Enabled {
			return s.AirPlay2Target
		}
		return ""
	}
	ids := []string{}
	for did, sp := range s.Speakers {
		if sp.Enabled {
			ids = append(ids, did)
		}
	}
	sort.Strings(ids)
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}
func (m *Manager) AirPlay2Info() (bool, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.ap2Status != nil {
		return m.ap2Status.Alive(), m.ap2Status.Error()
	}
	return m.ap2Running, m.ap2Error
}
func (m *Manager) Close() {
	m.sleepMu.Lock()
	if m.sleepTimer != nil {
		m.sleepTimer.Stop()
		m.sleepTimer = nil
	}
	m.sleepEnd = time.Time{}
	m.sleepMins = 0
	m.sleepMu.Unlock()
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.closed = true
	m.stop()
}
