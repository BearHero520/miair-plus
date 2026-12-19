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

func makeSinePCM16(freq, amp float64, frames int, bigEndian bool) []byte {
	pcm := make([]byte, frames*4)
	for i := 0; i < frames; i++ {
		val := int16(math.Sin(2*math.Pi*freq*float64(i)/44100.0) * amp * 32767)
		if bigEndian {
			binary.BigEndian.PutUint16(pcm[i*4:i*4+2], uint16(val))
			binary.BigEndian.PutUint16(pcm[i*4+2:i*4+4], uint16(val))
		} else {
			binary.LittleEndian.PutUint16(pcm[i*4:i*4+2], uint16(val))
			binary.LittleEndian.PutUint16(pcm[i*4+2:i*4+4], uint16(val))
		}
	}
	return pcm
}

func pcm16RMS(pcm []byte, bigEndian bool) float64 {
	frames := len(pcm) / 4
	if frames == 0 {
		return 0
	}
	var sum float64
	for i := frames / 4; i < frames; i++ {
		var l int16
		if bigEndian {
			l = int16(binary.BigEndian.Uint16(pcm[i*4 : i*4+2]))
		} else {
			l = int16(binary.LittleEndian.Uint16(pcm[i*4 : i*4+2]))
		}
		v := float64(l) / 32768.0
		sum += v * v
	}
	return math.Sqrt(sum / float64(frames-frames/4))
}

func TestDSPProcessorPresetsAndLoudness(t *testing.T) {
	// Flat + !Loudness is a zero-copy pass-through.
	flat := NewDSPProcessor(44100, 2, AudioProcess{EQPreset: "flat", Loudness: false})
	in := makeSinePCM16(60, 0.25, 4096, true)
	out := flat.ProcessPCM16BE(in)
	if &out[0] != &in[0] {
		t.Fatal("expected flat pass-through without copy")
	}

	// Bass preset boosts 60 Hz significantly.
	bass := NewDSPProcessor(44100, 2, AudioProcess{EQPreset: "bass"})
	inRMS := pcm16RMS(in, true)
	bassOut := bass.ProcessPCM16BE(in)
	bassRMS := pcm16RMS(bassOut, true)
	if bassRMS <= inRMS*1.4 {
		t.Fatalf("expected bass preset to boost 60 Hz: in=%f out=%f", inRMS, bassRMS)
	}

	// Dynamic loudness boosts quiet 1 kHz signal smoothly in LE PCM.
	quiet := makeSinePCM16(1000, 0.06, 22050, false)
	quietRMS := pcm16RMS(quiet, false)
	loud := NewDSPProcessor(44100, 2, AudioProcess{EQPreset: "flat", Loudness: true})
	loudOut := loud.ProcessPCM16LE(quiet)
	loudRMS := pcm16RMS(loudOut, false)
	if loudRMS <= quietRMS*1.5 {
		t.Fatalf("expected loudness AGC to boost quiet audio: in=%f out=%f", quietRMS, loudRMS)
	}

	// Night mode compresses hot 1 kHz peaks.
	hot := makeSinePCM16(1000, 0.85, 8192, true)
	hotRMS := pcm16RMS(hot, true)
	night := NewDSPProcessor(44100, 2, AudioProcess{EQPreset: "night"})
	nightOut := night.ProcessPCM16BE(hot)
	nightRMS := pcm16RMS(nightOut, true)
	if nightRMS >= hotRMS*0.85 {
		t.Fatalf("expected night compressor to tame loud peaks: in=%f out=%f", hotRMS, nightRMS)
	}

	// Analyzer FeedPCM16LE works for decoded ALAC streams.
	a := NewAnalyzer()
	a.FeedPCM16LE("did-1", "airplay", 44100, 2, makeSinePCM16(1000, 0.7, 1024, false))
	snap := a.Snapshot()
	if !snap.Active || snap.Level < 0.2 {
		t.Fatalf("expected active analyzer frame from PCM16LE, got %+v", snap)
	}

	// Custom 5-band EQ boosts 60 Hz when band 0 is +9 dB and updates live.
	custom := NewDSPProcessor(44100, 2, AudioProcess{EQPreset: "custom", EQBands: []float64{9, 0, 0, 0, 0}})
	customOut := custom.ProcessPCM16BE(in)
	customRMS := pcm16RMS(customOut, true)
	if customRMS <= inRMS*1.8 {
		t.Fatalf("expected custom +9dB@60Hz to boost 60Hz strongly: in=%f out=%f", inRMS, customRMS)
	}
	// Live hot-swap to -9 dB cuts 60 Hz cleanly.
	custom.Update(AudioProcess{EQPreset: "custom", EQBands: []float64{-9, 0, 0, 0, 0}})
	cutOut := custom.ProcessPCM16BE(in)
	cutRMS := pcm16RMS(cutOut, true)
	if cutRMS >= inRMS*0.65 {
		t.Fatalf("expected custom -9dB@60Hz to cut 60Hz: in=%f out=%f", inRMS, cutRMS)
	}
}
