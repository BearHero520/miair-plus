package dlna

import (
	"context"
	"errors"
	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/media"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeController struct {
	mu      sync.Mutex
	calls   []string
	started chan struct{}
	fail    bool
	volumes []int
}

func (f *fakeController) Play(ctx context.Context, s config.Speaker, u string) error {
	f.mu.Lock()
	f.calls = append(f.calls, "play")
	started := f.started
	fail := f.fail
	f.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	if fail {
		return errors.New("cloud failure")
	}
	return nil
}
func (f *fakeController) Operation(ctx context.Context, s config.Speaker, a string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, a)
	return nil
}
func (f *fakeController) Volume(_ context.Context, _ config.Speaker, volume int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes = append(f.volumes, volume)
	return nil
}
func (f *fakeController) Status(context.Context, config.Speaker) (map[string]any, error) {
	return nil, nil
}
func rendererForTest(f *fakeController) *Renderer {
	return NewRenderer(context.Background(), config.Speaker{DID: "123", Name: "客厅", Enabled: true}, f, media.NewProxy("http://192.168.1.2:8311", "test"), 40)
}

func TestOldAlarmCannotStopNewCast(t *testing.T) {
	f := &fakeController{}
	r := rendererForTest(f)
	defer r.Close()
	old := "http://192.168.1.2:8311/alarm-audio/old"
	if err := r.StartAlarm(context.Background(), old, 20); err != nil {
		t.Fatal(err)
	}
	if err := r.SetURI("https://example.com/new.mp3", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.StopURI(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call == "stop" {
			t.Fatal("old alarm stopped new cast")
		}
	}
}
func TestStopCancelsSlowPlay(t *testing.T) {
	f := &fakeController{started: make(chan struct{}, 1)}
	r := rendererForTest(f)
	_ = r.SetURI("https://example.com/song.mp3", "")
	done := make(chan error, 1)
	go func() { done <- r.Play(context.Background()) }()
	select {
	case <-f.started:
	case <-time.After(time.Second):
		t.Fatal("play did not begin")
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("stale play succeeded")
	}
	if s := r.Snapshot(); s.State != "STOPPED" {
		t.Fatal(s.State)
	}
}
func TestOldAutoPlayCannotRestartAfterStop(t *testing.T) {
	r := rendererForTest(&fakeController{})
	_ = r.SetURI("https://example.com/old", "")
	r.mu.Lock()
	g := r.generation
	r.mu.Unlock()
	_ = r.Stop(context.Background())
	if err := r.playAt(context.Background(), g); err == nil {
		t.Fatal("old request restarted music")
	}
}
func TestFailureDoesNotPretendPlaying(t *testing.T) {
	r := rendererForTest(&fakeController{fail: true})
	_ = r.SetURI("https://example.com/song", "")
	if r.Play(context.Background()) == nil {
		t.Fatal("expected failure")
	}
	s := r.Snapshot()
	if s.State != "STOPPED" || s.Error == "" {
		t.Fatal(s)
	}
}
func TestSOAPAndEscaping(t *testing.T) {
	r := rendererForTest(&fakeController{})
	h := HTTPHandler{Lookup: func(string) *Renderer { return r }, Events: NewEvents(context.Background())}
	body := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:SetAVTransportURI xmlns:u="urn:schemas-upnp-org:service:AVTransport:1"><InstanceID>0</InstanceID><CurrentURI>https://example.com/a?x=1&amp;y=2</CurrentURI><CurrentURIMetaData/></u:SetAVTransportURI></s:Body></s:Envelope>`
	req := httptest.NewRequest("POST", "/dlna/id/AVTransport/control", strings.NewReader(body))
	req.Header.Set("SOAPAction", `"urn:schemas-upnp-org:service:AVTransport:1#SetAVTransportURI"`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || r.Snapshot().URI != "https://example.com/a?x=1&y=2" {
		t.Fatal(w.Code, w.Body.String())
	}
	r.Update(config.Speaker{DID: "123", Name: `客厅 <&>`})
	if !strings.Contains(Description(r), "客厅 &lt;&amp;&gt;") {
		t.Fatal(Description(r))
	}
}
func TestSearchMXAndMalformed(t *testing.T) {
	st, mx, ok := ParseSearch("M-SEARCH * HTTP/1.1\r\nMAN: \"ssdp:discover\"\r\nST: ssdp:all\r\nMX: 999\r\n\r\n")
	if !ok || st != "ssdp:all" || mx != 3 {
		t.Fatal(st, mx, ok)
	}
	if _, _, ok = ParseSearch(strings.Repeat("x", 4097)); ok {
		t.Fatal("accepted oversized datagram")
	}
}
func TestRenameDoesNotWaitForCloud(t *testing.T) {
	f := &fakeController{started: make(chan struct{}, 1)}
	r := rendererForTest(f)
	_ = r.SetURI("https://example.com/a", "")
	done := make(chan struct{})
	go func() { _ = r.Play(context.Background()); close(done) }()
	<-f.started
	start := time.Now()
	r.Update(config.Speaker{DID: "123", Name: "卧室"})
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("rename blocked on cloud")
	}
	r.Close()
	<-done
}

func TestAirPlayAppliesSpeakerVolume(t *testing.T) {
	for _, volume := range []int{0, 1, 40} {
		f := &fakeController{}
		r := rendererForTest(f)
		r.volume = volume
		if err := r.StartAirPlay(context.Background(), "http://192.168.1.2/live/test", "AirPlay/1.0"); err != nil {
			t.Fatal(err)
		}
		if len(f.volumes) != 1 || f.volumes[0] != volume {
			t.Fatalf("classic AirPlay speaker volume not applied: %v", f.volumes)
		}
		r.Close()
	}
	f := &fakeController{}
	r := rendererForTest(f)
	r.mute = true
	if err := r.StartAirPlay(context.Background(), "http://192.168.1.2/live/test", "AirPlay/1.0"); err != nil {
		t.Fatal(err)
	}
	if len(f.volumes) != 1 || f.volumes[0] != 0 {
		t.Fatal("classic AirPlay explicit mute was lost")
	}
	r.Close()

	// AirPlay 2 manages hardware volume via pvol changes and hard-mutes PCM, so
	// reconnecting must not overwrite the speaker's current volume with cached r.volume.
	f2 := &fakeController{}
	r2 := rendererForTest(f2)
	r2.volume = 4
	defer r2.Close()
	if err := r2.StartAirPlay(context.Background(), "http://192.168.1.2/live/test", "AirPlay 2"); err != nil {
		t.Fatal(err)
	}
	if len(f2.volumes) != 0 {
		t.Fatalf("AirPlay 2 StartAirPlay should preserve speaker volume, got %v", f2.volumes)
	}
}

func TestMultiRoomFanOut(t *testing.T) {
	f1 := &fakeController{}
	f2 := &fakeController{}
	r1 := NewRenderer(context.Background(), config.Speaker{DID: "d1", Name: "客厅", Enabled: true}, f1, media.NewProxy("http://192.168.1.2:8311", "secret"), 40)
	r2 := NewRenderer(context.Background(), config.Speaker{DID: "d2", Name: "卧室", Enabled: true}, f2, media.NewProxy("http://192.168.1.2:8311", "secret"), 40)
	defer r1.Close()
	defer r2.Close()

	peers := func(self string) []*Renderer {
		if self == "d1" {
			return []*Renderer{r2}
		}
		return []*Renderer{r1}
	}
	r1.GroupPeers = peers
	r2.GroupPeers = peers

	// AirPlay cast to r1 automatically starts r2 on the same live stream and mirrors metadata + stop.
	stream := "http://192.168.1.2:8311/live/shared"
	if err := r1.StartAirPlay(context.Background(), stream, "AirPlay 2"); err != nil {
		t.Fatal(err)
	}
	r1.Metadata("夜曲", "周杰伦")
	if snap2 := r2.Snapshot(); snap2.State != "PLAYING" || !snap2.AirPlay || snap2.NowPlaying.Title != "夜曲" {
		t.Fatalf("expected peer r2 to mirror AirPlay playback & metadata, got %+v", snap2)
	}
	if info2 := r2.ActivePlayback(); !info2.Follower || info2.AirPlayStream != stream {
		t.Fatalf("expected r2 to be marked as group follower with stream, got %+v", info2)
	}
	r1.EndAirPlay(context.Background())
	if snap2 := r2.Snapshot(); snap2.State != "STOPPED" {
		t.Fatalf("expected peer r2 to stop when r1 ends AirPlay, got %s", snap2.State)
	}
}
