// Package media provides a signed, bounded streaming proxy. Audio is never
// buffered as an entire file in RAM; HTTP ranges are forwarded unchanged.
package media

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BearHero520/miair-plus/internal/diagnostics"
)

type Entry struct {
	URL     string
	Expires time.Time
}
type syncEntry struct {
	barrier *SyncBarrier
	expires time.Time
}

type Proxy struct {
	mu          sync.Mutex
	entries     map[string]Entry
	barriers    map[string]syncEntry
	secret      []byte
	Base        string
	Client      *http.Client
	slots       chan struct{}
	DelayLookup func(did string) int
}

func NewProxy(base, secret string) *Proxy {
	transport := &http.Transport{DialContext: safeDial, ResponseHeaderTimeout: 15 * time.Second, IdleConnTimeout: 60 * time.Second, MaxIdleConns: 32, MaxIdleConnsPerHost: 8, DisableCompression: true}
	return &Proxy{entries: map[string]Entry{}, barriers: map[string]syncEntry{}, secret: []byte(secret), Base: base, Client: &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		return ValidateURL(r.URL.String())
	}}, slots: make(chan struct{}, 16)}
}

// RegisterSync creates a bounded multi-room SyncBarrier for a DLNA playback group.
func (p *Proxy) RegisterSync(syncID string, expected int, timeout time.Duration) {
	if syncID == "" || expected < 2 {
		return
	}
	now := time.Now()
	p.mu.Lock()
	for k, v := range p.barriers {
		if v.expires.Before(now) {
			v.barrier.Close()
			delete(p.barriers, k)
		}
	}
	p.barriers[syncID] = syncEntry{
		barrier: NewSyncBarrier(expected, timeout),
		expires: now.Add(2 * time.Minute),
	}
	p.mu.Unlock()
}

func (p *Proxy) lookupBarrier(syncID string) *SyncBarrier {
	if syncID == "" {
		return nil
	}
	p.mu.Lock()
	se, ok := p.barriers[syncID]
	p.mu.Unlock()
	if !ok || time.Now().After(se.expires) {
		return nil
	}
	return se.barrier
}
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return errors.New("需要 HTTP/HTTPS 音频地址")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && (ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast()) {
		return errors.New("不接受本机或链路本地音频地址")
	}
	return nil
}
func (p *Proxy) URL(raw string) (string, error) {
	if err := ValidateURL(raw); err != nil {
		return "", err
	}
	h := hmac.New(sha256.New, p.secret)
	h.Write([]byte(raw))
	id := hex.EncodeToString(h.Sum(nil))[:40]
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for k, e := range p.entries {
		if e.Expires.Before(now) {
			delete(p.entries, k)
		}
	}
	if len(p.entries) >= 256 {
		if _, ok := p.entries[id]; !ok {
			return "", errors.New("音频代理队列已满，请稍后重试")
		}
	}
	p.entries[id] = Entry{URL: raw, Expires: now.Add(24 * time.Hour)}
	return p.Base + "/media/" + id, nil
}
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(405)
		return
	}
	p.mu.Lock()
	e, ok := p.entries[strings.TrimPrefix(r.URL.Path, "/media/")]
	p.mu.Unlock()
	if !ok || time.Now().After(e.Expires) {
		http.Error(w, "expired audio URL", 404)
		return
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		http.Error(w, "too many streams", 503)
		return
	}
	// Total request lifetime is bounded but allows long music/podcast playback.
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Hour)
	defer cancel()
	var resp *http.Response
	method := r.Method
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, method, e.URL, nil)
		req.Header.Set("User-Agent", "MiAirPlus/2.0")
		for _, k := range []string{"Range", "If-Range"} {
			if v := r.Header.Get(k); v != "" {
				req.Header.Set(k, v)
			}
		}
		resp, err = p.Client.Do(req)
		if err == nil && method == "HEAD" && (resp.StatusCode == 405 || resp.StatusCode == 501) {
			resp.Body.Close()
			method = "GET"
			continue
		}
		if err == nil && resp.StatusCode < 500 {
			break
		}
		if resp != nil {
			resp.Body.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	if err != nil {
		http.Error(w, "audio source unavailable", 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 && resp.StatusCode != 416 {
		http.Error(w, "audio source rejected request", resp.StatusCode)
		return
	}
	// Coordinate multi-room DLNA speakers AFTER the upstream CDN handshake completes
	// so all members begin receiving byte 0 simultaneously (plus optional per-speaker offset).
	if r.Method == "GET" && !IsRangeProbe(r.Header.Get("Range")) {
		syncID := r.URL.Query().Get("sync")
		sp := r.URL.Query().Get("sp")
		if b := p.lookupBarrier(syncID); b != nil {
			key := sp
			if key == "" {
				key = r.RemoteAddr
			}
			if _, _, err := b.Wait(ctx, key, nil); err != nil {
				return
			}
		}
		if p.DelayLookup != nil && sp != "" && syncID != "" {
			if delayMS := p.DelayLookup(sp); delayMS > 0 {
				if delayMS > 3000 {
					delayMS = 3000
				}
				timer := time.NewTimer(time.Duration(delayMS) * time.Millisecond)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
		}
	}
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("transferMode.dlna.org", "Streaming")
	w.Header().Set("contentFeatures.dlna.org", "DLNA.ORG_OP=01;DLNA.ORG_CI=0;DLNA.ORG_FLAGS=01700000000000000000000000000000")
	w.WriteHeader(resp.StatusCode)
	if r.Method == "HEAD" {
		return
	}
	_, _ = io.CopyBuffer(w, resp.Body, make([]byte, 32*1024))
}

// LiveTelemetry captures real-time HTTP delivery lag observed when remote
// speakers (e.g. Xiaomi MiNA players) attach to the live MP3 ring.
type LiveTelemetry struct {
	Clients         int
	StartLagBytes   int64
	FirstFlushDelay time.Duration
	LastConnectAt   time.Time
}

// BitrateTier pairs an MP3 bitrate (kbps) with its dedicated Live ring buffer
// for heterogeneous multi-room streaming (e.g. 320k for 5G speakers + 128k for 2.4G).
type BitrateTier struct {
	Bitrate int
	Live    *Live
}

// BitrateWindowBytes converts a target pre-buffer duration (ms) at bitrateKbps
// into bytes so multiple bitrate tiers rewind to the exact same musical timestamp.
func BitrateWindowBytes(bitrateKbps, targetMS int) int64 {
	if bitrateKbps <= 0 {
		bitrateKbps = 192
	}
	if targetMS <= 0 {
		targetMS = 1500
	}
	b := int64(bitrateKbps) * 1000 / 8 * int64(targetMS) / 1000
	if b < 16384 {
		b = 16384
	}
	return b
}

// Live is a fixed-size ring. Slow consumers are disconnected instead of growing
// memory or blocking the audio decoder. Absolute offsets survive wraparound.
type Live struct {
	mu           sync.Mutex
	data         []byte
	end          int64
	changed      chan struct{}
	closed       bool
	mime         string
	clients      int
	startLag     int64
	firstRTT     time.Duration
	lastConn     time.Time
	onConnect    func(LiveTelemetry)
	startWindow  int64
	barrier      *SyncBarrier
	delayFn      func(did string) int
	anchorLocked bool
	sharedAnchor int64
	tiers        map[int]*Live
	extraTiers   []BitrateTier
	tierSelect   func(did string) int
}

func NewLive(bytes int, mime string) *Live {
	if bytes < 65536 {
		bytes = 65536
	}
	return &Live{data: make([]byte, bytes), changed: make(chan struct{}), mime: mime, startWindow: 16384}
}

// SetSyncOptions configures multi-room start coordination, initial pre-buffer
// window, and per-speaker release offset (ms) on this live stream.
func (l *Live) SetSyncOptions(expected int, startWindow int64, barrierTimeout time.Duration, delayFn func(did string) int) {
	var b *SyncBarrier
	if expected >= 2 {
		b = NewSyncBarrier(expected, barrierTimeout)
	}
	l.SetSharedSync(b, startWindow, delayFn)
}

// SetSharedSync attaches a (possibly shared across multiple bitrate tiers)
// SyncBarrier, time-matched startWindow, and per-speaker release offset lookup.
func (l *Live) SetSharedSync(barrier *SyncBarrier, startWindow int64, delayFn func(did string) int) {
	l.mu.Lock()
	if startWindow >= 4096 {
		l.startWindow = startWindow
	}
	l.barrier = barrier
	l.delayFn = delayFn
	l.anchorLocked = false
	l.sharedAnchor = 0
	l.mu.Unlock()
}

// SetBitrateTiers registers secondary bitrate Live rings routed automatically by ?sp=<did>.
func (l *Live) SetBitrateTiers(primaryBitrate int, extras []BitrateTier, selectBitrate func(did string) int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(extras) == 0 || selectBitrate == nil {
		l.tiers = nil
		l.extraTiers = nil
		l.tierSelect = nil
		return
	}
	tiers := map[int]*Live{primaryBitrate: l}
	extraCopy := make([]BitrateTier, 0, len(extras))
	for _, t := range extras {
		if t.Live == nil || t.Live == l || t.Bitrate <= 0 {
			continue
		}
		tiers[t.Bitrate] = t.Live
		extraCopy = append(extraCopy, t)
	}
	l.tiers = tiers
	l.extraTiers = extraCopy
	l.tierSelect = selectBitrate
}

// ExtraTiers returns secondary bitrate rings attached to this primary Live stream.
func (l *Live) ExtraTiers() []BitrateTier {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.extraTiers) == 0 {
		return nil
	}
	out := make([]BitrateTier, len(l.extraTiers))
	copy(out, l.extraTiers)
	return out
}

func (l *Live) SetOnConnect(fn func(LiveTelemetry)) {
	l.mu.Lock()
	l.onConnect = fn
	l.mu.Unlock()
}

func (l *Live) Telemetry() LiveTelemetry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return LiveTelemetry{
		Clients:         l.clients,
		StartLagBytes:   l.startLag,
		FirstFlushDelay: l.firstRTT,
		LastConnectAt:   l.lastConn,
	}
}
func (l *Live) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return 0, io.ErrClosedPipe
	}
	n := len(p)
	start := 0
	if n > len(l.data) {
		start = n - len(l.data)
	}
	for i := start; i < n; i++ {
		l.data[(l.end+int64(i))%int64(len(l.data))] = p[i]
	}
	l.end += int64(n)
	close(l.changed)
	l.changed = make(chan struct{})
	return n, nil
}
func (l *Live) Close() {
	l.mu.Lock()
	b := l.barrier
	extras := append([]BitrateTier(nil), l.extraTiers...)
	if !l.closed {
		l.closed = true
		close(l.changed)
	}
	l.mu.Unlock()
	if b != nil {
		b.Close()
	}
	for _, t := range extras {
		if t.Live != nil {
			t.Live.Close()
		}
	}
}
func (l *Live) Size() int64 { l.mu.Lock(); defer l.mu.Unlock(); return l.end }
func (l *Live) lockReleaseAnchorLocked(startWindow int64) int64 {
	if l.anchorLocked {
		return l.sharedAnchor
	}
	oldest := l.end - int64(len(l.data))
	if oldest < 0 {
		oldest = 0
	}
	raw := oldest
	if l.end > startWindow {
		raw = l.end - startWindow
		if raw < oldest {
			raw = oldest
		}
	}
	l.sharedAnchor = FindMP3FrameSync(l.data, oldest, raw, l.end)
	l.anchorLocked = true
	return l.sharedAnchor
}

func (l *Live) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(405)
		return
	}
	// Route speaker to its dedicated bitrate tier ring when multi-bitrate streaming is active.
	l.mu.Lock()
	tierSelect := l.tierSelect
	tiers := l.tiers
	l.mu.Unlock()
	if tierSelect != nil && len(tiers) > 0 {
		if sp := r.URL.Query().Get("sp"); sp != "" {
			if target := tiers[tierSelect(sp)]; target != nil && target != l {
				target.ServeHTTP(w, r)
				return
			}
		}
	}
	w.Header().Set("Content-Type", l.mime)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("transferMode.dlna.org", "Streaming")
	if r.Method == "HEAD" {
		w.WriteHeader(200)
		return
	}
	l.mu.Lock()
	startWindow := l.startWindow
	if startWindow <= 0 {
		startWindow = 16384
	}
	barrier := l.barrier
	delayFn := l.delayFn
	l.clients++
	l.mu.Unlock()
	sp := r.URL.Query().Get("sp")
	diagnostics.Event("info", "音频流", "播放器开始拉取实时音频", map[string]string{"客户端": r.RemoteAddr, "音箱": sp, "Range": r.Header.Get("Range")})
	var sent int64
	defer func() {
		l.mu.Lock()
		if l.clients > 0 {
			l.clients--
		}
		l.mu.Unlock()
		diagnostics.Event("info", "音频流", "播放器结束拉取实时音频", map[string]string{"客户端": r.RemoteAddr, "已发送字节": strconv.FormatInt(sent, 10)})
	}()

	// Multi-room Sync Barrier: hold initial HTTP pullers briefly so all members
	// (across one or multiple bitrate tiers) release simultaneously and lock onto
	// this tier's time-matched MP3 frame anchor before streaming begins.
	anchorCursor := int64(0)
	hasAnchor := false
	if barrier != nil && !IsRangeProbe(r.Header.Get("Range")) {
		key := sp
		if key == "" {
			key = r.RemoteAddr
		}
		_, synced, err := barrier.Wait(r.Context(), key, nil)
		if err != nil {
			return
		}
		if synced {
			l.mu.Lock()
			anchorCursor = l.lockReleaseAnchorLocked(startWindow)
			l.mu.Unlock()
			hasAnchor = true
		}
	}

	// Optional per-speaker release offset (ms): holds faster 5G/low-buffer speakers
	// after the shared anchor is locked so they emit the exact same frame later.
	if delayFn != nil && sp != "" && !IsRangeProbe(r.Header.Get("Range")) {
		if delayMS := delayFn(sp); delayMS > 0 {
			if delayMS > 3000 {
				delayMS = 3000
			}
			// If this speaker joined after barrier release, freeze its anchor BEFORE
			// sleeping so the delay shifts playback cleanly relative to now.
			if !hasAnchor {
				l.mu.Lock()
				oldest := l.end - int64(len(l.data))
				if oldest < 0 {
					oldest = 0
				}
				raw := oldest
				if l.end > startWindow {
					raw = l.end - startWindow
					if raw < oldest {
						raw = oldest
					}
				}
				anchorCursor = FindMP3FrameSync(l.data, oldest, raw, l.end)
				hasAnchor = true
				l.mu.Unlock()
			}
			timer := time.NewTimer(time.Duration(delayMS) * time.Millisecond)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}
	}

	cursor := int64(0)
	started := false
	firstFlushed := false
	var firstWriteAt time.Time
	var initialLagBytes int64
	// A live stream has no fixed length or seekable representation. Ignore
	// Range (including bounded probe requests) and send the full stream as 200.
	// Rejecting probes with 416 can make a renderer abandon playback entirely.
	rc := http.NewResponseController(w)
	w.WriteHeader(200)
	for {
		l.mu.Lock()
		oldest := l.end - int64(len(l.data))
		if oldest < 0 {
			oldest = 0
		}
		if !started {
			started = true
			if hasAnchor && anchorCursor >= oldest && anchorCursor <= l.end {
				cursor = anchorCursor
			} else if l.end > startWindow {
				raw := l.end - startWindow
				if raw < oldest {
					raw = oldest
				}
				cursor = FindMP3FrameSync(l.data, oldest, raw, l.end)
			} else {
				cursor = oldest
			}
			initialLagBytes = l.end - cursor
			firstWriteAt = time.Now()
		}
		if cursor < oldest {
			l.mu.Unlock()
			return
		}
		count := l.end - cursor
		if count > 32768 {
			count = 32768
		}
		chunk := make([]byte, int(count))
		for i := range chunk {
			chunk[i] = l.data[(cursor+int64(i))%int64(len(l.data))]
		}
		cursor += count
		changed, closed := l.changed, l.closed
		l.mu.Unlock()
		if len(chunk) > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			n, err := w.Write(chunk)
			sent += int64(n)
			if err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			if !firstFlushed {
				firstFlushed = true
				rtt := time.Since(firstWriteAt)
				l.mu.Lock()
				l.startLag = initialLagBytes
				l.firstRTT = rtt
				l.lastConn = time.Now()
				snap := LiveTelemetry{
					Clients:         l.clients,
					StartLagBytes:   l.startLag,
					FirstFlushDelay: l.firstRTT,
					LastConnectAt:   l.lastConn,
				}
				cb := l.onConnect
				l.mu.Unlock()
				if cb != nil {
					go cb(snap)
				}
			}
			continue
		}
		if closed {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-time.After(30 * time.Second):
			return
		}
	}
}
func FormatTime(seconds float64) string {
	n := int(seconds)
	if n < 0 {
		n = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d", n/3600, n/60%60, n%60)
}
func ParseTime(s string) (float64, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, errors.New("invalid time")
	}
	h, e1 := strconv.Atoi(parts[0])
	m, e2 := strconv.Atoi(parts[1])
	sec, e3 := strconv.ParseFloat(parts[2], 64)
	if e1 != nil || e2 != nil || e3 != nil || h < 0 || m < 0 || m > 59 || sec < 0 || sec >= 60 {
		return 0, errors.New("invalid time")
	}
	return float64(h*3600+m*60) + sec, nil
}

func safeDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	for _, ip := range ips {
		if ip.IP.IsLoopback() || ip.IP.IsUnspecified() || ip.IP.IsLinkLocalUnicast() || ip.IP.IsMulticast() {
			return nil, errors.New("audio source resolves to a prohibited address")
		}
	}
	for _, ip := range ips {
		conn, e := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if e == nil {
			return conn, nil
		}
		err = e
	}
	if err == nil {
		err = errors.New("audio host has no addresses")
	}
	return nil, err
}
