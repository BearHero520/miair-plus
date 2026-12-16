package media

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestFFmpegFilterChain(t *testing.T) {
	if got := FFmpegFilterChain(AudioProcess{}); got != "" {
		t.Fatalf("expected empty filter for default flat preset, got %q", got)
	}
	if got := FFmpegFilterChain(AudioProcess{EQPreset: "bass"}); got == "" {
		t.Fatal("expected bass EQ filter chain")
	}
	if got := FFmpegFilterChain(AudioProcess{EQPreset: "vocal", Loudness: true}); got == "" || len(got) < 20 {
		t.Fatalf("expected combined vocal + loudness filter, got %q", got)
	}
	if got := FFmpegFilterChain(AudioProcess{EQPreset: "invalid;rm -rf /"}); got != "" {
		t.Fatalf("unexpected filter for invalid preset: %q", got)
	}
}

func TestAnalyzerPCM16BE(t *testing.T) {
	a := NewAnalyzer()
	// Generate 1024 stereo frames of a 1 kHz sine wave at 44100 Hz.
	const frames = 1024
	pcm := make([]byte, frames*4)
	for i := 0; i < frames; i++ {
		val := int16(math.Sin(2*math.Pi*1000*float64(i)/44100.0) * 24000)
		binary.BigEndian.PutUint16(pcm[i*4:i*4+2], uint16(val))
		binary.BigEndian.PutUint16(pcm[i*4+2:i*4+4], uint16(val))
	}
	a.FeedPCM16BE("did-1", "airplay2", 44100, 2, pcm)
	snap := a.Snapshot()
	if !snap.Active {
		t.Fatal("expected active snapshot after PCM feed")
	}
	if len(snap.Bars) != barCount || len(snap.Wave) != waveCount {
		t.Fatalf("unexpected bar/wave lengths: %d / %d", len(snap.Bars), len(snap.Wave))
	}
	var maxBar float64
	for _, b := range snap.Bars {
		if b > maxBar {
			maxBar = b
		}
	}
	if maxBar < 0.35 {
		t.Fatalf("expected strong 1 kHz spectral peak, got maxBar=%f", maxBar)
	}
	if snap.Level < 0.2 {
		t.Fatalf("expected non-zero RMS level, got %f", snap.Level)
	}
}
