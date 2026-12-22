package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"github.com/BearHero520/miair-plus/internal/ai"
	"github.com/BearHero520/miair-plus/internal/airplay"
	"github.com/BearHero520/miair-plus/internal/airplay2"
	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/diagnostics"
	"github.com/BearHero520/miair-plus/internal/dlna"
	"github.com/BearHero520/miair-plus/internal/localaudio"
	"github.com/BearHero520/miair-plus/internal/media"
	"github.com/BearHero520/miair-plus/internal/miplay"
	"github.com/BearHero520/miair-plus/internal/xiaomi"
	"log"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ttsClip struct {
	data    []byte
	expires time.Time
}

type calibrationSession struct {
	id      string
	data    []byte
	mime    string
	barrier *media.SyncBarrier
	targets []string
	expires time.Time
	timer   *time.Timer
}

type Manager struct {
	alarms      *AlarmEngine
	mu          sync.RWMutex
	applyMu     sync.Mutex
	ctx         context.Context
	store       *config.Store
	client      *xiaomi.Client
	local       *localaudio.Controller
	renderers   map[string]*dlna.Renderer
	air         map[string]*airplay.Server
	ap2         *airplay2.Receiver
	ap2Key      string
	ap2Error    string
	ap2Running  bool
	ap2Status   *airplay2.Receiver
	mp          *miplay.Receiver
	mpKey       string
	mpError     string
	mpRunning   bool
	mpStatus    *miplay.Receiver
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
	calMu       sync.Mutex
	calMP3      []byte
	calSession  *calibrationSession
}

type SleepTimerState struct {
	Active           bool   `json:"active"`
	EndsAt           string `json:"ends_at,omitempty"`
	RemainingSeconds int    `json:"remaining_seconds"`
	DurationMinutes  int    `json:"duration_minutes"`
}

func NewManager(ctx context.Context, store *config.Store, client *xiaomi.Client, noDiscovery bool) *Manager {
	m := &Manager{ctx: ctx, store: store, client: client, noDiscovery: noDiscovery, renderers: map[string]*dlna.Renderer{}, air: map[string]*airplay.Server{}, live: map[string]*media.Live{}, names: map[string]string{}, errors: map[string]string{}, wake: make(chan struct{}, 1), events: dlna.NewEvents(ctx), analyzer: media.NewAnalyzer(), ttsClips: map[string]ttsClip{}}
	m.local = localaudio.NewController(
		func() string {
			m.mu.RLock()
			defer m.mu.RUnlock()
			if m.ffmpeg != "" {
				return m.ffmpeg
			}
			return findFFmpeg(m.store.Snapshot().FFmpeg)
		},
		airplay2.RuntimeDir,
		m.AudioProcess,
		m.analyzer,
		func() int { return m.store.Snapshot().DefaultVolume },
	)
	m.local.SetDelayActiveHook(func(did string) bool {
		if m.isCalibratingSpeaker(did) {
			return true
		}
		// In Controller.Play (HTTP/DLNA/follower path), only delay local ALSA output
		// when there is at least one remote Xiaomi cloud speaker in the multi-room group.
		// When all multi-room members are local USB soundcards (or this USB card is a
		// follower pulling /live/<id> from a direct-PCM USB master), avoid double-delaying.
		for _, peer := range m.multiRoomPeers(did) {
			if !peer.Config().IsLocal() {
				return true
			}
		}
		return false
	})
	m.aiEngine = ai.NewEngine(store, client, m.publishTTS)
	m.alarms = newAlarms(store, m)
	return m
}

func (m *Manager) directPCMOpener(did string) airplay.DirectPCMOpener {
	return func(ctx context.Context, rate, channels int, source string) (func([]byte) error, func(), error) {
		sp, ok := m.store.Snapshot().Speakers[did]
		if !ok || !sp.IsLocal() {
			return nil, nil, fmt.Errorf("本机声卡音箱不存在")
		}
		applyDelay := len(m.multiRoomPeers(did)) > 0
		if applyDelay && sp.AutoDelay {
			est := m.estimateLocalDelay(ctx, did, nil, false)
			sp.DelayMS = est.RecommendedMS
		}
		sink, closeFn, err := m.local.OpenDirectPCM(ctx, sp, rate, channels, source, applyDelay)
		if err != nil {
			return nil, nil, err
		}
		return sink.WritePCM16LE, closeFn, nil
	}
}

// DelayEstimate describes an automatically measured or estimated multi-room
// alignment delay for a local ALSA soundcard paired with Xiaomi cloud speakers.
type DelayEstimate struct {
	RecommendedMS int    `json:"recommended_ms"`
	Method        string `json:"method"`
	BitrateKbps   int    `json:"bitrate_kbps"`
	PeerCount     int    `json:"peer_count"`
	Detail        string `json:"detail"`
}

func speakerBufferBaselineMS(hardware string) int {
	h := strings.ToUpper(hardware)
	switch {
	case strings.Contains(h, "L16A"), strings.Contains(h, "L17A"), strings.Contains(h, "L15A"),
		strings.Contains(h, "OH2"), strings.Contains(h, "X08C"), strings.Contains(h, "X08E"), strings.Contains(h, "X8F"):
		return 420
	default:
		return 520
	}
}

func roundDelay50(ms int) int {
	if ms < 150 {
		ms = 150
	}
	if ms > 2500 {
		ms = 2500
	}
	return ((ms + 25) / 50) * 50
}

func (m *Manager) estimateLocalDelay(ctx context.Context, localDID string, liveTel *media.LiveTelemetry, probeRPC bool) DelayEstimate {
	state := m.store.Snapshot()
	bitrate := m.LiveAudioProcess().Bitrate
	if bitrate != 128 && bitrate != 192 && bitrate != 256 && bitrate != 320 {
		bitrate = 192
	}

	// Collect Xiaomi peer speakers (prefer active multi-room members, fallback to enabled Xiaomi speakers).
	var peers []config.Speaker
	mr := m.MultiRoom()
	for _, id := range mr.Speakers {
		if id == localDID {
			continue
		}
		if sp, ok := state.Speakers[id]; ok && sp.Enabled && !sp.IsLocal() {
			peers = append(peers, sp)
		}
	}
	if len(peers) == 0 {
		for id, sp := range state.Speakers {
			if id != localDID && sp.Enabled && !sp.IsLocal() {
				peers = append(peers, sp)
			}
		}
	}

	pipelineMS := 480
	if len(peers) > 0 {
		sum := 0
		for _, p := range peers {
			sum += speakerBufferBaselineMS(p.Hardware)
		}
		pipelineMS = sum / len(peers)
	}

	// Prefer real-time HTTP stream telemetry from an active Live ring if available.
	tel := liveTel
	if tel == nil {
		m.mu.RLock()
		for _, lv := range m.live {
			t := lv.Telemetry()
			if t.Clients > 0 && !t.LastConnectAt.IsZero() && time.Since(t.LastConnectAt) < 10*time.Minute {
				copyT := t
				if tel == nil || copyT.LastConnectAt.After(tel.LastConnectAt) {
					tel = &copyT
				}
			}
		}
		m.mu.RUnlock()
	}
	if tel != nil && tel.Clients > 0 && !tel.LastConnectAt.IsZero() {
		lagBytes := tel.StartLagBytes
		if lagBytes <= 0 {
			lagBytes = 16384
		}
		streamLagMS := int((lagBytes * 8) / int64(bitrate))
		flushMS := int(tel.FirstFlushDelay.Milliseconds())
		if flushMS < 0 {
			flushMS = 0
		}
		if flushMS > 400 {
			flushMS = 400
		}
		rec := roundDelay50(streamLagMS + pipelineMS + flushMS)
		return DelayEstimate{
			RecommendedMS: rec,
			Method:        "live_stream",
			BitrateKbps:   bitrate,
			PeerCount:     len(peers),
			Detail:        fmt.Sprintf("基于实时流实测（流窗口 %d ms + 音箱解码缓冲 %d ms + 传输响应 %d ms，%d kbps）", streamLagMS, pipelineMS, flushMS, bitrate),
		}
	}

	windowMS := (16384 * 8) / bitrate
	if probeRPC && state.Xiaomi.UserID != "" && len(peers) > 0 {
		var rttSum time.Duration
		okCount := 0
		limit := len(peers)
		if limit > 2 {
			limit = 2
		}
		for i := 0; i < limit; i++ {
			pctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			t0 := time.Now()
			_, err := m.client.Status(pctx, peers[i])
			cancel()
			if err == nil {
				rttSum += time.Since(t0)
				okCount++
			}
		}
		if okCount > 0 {
			avgRTT := rttSum / time.Duration(okCount)
			netMS := int(avgRTT.Milliseconds() / 2)
			if netMS > 350 {
				netMS = 350
			}
			rec := roundDelay50(windowMS + pipelineMS + netMS)
			return DelayEstimate{
				RecommendedMS: rec,
				Method:        "rpc_probe",
				BitrateKbps:   bitrate,
				PeerCount:     okCount,
				Detail:        fmt.Sprintf("已探测 %d 台小爱音箱（流窗口 %d ms + 音箱解码缓冲 %d ms + 网络响应 %d ms，%d kbps）", okCount, windowMS, pipelineMS, netMS, bitrate),
			}
		}
	}

	rec := roundDelay50(windowMS + pipelineMS)
	return DelayEstimate{
		RecommendedMS: rec,
		Method:        "bitrate_estimate",
		BitrateKbps:   bitrate,
		PeerCount:     len(peers),
		Detail:        fmt.Sprintf("按 %d kbps 实时流窗口（%d ms）+ 音箱解码缓冲（%d ms）自适应估算；与小爱混播时会自动根据实时流微调", bitrate, windowMS, pipelineMS),
	}
}

func (m *Manager) onLiveStreamTelemetry(tel media.LiveTelemetry) {
	mr := m.MultiRoom()
	if !mr.Enabled || len(mr.Speakers) < 2 {
		return
	}
	state := m.store.Snapshot()
	for _, did := range mr.Speakers {
		sp, ok := state.Speakers[did]
		if !ok || !sp.IsLocal() || !sp.AutoDelay {
			continue
		}
		est := m.estimateLocalDelay(m.ctx, did, &tel, false)
		m.local.UpdateDelay(did, est.RecommendedMS)
		if sp.DelayMS != est.RecommendedMS {
			targetDID := did
			rec := est.RecommendedMS
			_ = m.store.Update(func(s *config.State) error {
				if cur, exists := s.Speakers[targetDID]; exists && cur.AutoDelay {
					cur.DelayMS = rec
					s.Speakers[targetDID] = cur
				}
				return nil
			})
			if r := m.Lookup(dlna.UUID(targetDID)); r != nil {
				if updated, ok := m.store.Snapshot().Speakers[targetDID]; ok {
					r.Update(updated)
				}
			}
			diagnostics.Event("info", "本机声卡", "全屋同步延迟已自适应校准", map[string]string{
				"声卡":  sp.DisplayName(),
				"延迟":  fmt.Sprintf("%d ms", rec),
				"依据":  est.Detail,
			})
		}
	}
}

func (m *Manager) CalibrateLocalDelay(ctx context.Context, did string) (DelayEstimate, error) {
	sp, ok := m.store.Snapshot().Speakers[did]
	if !ok || !sp.IsLocal() {
		return DelayEstimate{}, fmt.Errorf("本机声卡音箱不存在")
	}
	est := m.estimateLocalDelay(ctx, did, nil, true)
	if err := m.store.Update(func(s *config.State) error {
		cur, exists := s.Speakers[did]
		if !exists {
			return fmt.Errorf("本机声卡音箱不存在")
		}
		cur.DelayMS = est.RecommendedMS
		cur.AutoDelay = true
		s.Speakers[did] = cur
		return nil
	}); err != nil {
		return est, err
	}
	if updated, ok := m.store.Snapshot().Speakers[did]; ok {
		if r := m.Lookup(dlna.UUID(did)); r != nil {
			r.Update(updated)
		}
	}
	m.UpdateLocalSpeakerDelay(did, est.RecommendedMS)
	diagnostics.Event("info", "本机声卡", "全屋同步延迟测算完成", map[string]string{
		"声卡": sp.DisplayName(),
		"建议": fmt.Sprintf("%d ms", est.RecommendedMS),
		"方式": est.Method,
	})
	return est, nil
}

func (m *Manager) RefreshAutoDelays() {
	state := m.store.Snapshot()
	for did, sp := range state.Speakers {
		if !sp.IsLocal() || !sp.AutoDelay {
			continue
		}
		est := m.estimateLocalDelay(m.ctx, did, nil, false)
		if sp.DelayMS != est.RecommendedMS {
			targetDID := did
			rec := est.RecommendedMS
			_ = m.store.Update(func(s *config.State) error {
				if cur, exists := s.Speakers[targetDID]; exists && cur.AutoDelay {
					cur.DelayMS = rec
					s.Speakers[targetDID] = cur
				}
				return nil
			})
			if updated, ok := m.store.Snapshot().Speakers[targetDID]; ok {
				if r := m.Lookup(dlna.UUID(targetDID)); r != nil {
					r.Update(updated)
				}
			}
		}
		m.UpdateLocalSpeakerDelay(did, est.RecommendedMS)
	}
}

func (m *Manager) LocalAudioDiagnostics() localaudio.Diagnostics {
	m.mu.RLock()
	ffmpeg := m.ffmpeg
	m.mu.RUnlock()
	if ffmpeg == "" {
		ffmpeg = findFFmpeg(m.store.Snapshot().FFmpeg)
	}
	return localaudio.Discover(localaudio.DiscoverOptions{
		FFmpegPath: ffmpeg,
		RuntimeDir: airplay2.RuntimeDir(),
	})
}

func (m *Manager) TestLocalAudio(ctx context.Context, alsaDevice string) error {
	m.mu.RLock()
	ffmpeg := m.ffmpeg
	m.mu.RUnlock()
	if ffmpeg == "" {
		ffmpeg = findFFmpeg(m.store.Snapshot().FFmpeg)
	}
	return localaudio.TestTone(ctx, localaudio.SinkOptions{
		ALSADevice: alsaDevice,
		FFmpegPath: ffmpeg,
		RuntimeDir: airplay2.RuntimeDir(),
		Analyzer:   m.analyzer,
		Source:     "local-test",
	})
}

func (m *Manager) UpdateLocalSpeakerDelay(did string, delayMS int) {
	peers := m.multiRoomPeers(did)
	if len(peers) == 0 {
		m.local.UpdateDelay(did, 0)
		return
	}
	hasCloudPeer := false
	for _, peer := range peers {
		if !peer.Config().IsLocal() {
			hasCloudPeer = true
			break
		}
	}
	if hasCloudPeer {
		m.local.UpdateDelay(did, delayMS)
		return
	}
	// Pure multi-USB group: only keep delay on an active direct-PCM master; followers/DLNA stay at 0 ms.
	if r := m.Lookup(dlna.UUID(did)); r != nil {
		info := r.ActivePlayback()
		if info.AirPlay && !info.Follower {
			m.local.UpdateDelay(did, delayMS)
			return
		}
	}
	m.local.UpdateDelay(did, 0)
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

// LiveAudioProcess returns the encoder settings for live AirPlay/MiPlay streams.
func (m *Manager) LiveAudioProcess() media.AudioProcess {
	return m.AudioProcess()
}

// EffectiveSpeakerBitrate resolves the MP3 encoding bitrate (kbps) for a specific
// speaker: a dedicated per-speaker bitrate always takes precedence; otherwise it
// follows the global audio bitrate.
func (m *Manager) EffectiveSpeakerBitrate(did string) int {
	s := m.store.Snapshot()
	if did != "" {
		if sp, ok := s.Speakers[did]; ok && !sp.IsLocal() && media.ValidBitrate(sp.Bitrate) && sp.Bitrate > 0 {
			return sp.Bitrate
		}
	}
	br := s.AudioBitrate
	if !media.ValidBitrate(br) || br == 0 {
		br = 192
	}
	return br
}

// multiRoomHTTPBitrates computes the primary MP3 bitrate, any extra bitrate tiers
// needed for heterogeneous multi-room members, and the expected HTTP client count.
func (m *Manager) multiRoomHTTPBitrates(targetDID string, targetIsLocal bool) (primary int, extras []int, expectedHTTP int) {
	httpDIDs := make([]string, 0, 4)
	if !targetIsLocal && targetDID != "" {
		httpDIDs = append(httpDIDs, targetDID)
	}
	for _, peer := range m.multiRoomPeers(targetDID) {
		httpDIDs = append(httpDIDs, peer.Config().DID)
	}
	expectedHTTP = len(httpDIDs)
	if expectedHTTP == 0 {
		return m.EffectiveSpeakerBitrate(targetDID), nil, 0
	}
	seen := map[int]bool{}
	unique := make([]int, 0, 4)
	for _, id := range httpDIDs {
		br := m.EffectiveSpeakerBitrate(id)
		if !seen[br] {
			seen[br] = true
			unique = append(unique, br)
		}
	}
	// Highest bitrate drives the primary ring; additional tiers encode in parallel.
	sort.Slice(unique, func(i, j int) bool { return unique[i] > unique[j] })
	primary = unique[0]
	if len(unique) > 1 {
		extras = unique[1:]
	}
	return primary, extras, expectedHTTP
}

// LiveAudioProcessFor returns a ProcessFunc bound to a specific target speaker
// (and its active multi-room peers) so primary encoding matches the top required tier.
func (m *Manager) LiveAudioProcessFor(targetDID string, targetIsLocal bool) func() media.AudioProcess {
	return func() media.AudioProcess {
		proc := m.AudioProcess()
		primary, _, _ := m.multiRoomHTTPBitrates(targetDID, targetIsLocal)
		proc.Bitrate = primary
		return proc
	}
}

// SetSpeakerBitrate configures a speaker's dedicated MP3 bitrate (0 = follow global,
// or 128/192/256/320 kbps). Local ALSA soundcards always use lossless direct PCM (0).
func (m *Manager) SetSpeakerBitrate(did string, bitrate int) (config.Speaker, error) {
	if !media.ValidBitrate(bitrate) {
		return config.Speaker{}, fmt.Errorf("不支持的码率，仅支持跟随全局或 128 / 192 / 256 / 320 kbps")
	}
	var updated config.Speaker
	err := m.store.Update(func(s *config.State) error {
		sp, ok := s.Speakers[did]
		if !ok {
			return fmt.Errorf("音箱不存在")
		}
		if sp.IsLocal() {
			sp.Bitrate = 0
		} else {
			sp.Bitrate = bitrate
		}
		s.Speakers[did] = sp
		updated = sp
		return nil
	})
	if err != nil {
		return config.Speaker{}, err
	}
	if r := m.Lookup(dlna.UUID(did)); r != nil {
		r.Update(updated)
	}
	m.RefreshAutoDelays()
	return updated, nil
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

// httpSpeakerDelayMS returns the HTTP release delay (ms) for a remote speaker.
// Local ALSA soundcards return 0 here because localaudio.PCMSink already applies
// their sample-accurate delay in PCM space (preventing double-delay).
func (m *Manager) httpSpeakerDelayMS(did string) int {
	if did == "" || config.IsLocalDID(did) {
		return 0
	}
	sp, ok := m.store.Snapshot().Speakers[did]
	if !ok || sp.IsLocal() {
		return 0
	}
	if sp.DelayMS < 0 {
		return 0
	}
	if sp.DelayMS > 3000 {
		return 3000
	}
	return sp.DelayMS
}

// SetSpeakerDelay updates any speaker's multi-room alignment offset (0–3000 ms).
func (m *Manager) SetSpeakerDelay(did string, delayMS int, autoDelay *bool) (config.Speaker, error) {
	if delayMS < 0 || delayMS > 3000 {
		return config.Speaker{}, fmt.Errorf("同步延迟补偿范围为 0–3000 ms")
	}
	var updated config.Speaker
	err := m.store.Update(func(s *config.State) error {
		sp, ok := s.Speakers[did]
		if !ok {
			return fmt.Errorf("音箱不存在")
		}
		sp.DelayMS = delayMS
		if autoDelay != nil {
			if sp.IsLocal() {
				sp.AutoDelay = *autoDelay
			} else {
				sp.AutoDelay = false
			}
		} else if !sp.IsLocal() {
			sp.AutoDelay = false
		}
		s.Speakers[did] = sp
		updated = sp
		return nil
	})
	if err != nil {
		return config.Speaker{}, err
	}
	if r := m.Lookup(dlna.UUID(did)); r != nil {
		r.Update(updated)
	}
	if updated.IsLocal() {
		if updated.AutoDelay {
			m.RefreshAutoDelays()
		} else {
			m.UpdateLocalSpeakerDelay(did, updated.DelayMS)
		}
	}
	return updated, nil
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

	// Sync active local speaker multi-room alignment delays on group membership changes.
	for did, sp := range m.store.Snapshot().Speakers {
		if sp.IsLocal() {
			if mr.Enabled && selected[did] && len(mr.Speakers) >= 2 {
				delayMS := sp.DelayMS
				if sp.AutoDelay {
					est := m.estimateLocalDelay(m.ctx, did, nil, false)
					delayMS = est.RecommendedMS
				}
				m.UpdateLocalSpeakerDelay(did, delayMS)
			} else {
				m.local.UpdateDelay(did, 0)
			}
		}
	}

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
	m.clearCalibrationSession()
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

func (m *Manager) isCalibratingSpeaker(did string) bool {
	m.calMu.Lock()
	defer m.calMu.Unlock()
	if m.calSession == nil || time.Now().After(m.calSession.expires) {
		return false
	}
	for _, id := range m.calSession.targets {
		if id == did {
			return true
		}
	}
	return false
}

// CalibrationActive reports whether a multi-room beat calibration session is currently active.
func (m *Manager) CalibrationActive() bool {
	m.calMu.Lock()
	defer m.calMu.Unlock()
	return m.calSession != nil && time.Now().Before(m.calSession.expires)
}

func (m *Manager) clearCalibrationSession() []string {
	m.calMu.Lock()
	sess := m.calSession
	m.calSession = nil
	m.calMu.Unlock()
	if sess == nil {
		return nil
	}
	if sess.timer != nil {
		sess.timer.Stop()
	}
	if sess.barrier != nil {
		sess.barrier.Close()
	}
	return sess.targets
}

func wrapPCMAsWAV(pcm []byte, sampleRate, channels int) []byte {
	dataLen := uint32(len(pcm))
	out := make([]byte, 44+len(pcm))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], 36+dataLen)
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(out[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(out[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(out[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], dataLen)
	copy(out[44:], pcm)
	return out
}

func (m *Manager) calibrationAudio(ctx context.Context) (data []byte, mime string, ext string, err error) {
	m.calMu.Lock()
	cached := m.calMP3
	m.calMu.Unlock()
	if len(cached) > 0 {
		return cached, "audio/mpeg", ".mp3", nil
	}
	pcm := media.GenerateCalibrationPCM(44100, 15)
	m.mu.RLock()
	ffmpeg := m.ffmpeg
	m.mu.RUnlock()
	if ffmpeg == "" {
		ffmpeg = findFFmpeg(m.store.Snapshot().FFmpeg)
	}
	if ffmpeg == "" {
		return wrapPCMAsWAV(pcm, 44100, 2), "audio/wav", ".wav", nil
	}
	encCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(encCtx, ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "s16le", "-ar", "44100", "-ac", "2", "-i", "pipe:0",
		"-vn", "-c:a", "libmp3lame", "-b:a", "128k", "-write_xing", "0", "-f", "mp3", "pipe:1",
	)
	cmd.Stdin = bytes.NewReader(pcm)
	var out bytes.Buffer
	cmd.Stdout = &out
	if encErr := cmd.Run(); encErr != nil || out.Len() == 0 {
		return wrapPCMAsWAV(pcm, 44100, 2), "audio/wav", ".wav", nil
	}
	mp3Bytes := out.Bytes()
	m.calMu.Lock()
	m.calMP3 = mp3Bytes
	m.calMu.Unlock()
	return mp3Bytes, "audio/mpeg", ".mp3", nil
}

// StartMultiRoomCalibration plays a synchronized 4-beat accented metronome clip across
// all selected multi-room speakers so the user can align wired / 5G / 2.4G delays by ear.
func (m *Manager) StartMultiRoomCalibration(ctx context.Context) (int, error) {
	mr := m.MultiRoom()
	if len(mr.Speakers) < 2 {
		return 0, fmt.Errorf("请至少勾选 2 台已启用音箱后再开始节拍校准")
	}
	m.mu.RLock()
	host, port := m.host, m.port
	targets := make([]*dlna.Renderer, 0, len(mr.Speakers))
	targetIDs := make([]string, 0, len(mr.Speakers))
	for _, did := range mr.Speakers {
		if r := m.renderers[did]; r != nil {
			targets = append(targets, r)
			targetIDs = append(targetIDs, did)
		}
	}
	m.mu.RUnlock()
	if host == "" || port == 0 {
		return 0, fmt.Errorf("局域网音频服务尚未启动")
	}
	if len(targets) < 2 {
		return 0, fmt.Errorf("当前可用成员音箱不足 2 台，请确认音箱已启用")
	}

	data, mime, ext, err := m.calibrationAudio(ctx)
	if err != nil {
		return 0, err
	}

	m.clearCalibrationSession()
	id := config.Random(12)
	sess := &calibrationSession{
		id:      id,
		data:    data,
		mime:    mime,
		barrier: media.NewSyncBarrier(len(targets), 1500*time.Millisecond),
		targets: targetIDs,
		expires: time.Now().Add(52 * time.Second),
	}
	sess.timer = time.AfterFunc(52*time.Second, func() {
		m.calMu.Lock()
		if m.calSession == sess {
			m.calSession = nil
		}
		m.calMu.Unlock()
		if sess.barrier != nil {
			sess.barrier.Close()
		}
	})
	m.calMu.Lock()
	m.calSession = sess
	m.calMu.Unlock()

	baseURL := fmt.Sprintf("http://%s:%d/calibration/%s%s", host, port, id, ext)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	started := 0
	for _, r := range targets {
		wg.Add(1)
		did := r.Config().DID
		streamURL := media.AppendSpeakerParam(baseURL, did, "")
		go func(pr *dlna.Renderer, url string) {
			defer wg.Done()
			if perr := pr.PlayCalibration(ctx, url); perr != nil {
				diagnostics.Event("warn", "全屋校准", "音箱启动节拍校准失败", map[string]string{"音箱": pr.Config().DisplayName(), "原因": perr.Error()})
				errMu.Lock()
				if firstErr == nil {
					firstErr = perr
				}
				errMu.Unlock()
				return
			}
			errMu.Lock()
			started++
			errMu.Unlock()
		}(r, streamURL)
	}
	wg.Wait()
	if started == 0 && firstErr != nil {
		m.clearCalibrationSession()
		return 0, firstErr
	}
	diagnostics.Event("info", "全屋校准", "已启动全屋节拍对齐校准", map[string]string{"音箱数": strconv.Itoa(started)})
	return started, nil
}

// StopMultiRoomCalibration cancels any active beat calibration session and stops its speakers.
func (m *Manager) StopMultiRoomCalibration(ctx context.Context) int {
	ids := m.clearCalibrationSession()
	if len(ids) == 0 {
		ids = m.MultiRoom().Speakers
	}
	m.mu.RLock()
	targets := make([]*dlna.Renderer, 0, len(ids))
	for _, did := range ids {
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

func (m *Manager) serveCalibration(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(405)
		return
	}
	file := r.PathValue("file")
	id := strings.TrimSuffix(strings.TrimSuffix(file, ".mp3"), ".wav")
	m.calMu.Lock()
	sess := m.calSession
	m.calMu.Unlock()
	if sess == nil || sess.id != id || time.Now().After(sess.expires) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", sess.mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(sess.data)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("transferMode.dlna.org", "Streaming")
	if r.Method == "HEAD" {
		w.WriteHeader(200)
		return
	}
	sp := r.URL.Query().Get("sp")
	if !media.IsRangeProbe(r.Header.Get("Range")) {
		key := sp
		if key == "" {
			key = r.RemoteAddr
		}
		if _, _, err := sess.barrier.Wait(r.Context(), key, nil); err != nil {
			return
		}
		if delayMS := m.httpSpeakerDelayMS(sp); delayMS > 0 {
			timer := time.NewTimer(time.Duration(delayMS) * time.Millisecond)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}
	}
	w.WriteHeader(200)
	_, _ = w.Write(sess.data)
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
	if sp.IsLocal() {
		return sp.DisplayName(), m.local.Volume(ctx, sp, volume)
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
	return m.publishFor("", false)(live)
}

func (m *Manager) publishFor(targetDID string, targetIsLocal bool) func(*media.Live) (string, func()) {
	return func(live *media.Live) (string, func()) {
		if targetDID != "" {
			if peers := m.multiRoomPeers(targetDID); len(peers) > 0 {
				primary, extraBitrates, expectedHTTP := m.multiRoomHTTPBitrates(targetDID, targetIsLocal)
				var barrier *media.SyncBarrier
				if expectedHTTP >= 2 {
					barrier = media.NewSyncBarrier(expectedHTTP, 1200*time.Millisecond)
				}
				// Multi-room mode: time-matched 1.5s anti-jitter start window per bitrate tier,
				// shared SyncBarrier across all tiers, and per-speaker release DelayMS.
				live.SetSharedSync(barrier, media.BitrateWindowBytes(primary, 1500), m.httpSpeakerDelayMS)
				if len(extraBitrates) > 0 {
					extras := make([]media.BitrateTier, 0, len(extraBitrates))
					for _, br := range extraBitrates {
						tierLive := media.NewLive(2<<20, "audio/mpeg")
						tierLive.SetSharedSync(barrier, media.BitrateWindowBytes(br, 1500), m.httpSpeakerDelayMS)
						tierLive.SetOnConnect(func(tel media.LiveTelemetry) {
							m.onLiveStreamTelemetry(tel)
						})
						extras = append(extras, media.BitrateTier{Bitrate: br, Live: tierLive})
					}
					live.SetBitrateTiers(primary, extras, m.EffectiveSpeakerBitrate)
					diagnostics.Event("info", "全屋播放", "已启用多档位按需分流编码", map[string]string{
						"主档位": fmt.Sprintf("%dk", primary),
						"附加档位": fmt.Sprint(extraBitrates),
					})
				}
			}
		}
		id := config.Random(24)
		live.SetOnConnect(func(tel media.LiveTelemetry) {
			m.onLiveStreamTelemetry(tel)
		})
		m.mu.Lock()
		m.live[id] = live
		base := fmt.Sprintf("http://%s:%d", m.host, m.port)
		m.mu.Unlock()
		return base + "/live/" + id, func() { m.mu.Lock(); delete(m.live, id); m.mu.Unlock() }
	}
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
		m.proxy.DelayLookup = m.httpSpeakerDelayMS
		m.mu.Unlock()
		mux := http.NewServeMux()
		diagnostics.Event("info", "DLNA", "投送服务已启动", map[string]string{"地址": host, "端口": fmt.Sprint(state.DLNAPort)})
		mux.Handle("/media/", m.proxy)
		mux.Handle("/alarm-audio/", m.alarms)
		mux.HandleFunc("/calibration/{file}", m.serveCalibration)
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
		sp := state.Speakers[target]
		key = target + "\x00" + sp.DisplayName() + "\x00" + sp.AudioDevice + "\x00" + ffmpeg + fmt.Sprintf("\x00%d", state.AirPlay2Port)
	}
	if m.ap2 != nil && (key != m.ap2Key || !m.ap2.Alive()) {
		m.ap2.Close()
		m.ap2 = nil
	}
	mpTarget := miPlayTarget(state)
	mpKey := ""
	if state.MiPlayEnabled && mpTarget != "" {
		sp := state.Speakers[mpTarget]
		mpKey = mpTarget + "\x00" + state.MiPlayName + "\x00" + state.MiPlayDeviceType + "\x00" + sp.AudioDevice + "\x00" + ffmpeg + fmt.Sprintf("\x00%d", state.MiPlayPort)
	}
	if m.mp != nil && (mpKey != m.mpKey || !m.mp.Alive()) {
		m.mp.Close()
		m.mp = nil
	}
	// Protocol registration may take seconds; API writes return before this worker.
	for did, r := range m.renderers {
		sp, exists := state.Speakers[did]
		eligible := exists && sp.Enabled && (sp.IsLocal() || state.Xiaomi.UserID != "")
		if !eligible {
			if a := m.air[did]; a != nil {
				a.Close()
				delete(m.air, did)
			}
			r.Close()
			if exists && sp.IsLocal() || config.IsLocalDID(did) {
				m.local.Stop(did)
			}
			m.mu.Lock()
			delete(m.renderers, did)
			m.mu.Unlock()
		}
	}
	for did, sp := range state.Speakers {
		if !sp.Enabled || (!sp.IsLocal() && state.Xiaomi.UserID == "") {
			continue
		}
		r := m.Lookup(dlna.UUID(did))
		if r == nil {
			var ctrl dlna.Controller = m.client
			if sp.IsLocal() {
				ctrl = m.local
			}
			r = dlna.NewRenderer(m.ctx, sp, ctrl, m.proxy, state.DefaultVolume)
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
		if state.AirPlay && (ffmpeg != "" || sp.IsLocal()) && did != target {
			if a := m.air[did]; a != nil {
				if err = a.Rename(sp.DisplayName()); err != nil {
					nameError = err.Error()
				}
			} else {
				a, e := airplay.Start(m.ctx, host, sp.DisplayName(), did, ffmpeg, r, m.publishFor(did, sp.IsLocal()), !m.noDiscovery)
				if e != nil {
					nameError = e.Error()
				} else {
					a.SetAudioHooks(m.LiveAudioProcessFor(did, sp.IsLocal()), m.analyzer)
					if sp.IsLocal() {
						localDID := did
						a.SetDirectPCM(m.directPCMOpener(localDID), func() bool { return len(m.multiRoomPeers(localDID)) > 0 })
					}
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
		targetDID := target
		targetIsLocal := state.Speakers[target].IsLocal()
		ap2Opts := airplay2.Options{
			Host:             host,
			Port:             state.AirPlay2Port,
			Name:             state.Speakers[target].DisplayName(),
			Directory:        filepath.Join(m.store.Directory(), "airplay2"),
			Runtime:          airplay2.RuntimeDir(),
			FFmpeg:           ffmpeg,
			Target:           m.Lookup(dlna.UUID(target)),
			Publish:          m.publishFor(targetDID, targetIsLocal),
			Process:          m.LiveAudioProcessFor(targetDID, targetIsLocal),
			Analyzer:         m.analyzer,
			SpeakerDID:       target,
			HasMultiRoomPeer: func() bool { return len(m.multiRoomPeers(targetDID)) > 0 },
		}
		if targetIsLocal {
			ap2Opts.DirectPCM = m.directPCMOpener(targetDID)
		}
		m.ap2, err = airplay2.Start(m.ctx, ap2Opts)
		if err != nil {
			ap2Error = err.Error()
		} else {
			m.ap2Key = key
		}
	}
	if state.AirPlay && state.AirPlay2 && target == "" {
		ap2Error = "请先启用一台音箱或 USB 声卡"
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
	mpError := ""
	if state.MiPlayEnabled && mpTarget != "" && m.mp == nil {
		targetDID := mpTarget
		targetIsLocal := state.Speakers[mpTarget].IsLocal()
		mpOpts := miplay.Options{
			Host:             host,
			Port:             state.MiPlayPort,
			Name:             state.MiPlayName,
			DeviceType:       miplay.ParseDeviceType(state.MiPlayDeviceType),
			Directory:        filepath.Join(m.store.Directory(), "miplay"),
			FFmpeg:           ffmpeg,
			InitialVolume:    state.DefaultVolume,
			NoDiscovery:      m.noDiscovery,
			SpeakerDID:       mpTarget,
			Target:           m.Lookup(dlna.UUID(mpTarget)),
			Publish:          m.publishFor(targetDID, targetIsLocal),
			Process:          m.LiveAudioProcessFor(targetDID, targetIsLocal),
			Analyzer:         m.analyzer,
			HasMultiRoomPeer: func() bool { return len(m.multiRoomPeers(targetDID)) > 0 },
		}
		if targetIsLocal {
			mpOpts.DirectPCM = func(ctx context.Context, sampleRate, channels int, source string) (func([]byte) error, func(), error) {
				return m.directPCMOpener(targetDID)(ctx, sampleRate, channels, source)
			}
		}
		m.mp, err = miplay.Start(m.ctx, mpOpts)
		if err != nil {
			mpError = err.Error()
		} else {
			m.mpKey = mpKey
		}
	}
	if state.MiPlayEnabled && mpTarget == "" {
		mpError = "请先启用一台 USB 声卡或小爱音箱作为小米妙播输出目标"
	}
	m.mu.Lock()
	prevMPError, prevMPRunning := m.mpError, m.mpRunning
	m.mpError, m.mpRunning = mpError, m.mp != nil && m.mp.Alive()
	m.mpStatus = m.mp
	m.mu.Unlock()
	if mpError != "" && prevMPError != mpError {
		level := "error"
		if mpTarget == "" {
			level = "warn"
		}
		diagnostics.Event(level, "小米妙播", "接收组件未就绪", map[string]string{"原因": mpError})
	} else if m.mp != nil && !prevMPRunning {
		diagnostics.Event("info", "小米妙播", "接收服务已就绪", map[string]string{"名称": state.MiPlayName, "端口": fmt.Sprint(state.MiPlayPort), "目标": state.Speakers[mpTarget].DisplayName()})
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
			s = dlna.Snapshot{DID: did, Name: sp.Name, DLNAName: sp.DisplayName(), Hardware: sp.Hardware, Type: sp.Type, AudioDevice: sp.AudioDevice, AudioBus: sp.AudioBus, DelayMS: sp.DelayMS, AutoDelay: sp.AutoDelay, Bitrate: sp.Bitrate, Enabled: sp.Enabled, Compatibility: sp.Compatibility, State: "STOPPED", UDN: dlna.UUID(did)}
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
	if m.mp != nil {
		m.mp.Close()
		m.mp = nil
	}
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
	m.local.CloseAll()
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
	m.mpStatus = nil
	m.mpRunning = false
	m.mu.Unlock()
}
func speakerEligible(s config.State, sp config.Speaker) bool {
	return sp.Enabled && (sp.IsLocal() || s.Xiaomi.UserID != "")
}
func airPlay2Target(s config.State) string {
	if !s.AirPlay || !s.AirPlay2 {
		return ""
	}
	if s.AirPlay2Target != "" {
		if sp, ok := s.Speakers[s.AirPlay2Target]; ok && speakerEligible(s, sp) {
			return s.AirPlay2Target
		}
		return ""
	}
	ids := []string{}
	for did, sp := range s.Speakers {
		if speakerEligible(s, sp) {
			ids = append(ids, did)
		}
	}
	sort.Strings(ids)
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}
func miPlayTarget(s config.State) string {
	if !s.MiPlayEnabled {
		return ""
	}
	if s.MiPlayTarget != "" {
		if sp, ok := s.Speakers[s.MiPlayTarget]; ok && speakerEligible(s, sp) {
			return s.MiPlayTarget
		}
		return ""
	}
	localIDs := []string{}
	cloudIDs := []string{}
	for did, sp := range s.Speakers {
		if !speakerEligible(s, sp) {
			continue
		}
		if sp.IsLocal() {
			localIDs = append(localIDs, did)
		} else {
			cloudIDs = append(cloudIDs, did)
		}
	}
	sort.Strings(localIDs)
	if len(localIDs) > 0 {
		return localIDs[0]
	}
	sort.Strings(cloudIDs)
	if len(cloudIDs) > 0 {
		return cloudIDs[0]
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
func (m *Manager) MiPlayInfo() (running bool, active bool, errMsg string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.mpStatus != nil {
		return m.mpStatus.Alive(), m.mpStatus.Active(), m.mpStatus.Error()
	}
	return m.mpRunning, false, m.mpError
}
func (m *Manager) Close() {
	m.clearCalibrationSession()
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
