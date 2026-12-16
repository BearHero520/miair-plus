package airplay2

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BearHero520/miair-plus/internal/media"
)

type testTarget struct {
	starts, ends atomic.Int32
	mu           sync.Mutex
	volumes      []int
}

func (t *testTarget) StartAirPlay(context.Context, string, string) error { t.starts.Add(1); return nil }
func (t *testTarget) EndAirPlay(context.Context)                         { t.ends.Add(1) }
func (t *testTarget) SetVolume(_ context.Context, v int) error {
	t.mu.Lock()
	t.volumes = append(t.volumes, v)
	t.mu.Unlock()
	return nil
}
func (t *testTarget) volumeSnapshot() []int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]int(nil), t.volumes...)
}
func (*testTarget) Metadata(string, string) {}

func TestConfigurationEscapesNames(t *testing.T) {
	s := configuration("客厅\"; port=9; //", "eth0", 17001, 12345)
	if !strings.Contains(s, `name = "客厅\"; port=9; //";`) || !strings.Contains(s, "socket_port = 12345") || !strings.Contains(s, "port = 17001;") || !strings.Contains(s, `nqptp_shared_memory_interface_name = "/nqptp";`) || !strings.Contains(s, `ignore_volume_control = "yes";`) {
		t.Fatal(s)
	}
}

func TestParseVolume(t *testing.T) {
	cases := []struct {
		payload string
		want    int
		ok      bool
	}{
		{"-144.00,0.00,0.00,0.00", 0, true},
		{"-30.00,0.00,0.00,0.00", 0, true},
		{"-29.70,0.00,0.00,0.00", 1, true},
		{"-15.00,0.00,0.00,0.00", 50, true},
		{"0.00,0.00,0.00,0.00", 100, true},
		{"bad", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseVolume(tc.payload)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseVolume(%q) = (%d, %v), want (%d, %v)", tc.payload, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBridgeClosesSessionAndProducers(t *testing.T) {
	ff := os.Getenv("TEST_FFMPEG")
	if ff == "" {
		ff, _ = exec.LookPath("ffmpeg")
	}
	if ff == "" {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &Receiver{cancel: cancel, done: make(chan struct{})}
	reader, writer := io.Pipe()
	defer writer.Close()
	udp, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	target := &testTarget{}
	var removed atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.bridge(ctx, Options{FFmpeg: ff, Target: target, Publish: func(*media.Live) (string, func()) { return "http://test/live", func() { removed.Add(1) } }}, reader, udp)
	}()
	go func() { b := make([]byte, 176400); _, _ = writer.Write(b) }()
	deadline := time.After(5 * time.Second)
	for target.starts.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("audio did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	c, e := net.DialUDP("udp4", nil, udp.LocalAddr().(*net.UDPAddr))
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	_, _ = c.Write([]byte("ssncpend"))
	deadline = time.After(5 * time.Second)
	for target.ends.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("metadata did not end stream")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if r.Error() != "" {
		t.Fatal(r.Error())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("bridge leaked a producer")
	}
	if target.starts.Load() != 1 || target.ends.Load() != 1 || removed.Load() != 1 {
		t.Fatalf("starts=%d ends=%d removed=%d", target.starts.Load(), target.ends.Load(), removed.Load())
	}
}

func TestBridgeSyncsAndCoalescesHardwareVolume(t *testing.T) {
	ff := os.Getenv("TEST_FFMPEG")
	if ff == "" {
		ff, _ = exec.LookPath("ffmpeg")
	}
	if ff == "" {
		t.Skip("FFmpeg unavailable")
	}
	oldDelay := volumeSettleDelay
	volumeSettleDelay = 40 * time.Millisecond
	defer func() { volumeSettleDelay = oldDelay }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &Receiver{cancel: cancel, done: make(chan struct{})}
	reader, writer := io.Pipe()
	defer writer.Close()
	udp, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	target := &testTarget{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.bridge(ctx, Options{FFmpeg: ff, Target: target, Publish: func(*media.Live) (string, func()) { return "http://test/live", func() {} }}, reader, udp)
	}()
	go func() { b := make([]byte, 176400); _, _ = writer.Write(b) }()
	deadline := time.After(5 * time.Second)
	for target.starts.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("audio did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	c, e := net.DialUDP("udp4", nil, udp.LocalAddr().(*net.UDPAddr))
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	// Simulate a fast iOS slider drag up to 100%; intermediate steps should coalesce.
	for _, db := range []string{"-24.00", "-18.00", "-12.00", "-6.00", "0.00"} {
		_, _ = c.Write([]byte("ssncpvol" + db + ",0.00,0.00,0.00"))
		time.Sleep(5 * time.Millisecond)
	}
	deadline = time.After(2 * time.Second)
	for {
		vols := target.volumeSnapshot()
		if len(vols) > 0 && vols[len(vols)-1] == 100 {
			if len(vols) > 2 {
				t.Fatalf("expected rapid slider drag to coalesce, got %v", vols)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatalf("volume did not jump to 100, got %v", vols)
		case <-time.After(15 * time.Millisecond):
		}
	}
	// Slider bottom (-30 dB) should map to 0 (mute).
	_, _ = c.Write([]byte("ssncpvol-30.00,0.00,0.00,0.00"))
	deadline = time.After(2 * time.Second)
	for {
		vols := target.volumeSnapshot()
		if len(vols) > 0 && vols[len(vols)-1] == 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("mute did not reach 0, got %v", vols)
		case <-time.After(15 * time.Millisecond):
		}
	}
	beforeReconnect := len(target.volumeSnapshot())
	// Disconnect and reconnect with a replayed startup pvol: should NOT push SetVolume.
	_, _ = c.Write([]byte("ssncpend"))
	deadline = time.After(5 * time.Second)
	for target.ends.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("first session did not end")
		case <-time.After(10 * time.Millisecond):
		}
	}
	_, _ = c.Write([]byte("ssncpbeg"))
	_, _ = c.Write([]byte("ssncpvol-28.80,0.00,0.00,0.00"))
	time.Sleep(20 * time.Millisecond)
	go func() { b := make([]byte, 176400); _, _ = writer.Write(b) }()
	deadline = time.After(5 * time.Second)
	for target.starts.Load() < 2 {
		select {
		case <-deadline:
			t.Fatal("reconnected session did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(120 * time.Millisecond)
	if vols := target.volumeSnapshot(); len(vols) != beforeReconnect {
		t.Fatalf("reconnect unexpectedly overwrote speaker volume: before=%d after=%v", beforeReconnect, vols)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not exit cleanly")
	}
}

func TestBridgeHardMutesPCM(t *testing.T) {
	ff := os.Getenv("TEST_FFMPEG")
	if ff == "" {
		ff, _ = exec.LookPath("ffmpeg")
	}
	if ff == "" {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &Receiver{cancel: cancel, done: make(chan struct{})}
	reader, writer := io.Pipe()
	defer writer.Close()
	udp, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	target := &testTarget{}
	var capturedMu sync.Mutex
	var captured []byte
	var streamDone sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.bridge(ctx, Options{FFmpeg: ff, Target: target, Publish: func(live *media.Live) (string, func()) {
			streamDone.Add(1)
			go func() {
				defer streamDone.Done()
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/live", nil)
				live.ServeHTTP(rec, req)
				capturedMu.Lock()
				captured = append([]byte(nil), rec.Body.Bytes()...)
				capturedMu.Unlock()
			}()
			return "http://test/live", func() {}
		}}, reader, udp)
	}()
	c, e := net.DialUDP("udp4", nil, udp.LocalAddr().(*net.UDPAddr))
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	_, _ = c.Write([]byte("ssncpvol-30.00,0.00,0.00,0.00"))
	time.Sleep(30 * time.Millisecond)
	// Feed loud non-zero PCM tone while muted; bridge must zero it before encoding.
	go func() {
		tone := make([]byte, 176400)
		for i := 0; i < len(tone); i += 4 {
			var v int16 = 16000
			if (i/64)%2 == 1 {
				v = -16000
			}
			tone[i] = byte(v)
			tone[i+1] = byte(v >> 8)
			tone[i+2] = byte(v)
			tone[i+3] = byte(v >> 8)
		}
		_, _ = writer.Write(tone)
	}()
	deadline := time.After(5 * time.Second)
	for target.starts.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("muted audio did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not exit cleanly")
	}
	streamDone.Wait()
	capturedMu.Lock()
	mp3Bytes := append([]byte(nil), captured...)
	capturedMu.Unlock()
	if len(mp3Bytes) == 0 {
		t.Fatal("expected MP3 bytes from muted stream")
	}
	cmd := exec.Command(ff, "-v", "error", "-f", "mp3", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	cmd.Stdin = bytes.NewReader(mp3Bytes)
	pcmOut, err := cmd.Output()
	if err != nil {
		t.Fatalf("decode captured mp3: %v", err)
	}
	if len(pcmOut) < 4 {
		t.Fatalf("expected decoded pcm samples, got %d bytes", len(pcmOut))
	}
	for i := 0; i+1 < len(pcmOut); i += 2 {
		s := int16(pcmOut[i]) | int16(pcmOut[i+1])<<8
		if s < -16 || s > 16 {
			t.Fatalf("muted stream leaked audible sample %d at byte %d", s, i)
		}
	}
}

// Run inside the Debian build container as the package-like unprivileged user.
// This checks real native startup, UTF-8 config, Avahi and clock permissions.
func TestNativeReceiver(t *testing.T) {
	dir := os.Getenv("TEST_AIRPLAY2_RUNTIME")
	if dir == "" {
		t.Skip("native runtime integration is opt-in")
	}
	spsVersion, err := exec.Command(filepath.Join(dir, "bin/shairport-sync"), "-V").CombinedOutput()
	if err != nil {
		t.Fatalf("shairport-sync -V: %v: %s", err, spsVersion)
	}
	if !strings.Contains(string(spsVersion), "-AirPlay2-smi11-") || !strings.Contains(string(spsVersion), "-mrp-") {
		t.Fatalf("shairport-sync missing AirPlay 2 smi11 or MRP relay: %s", spsVersion)
	}
	nqptpVersion, err := exec.Command(filepath.Join(dir, "bin/nqptp"), "-V").CombinedOutput()
	if err != nil {
		t.Fatalf("nqptp -V: %v: %s", err, nqptpVersion)
	}
	if !strings.Contains(string(nqptpVersion), "smi11") {
		t.Fatalf("nqptp missing smi11: %s", nqptpVersion)
	}
	// Prove custom ports work even when the default is already occupied.
	defaultPort, e := net.Listen("tcp4", "0.0.0.0:7000")
	if e != nil {
		t.Fatal(e)
	}
	defer defaultPort.Close()
	conn, e := net.Dial("udp4", "192.0.2.1:9")
	if e != nil {
		t.Fatal(e)
	}
	host := conn.LocalAddr().(*net.UDPAddr).IP.String()
	conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r, e := Start(ctx, Options{Host: host, Port: 17001, Name: "MiAir 测试 \"音箱\"", Directory: t.TempDir(), Runtime: dir, FFmpeg: filepath.Join(dir, "bin/ffmpeg"), Target: &testTarget{}, Publish: func(*media.Live) (string, func()) { return "http://test/live", func() {} }})
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if !r.Alive() {
		t.Fatal(r.Error())
	}
	c, e := net.DialTimeout("tcp4", net.JoinHostPort(host, "17001"), time.Second)
	if e != nil {
		t.Fatal(e)
	}
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	_, e = io.WriteString(c, "OPTIONS * RTSP/1.0\r\nCSeq: 1\r\n\r\n")
	if e != nil {
		t.Fatal(e)
	}
	b := make([]byte, 4096)
	n, e := c.Read(b)
	c.Close()
	if e != nil || !strings.Contains(string(b[:n]), "200 OK") {
		t.Fatalf("RTSP response: %q (%v)", b[:n], e)
	}
	// Bonjour must advertise the same custom port that answered RTSP.
	browseCtx, stopBrowse := context.WithTimeout(ctx, 5*time.Second)
	defer stopBrowse()
	advertised, err := exec.CommandContext(browseCtx, "avahi-browse", "-rp", "_airplay._tcp").CombinedOutput()
	if err != nil && browseCtx.Err() == nil {
		t.Fatalf("Bonjour browse: %v: %s", err, advertised)
	}
	found := false
	hasUpperPSI := false
	for _, line := range strings.Split(string(advertised), "\n") {
		fields := strings.SplitN(line, ";", 10)
		if len(fields) >= 10 && fields[0] == "=" && fields[7] == host && fields[8] == "17001" {
			found = true
			if psi := extractTXTValue(fields[9], "psi"); len(psi) == 36 && psi == strings.ToUpper(psi) && strings.Count(psi, "-") == 4 {
				hasUpperPSI = true
			}
		}
	}
	if !found {
		t.Fatalf("custom AirPlay 2 port not advertised: %s", advertised)
	}
	if !hasUpperPSI {
		t.Fatalf("expected uppercase psi UUID in _airplay._tcp TXT record for Apple Home support: %s", advertised)
	}
}

func extractTXTValue(txt, key string) string {
	prefix := `"` + key + `=`
	i := strings.Index(txt, prefix)
	if i < 0 {
		return ""
	}
	rest := txt[i+len(prefix):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return ""
	}
	return rest[:end]
}
