package server

import (
	"context"
	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/xiaomi"
	"net"
	"sync"
	"testing"
)

func TestManagerConcurrentReadsAndApply(t *testing.T) {
	s, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	_ = s.Update(func(st *config.State) error {
		st.Hostname = "127.0.0.1"
		st.DLNAPort = port
		st.AirPlay = false
		st.Xiaomi.UserID = "fixture"
		st.Speakers["test"] = config.Speaker{DID: "test", Name: "Test", Enabled: true}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := NewManager(ctx, s, xiaomi.New(s), true)
	defer m.Close()
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
				m.Info()
				m.Snapshots()
			}
		}
	}()
	for i := 0; i < 5; i++ {
		if err = m.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Update(func(st *config.State) error {
		sp := st.Speakers["test"]
		sp.Enabled = false
		st.Speakers["test"] = sp
		return nil
	})
	if err = m.Apply(); err != nil {
		t.Fatal(err)
	}
	close(done)
	wg.Wait()
}

func TestSleepTimerAndControlValidation(t *testing.T) {
	s, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := NewManager(ctx, s, xiaomi.New(s), true)
	defer m.Close()

	st := m.SleepTimer()
	if st.Active || st.RemainingSeconds != 0 {
		t.Fatalf("expected inactive sleep timer initially, got %+v", st)
	}
	st = m.SetSleepTimer(30)
	if !st.Active || st.DurationMinutes != 30 || st.RemainingSeconds <= 0 {
		t.Fatalf("expected active 30m sleep timer, got %+v", st)
	}
	st = m.SetSleepTimer(0)
	if st.Active || st.RemainingSeconds != 0 || st.DurationMinutes != 0 {
		t.Fatalf("expected cancelled sleep timer, got %+v", st)
	}
	if _, err := m.ControlSpeaker(ctx, "missing-did", "pause"); err == nil {
		t.Fatal("expected error for missing speaker")
	}
}

func TestMultiRoomPerSpeakerBitrateAndDelay(t *testing.T) {
	s, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Update(func(st *config.State) error {
		st.AudioBitrate = 256
		st.Xiaomi.UserID = "u1"
		st.Speakers["sp-5g"] = config.Speaker{DID: "sp-5g", Name: "客厅 5G", Enabled: true}
		st.Speakers["sp-24g"] = config.Speaker{DID: "sp-24g", Name: "卧室 2.4G", Enabled: true}
		st.Speakers["sp-def"] = config.Speaker{DID: "sp-def", Name: "书房", Enabled: true}
		st.Speakers["local:usb-1"] = config.Speaker{DID: "local:usb-1", Type: "local", Name: "有线声卡", Enabled: true, DelayMS: 1200}
		st.MultiRoom = config.MultiRoomConfig{
			Enabled:  true,
			Speakers: []string{"sp-5g", "sp-24g", "sp-def"},
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := NewManager(ctx, s, xiaomi.New(s), true)
	defer m.Close()

	// Per-speaker delay applies to remote Xiaomi speakers on HTTP, while local speakers return 0 on HTTP (handled in PCMSink).
	sp, err := m.SetSpeakerDelay("sp-5g", 350, nil)
	if err != nil || sp.DelayMS != 350 {
		t.Fatalf("SetSpeakerDelay failed: %+v %v", sp, err)
	}
	if got := m.httpSpeakerDelayMS("sp-5g"); got != 350 {
		t.Fatalf("expected HTTP delay 350 for sp-5g, got %d", got)
	}
	if got := m.httpSpeakerDelayMS("local:usb-1"); got != 0 {
		t.Fatalf("expected HTTP delay 0 for local soundcard to avoid double-delay, got %d", got)
	}
	if _, err := m.SetSpeakerDelay("sp-5g", 3500, nil); err == nil {
		t.Fatal("expected out-of-range delay error")
	}

	// Dedicated per-speaker bitrates: sp-5g -> 320k, sp-24g -> 128k, sp-def -> follows global 256k.
	sp5, err := m.SetSpeakerBitrate("sp-5g", 320)
	if err != nil || sp5.Bitrate != 320 {
		t.Fatalf("SetSpeakerBitrate 320 failed: %+v %v", sp5, err)
	}
	sp24, err := m.SetSpeakerBitrate("sp-24g", 128)
	if err != nil || sp24.Bitrate != 128 {
		t.Fatalf("SetSpeakerBitrate 128 failed: %+v %v", sp24, err)
	}
	if got := m.EffectiveSpeakerBitrate("sp-5g"); got != 320 {
		t.Fatalf("expected sp-5g dedicated bitrate 320, got %d", got)
	}
	if got := m.EffectiveSpeakerBitrate("sp-24g"); got != 128 {
		t.Fatalf("expected sp-24g dedicated bitrate 128, got %d", got)
	}
	if got := m.EffectiveSpeakerBitrate("sp-def"); got != 256 {
		t.Fatalf("expected sp-def global fallback 256, got %d", got)
	}
	// Invalid bitrate must be rejected.
	if _, err := m.SetSpeakerBitrate("sp-5g", 64); err == nil {
		t.Fatal("expected invalid bitrate error")
	}
}
