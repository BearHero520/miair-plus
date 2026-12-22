package localaudio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/media"
)

func TestDiscoverLinuxUSBAndOnboardCards(t *testing.T) {
	root := t.TempDir()
	procAsound := filepath.Join(root, "proc", "asound")
	devSnd := filepath.Join(root, "dev", "snd")
	sysCard1 := filepath.Join(root, "sys", "class", "sound", "card1", "device")
	for _, d := range []string{procAsound, devSnd, sysCard1} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	cardsText := ` 0 [PCH            ]: HDA-Intel - HDA Intel PCH
                      HDA Intel PCH at 0xa1230000 irq 130
 1 [DAC            ]: USB-Audio - FiiO K11
                      Guangzhou FiiO Electronics Technology Co., Ltd FiiO K11 at usb-0000:00:14.0-2, high speed
 2 [pcsp           ]: PC-Speaker - pcsp
                      Internal PC-Speaker at port 0x61
`
	pcmText := `00-00: ALC897 Analog : ALC897 Analog : playback 1 : capture 1
00-03: HDMI 0 : HDMI 0 : playback 1
01-00: USB Audio : USB Audio : playback 1 : capture 1
01-01: USB Mic : USB Mic : capture 1
02-00: pcspeaker : pcsp : playback 1
`
	if err := os.WriteFile(filepath.Join(procAsound, "cards"), []byte(cardsText), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procAsound, "pcm"), []byte(pcmText), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysCard1, "manufacturer"), []byte("FiiO\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysCard1, "product"), []byte("FiiO K11 USB DAC\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysCard1, "bus"), []byte("usb\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Simulate EACCES permission denied first.
	diagDenied := Discover(DiscoverOptions{
		GOOS:     "linux",
		ProcRoot: filepath.Join(root, "proc"),
		SysRoot:  filepath.Join(root, "sys"),
		DevRoot:  filepath.Join(root, "dev"),
		ProbeOpen: func(path string) error {
			return syscall.EACCES
		},
	})
	if diagDenied.Status != "no_permission" || diagDenied.DevSndAccessible {
		t.Fatalf("expected no_permission, got %+v", diagDenied)
	}
	if len(diagDenied.Devices) != 3 {
		t.Fatalf("expected 3 playback devices (capture-only omitted), got %d: %+v", len(diagDenied.Devices), diagDenied.Devices)
	}
	// USB DAC must sort first, then analog PCH, then HDMI.
	if !diagDenied.Devices[0].IsUSB || diagDenied.Devices[0].DID != "local:alsa:DAC:0" || diagDenied.Devices[0].ALSAName != "plughw:CARD=DAC,DEV=0" {
		t.Fatalf("unexpected first device: %+v", diagDenied.Devices[0])
	}
	if diagDenied.Devices[0].Hardware != "LOCAL_USB" || diagDenied.Devices[0].USBProduct != "FiiO K11 USB DAC" {
		t.Fatalf("unexpected USB metadata: %+v", diagDenied.Devices[0])
	}
	if diagDenied.Devices[1].Bus != "pci" || diagDenied.Devices[1].CardName != "HDA Intel PCH" || diagDenied.Devices[2].Bus != "hdmi" {
		t.Fatalf("expected pci (HDA Intel PCH) then hdmi ordering, got %+v", diagDenied.Devices)
	}

	// EBUSY on an open PCM device proves permission is granted.
	diagBusy := Discover(DiscoverOptions{
		GOOS:     "linux",
		ProcRoot: filepath.Join(root, "proc"),
		SysRoot:  filepath.Join(root, "sys"),
		DevRoot:  filepath.Join(root, "dev"),
		ProbeOpen: func(path string) error {
			return syscall.EBUSY
		},
	})
	if !diagBusy.DevSndAccessible {
		t.Fatalf("expected EBUSY to count as accessible, got %+v", diagBusy)
	}
}

func TestDiscoverMissingDevSndAndUnsupportedOS(t *testing.T) {
	root := t.TempDir()
	diag := Discover(DiscoverOptions{
		GOOS:     "linux",
		ProcRoot: filepath.Join(root, "proc"),
		SysRoot:  filepath.Join(root, "sys"),
		DevRoot:  filepath.Join(root, "dev"),
	})
	if diag.Status != "no_dev_snd" || diag.DevSndExists {
		t.Fatalf("expected no_dev_snd, got %+v", diag)
	}

	winDiag := Discover(DiscoverOptions{GOOS: "windows"})
	if winDiag.Status != "unsupported_os" || winDiag.Supported {
		t.Fatalf("expected unsupported_os, got %+v", winDiag)
	}
}

func TestValidateALSADevice(t *testing.T) {
	for _, valid := range []string{"default", "plughw:0,0", "plughw:CARD=DAC,DEV=0", "hw:CARD=USB_Audio-1,DEV=0"} {
		if err := ValidateALSADevice(valid); err != nil {
			t.Fatalf("expected valid device %q, got %v", valid, err)
		}
	}
	for _, bad := range []string{"", "-v", "plughw:0,0;rm -rf /", "plughw:0,0 | sh"} {
		if err := ValidateALSADevice(bad); err == nil {
			t.Fatalf("expected error for invalid device %q", bad)
		}
	}
}

type memWriteCloser struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed bool
}

func (m *memWriteCloser) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, errors.New("closed")
	}
	return m.buf.Write(p)
}

func (m *memWriteCloser) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	return nil
}

func (m *memWriteCloser) Bytes() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.buf.Bytes()...)
}

func TestPCMSinkVolumeDelayPauseAndTestTone(t *testing.T) {
	out := &memWriteCloser{}
	vol := &atomic.Int32{}
	vol.Store(50)
	muted := &atomic.Bool{}
	paused := &atomic.Bool{}
	analyzer := media.NewAnalyzer()

	sink, err := OpenPCMSink(context.Background(), SinkOptions{
		ALSADevice:   "plughw:0,0",
		SampleRate:   44100,
		Channels:     2,
		DelayMS:      100, // 4410 frames = 17640 bytes
		SpeakerDID:   "local:alsa:DAC:0",
		Source:       "airplay",
		Analyzer:     analyzer,
		Volume:       vol,
		Muted:        muted,
		Paused:       paused,
		CustomWriter: out,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Build a constant non-zero 200ms stereo PCM signal (35280 bytes).
	signal := make([]byte, 35280)
	for i := 0; i < len(signal); i += 2 {
		binary.LittleEndian.PutUint16(signal[i:i+2], uint16(10000))
	}

	// First 100ms (17640 bytes) should output silence while filling the delay buffer.
	if err := sink.WritePCM16LE(signal[:17640]); err != nil {
		t.Fatal(err)
	}
	first := out.Bytes()
	if len(first) != 17640 {
		t.Fatalf("expected 17640 silence bytes during delay fill, got %d", len(first))
	}
	for i := 0; i < len(first); i++ {
		if first[i] != 0 {
			t.Fatalf("expected silence during delay priming, got non-zero byte at %d", i)
		}
	}

	// Next 100ms pushes out the delayed signal, scaled by ~50% perceptual volume (~0.287 * 10000).
	if err := sink.WritePCM16LE(signal[17640:]); err != nil {
		t.Fatal(err)
	}
	all := out.Bytes()
	if len(all) != 35280 {
		t.Fatalf("expected 35280 total bytes, got %d", len(all))
	}
	sample := int16(binary.LittleEndian.Uint16(all[17640:17642]))
	if sample < 2500 || sample > 3300 {
		t.Fatalf("expected volume-scaled sample ~2870, got %d", sample)
	}

	// Paused writes emit nothing.
	paused.Store(true)
	beforePause := len(out.Bytes())
	if err := sink.WritePCM16LE(signal[:4096]); err != nil {
		t.Fatal(err)
	}
	if len(out.Bytes()) != beforePause {
		t.Fatalf("expected paused sink to suppress writes")
	}
	sink.Close()

	// TestTone synthesizes non-empty stereo chime into CustomWriter.
	toneOut := &memWriteCloser{}
	if err := TestTone(context.Background(), SinkOptions{
		ALSADevice:   "plughw:0,0",
		CustomWriter: toneOut,
	}); err != nil {
		t.Fatal(err)
	}
	if len(toneOut.Bytes()) < 44100*4 {
		t.Fatalf("expected >=1s of chime PCM, got %d bytes", len(toneOut.Bytes()))
	}
}

func TestControllerDirectPCMAndStateMachine(t *testing.T) {
	c := NewController(nil, nil, nil, nil, func() int { return 70 })
	out := &memWriteCloser{}
	c.customSink = func(opt SinkOptions) (io.WriteCloser, error) { return out, nil }

	sp := config.Speaker{
		DID:         "local:alsa:DAC:0",
		Name:        "USB DAC",
		Type:        "local",
		AudioDevice: "plughw:CARD=DAC,DEV=0",
		Enabled:     true,
	}

	sink, cleanup, err := c.OpenDirectPCM(context.Background(), sp, 48000, 2, "miplay", false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	st, err := c.Status(context.Background(), sp)
	if err != nil || st["status"] != 1 || st["volume"] != 70 {
		t.Fatalf("unexpected status: %v %v", st, err)
	}
	if err := c.Volume(context.Background(), sp, 35); err != nil {
		t.Fatal(err)
	}
	if err := c.Operation(context.Background(), sp, "pause"); err != nil {
		t.Fatal(err)
	}
	st, _ = c.Status(context.Background(), sp)
	if st["status"] != 2 || st["volume"] != 35 {
		t.Fatalf("expected paused state and volume 35, got %v", st)
	}
	if err := c.Operation(context.Background(), sp, "play"); err != nil {
		t.Fatal(err)
	}
	if err := sink.WritePCM16LE(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	if err := c.Operation(context.Background(), sp, "stop"); err != nil {
		t.Fatal(err)
	}
	st, _ = c.Status(context.Background(), sp)
	if st["status"] != 0 {
		t.Fatalf("expected stopped state after stop, got %v", st)
	}
}
