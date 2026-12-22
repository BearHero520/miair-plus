package media

import (
	"context"
	"encoding/binary"
	"math"
	"net/url"
	"strings"
	"sync"
	"time"
)

// SyncBarrier holds the initial HTTP stream connections of a multi-room group
// until all expected speakers have connected (or a short timeout elapses after
// the first speaker arrives), then releases everyone simultaneously with a
// shared byte anchor.
type SyncBarrier struct {
	mu        sync.Mutex
	expected  int
	timeout   time.Duration
	seen      map[string]bool
	released  bool
	releaseCh chan struct{}
	anchor    int64
	anchorFn  func() int64
	timer     *time.Timer
}

// NewSyncBarrier constructs a multi-room start barrier. If expected < 2,
// the barrier starts already released so solo streams have zero overhead.
func NewSyncBarrier(expected int, timeout time.Duration) *SyncBarrier {
	if timeout <= 0 {
		timeout = 1200 * time.Millisecond
	}
	b := &SyncBarrier{
		expected:  expected,
		timeout:   timeout,
		seen:      map[string]bool{},
		releaseCh: make(chan struct{}),
	}
	if expected < 2 {
		b.released = true
		close(b.releaseCh)
	}
	return b
}

func (b *SyncBarrier) releaseLocked() {
	if b.released {
		return
	}
	b.released = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.anchorFn != nil {
		b.anchor = b.anchorFn()
	}
	close(b.releaseCh)
}

// Close releases any waiting connections immediately (e.g. when the stream shuts down).
func (b *SyncBarrier) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.releaseLocked()
	b.mu.Unlock()
}

// Wait registers speakerKey at the barrier and blocks until all expected speakers
// arrive, the barrier timeout expires, or ctx is cancelled.
// It returns (anchor, synced, err): synced is true for speakers that participated
// in the coordinated start, false for late joiners or reconnects after release.
func (b *SyncBarrier) Wait(ctx context.Context, speakerKey string, computeAnchor func() int64) (int64, bool, error) {
	if b == nil {
		return 0, false, nil
	}
	b.mu.Lock()
	if b.released {
		b.mu.Unlock()
		return 0, false, nil
	}
	if computeAnchor != nil && b.anchorFn == nil {
		b.anchorFn = computeAnchor
	}
	if speakerKey == "" {
		speakerKey = "anon"
	}
	if !b.seen[speakerKey] {
		b.seen[speakerKey] = true
		if len(b.seen) == 1 {
			// Start the coordination timeout once the fastest speaker connects so
			// upstream cloud RPC latency does not eat into the barrier window.
			b.timer = time.AfterFunc(b.timeout, func() {
				b.mu.Lock()
				b.releaseLocked()
				b.mu.Unlock()
			})
		}
		if len(b.seen) >= b.expected {
			b.releaseLocked()
		}
	}
	ch := b.releaseCh
	b.mu.Unlock()

	select {
	case <-ch:
		b.mu.Lock()
		anchor := b.anchor
		b.mu.Unlock()
		return anchor, true, nil
	case <-ctx.Done():
		return 0, false, ctx.Err()
	}
}

// AppendSpeakerParam attaches speaker identity (sp) and optional DLNA sync group
// identifier (sync) as query parameters while preserving any existing query.
func AppendSpeakerParam(rawURL, speakerDID, syncID string) string {
	if rawURL == "" || (speakerDID == "" && syncID == "") {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	if speakerDID != "" {
		q.Set("sp", speakerDID)
	}
	if syncID != "" {
		q.Set("sync", syncID)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// FindMP3FrameSync scans forward from start within the ring buffer [oldest, end)
// up to 2048 bytes to locate a clean MPEG audio frame header (0xFF 0xE0+) so all
// multi-room speakers begin decoding on the exact same audio frame boundary.
func FindMP3FrameSync(ring []byte, oldest, start, end int64) int64 {
	if len(ring) == 0 || end-start < 4 {
		return start
	}
	if start < oldest {
		start = oldest
	}
	limit := start + 2048
	if limit > end-2 {
		limit = end - 2
	}
	n := int64(len(ring))
	for pos := start; pos < limit; pos++ {
		b0 := ring[pos%n]
		if b0 != 0xFF {
			continue
		}
		b1 := ring[(pos+1)%n]
		// Valid MPEG frame sync: 11 sync bits (0xE0), version != 01 (reserved), layer != 00 (reserved).
		if (b1&0xE0) == 0xE0 && (b1&0x18) != 0x08 && (b1&0x06) != 0x00 {
			return pos
		}
	}
	return start
}

// IsRangeProbe reports whether an HTTP Range header represents a tiny probe
// (such as bytes=0-1 or bytes=0-1023) that should not consume a sync barrier slot.
func IsRangeProbe(rangeHeader string) bool {
	h := strings.TrimSpace(rangeHeader)
	if h == "" {
		return false
	}
	if !strings.HasPrefix(h, "bytes=") {
		return true
	}
	spec := strings.TrimPrefix(h, "bytes=")
	if strings.Contains(spec, ",") {
		return true
	}
	startStr, endStr, ok := strings.Cut(spec, "-")
	if !ok {
		return true
	}
	// Open-ended bytes=0- is a normal full-track playback request.
	if startStr == "0" && endStr == "" {
		return false
	}
	return true
}

// GenerateCalibrationPCM synthesizes a crisp 4-beat accented metronome clip in
// 44.1 kHz stereo S16LE PCM for multi-room delay alignment.
// Each bar has 4 beats spaced 800 ms apart (3.2 s per bar, exceeding the 3000 ms
// max delay slider to prevent beat-aliasing). Beat 1 is a sharp 1320 Hz ping;
// beats 2-4 are tight 780 Hz woodblock clicks (~28 ms) so even 30-50 ms of echo
// between rooms stands out clearly.
func GenerateCalibrationPCM(sampleRate, bars int) []byte {
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	if bars <= 0 {
		bars = 15 // 15 bars * 3.2s = 48 seconds
	}
	const (
		beatsPerBar = 4
		beatSec     = 0.80
	)
	totalSec := float64(bars*beatsPerBar) * beatSec
	totalFrames := int(math.Round(totalSec * float64(sampleRate)))
	buf := make([]byte, totalFrames*4)

	totalBeats := bars * beatsPerBar
	for b := 0; b < totalBeats; b++ {
		accent := (b % beatsPerBar) == 0
		f1 := 780.0
		f2 := 1560.0
		clickDur := 0.028
		decay := 95.0
		amp := 0.42
		if accent {
			f1 = 1320.0
			f2 = 2640.0
			clickDur = 0.038
			decay = 72.0
			amp = 0.54
		}
		startFrame := int(math.Round(float64(b) * beatSec * float64(sampleRate)))
		clickFrames := int(math.Round(clickDur * float64(sampleRate)))
		attackFrames := int(math.Round(0.0018 * float64(sampleRate)))
		if attackFrames < 1 {
			attackFrames = 1
		}
		for i := 0; i < clickFrames; i++ {
			idx := startFrame + i
			if idx >= totalFrames {
				break
			}
			t := float64(i) / float64(sampleRate)
			env := math.Exp(-decay * t)
			if i < attackFrames {
				env *= float64(i) / float64(attackFrames)
			}
			// Crisp percussive woodblock timbre: fundamental + 2nd harmonic + brief transient click.
			sig := 0.72*math.Sin(2*math.Pi*f1*t) + 0.28*math.Sin(2*math.Pi*f2*t)
			if i < attackFrames*2 {
				sig += 0.20 * math.Sin(2*math.Pi*3600*t)
			}
			val := int16(math.Max(-32767, math.Min(32767, sig*env*amp*32767.0)))
			off := idx * 4
			binary.LittleEndian.PutUint16(buf[off:off+2], uint16(val))
			binary.LittleEndian.PutUint16(buf[off+2:off+4], uint16(val))
		}
	}
	return buf
}
