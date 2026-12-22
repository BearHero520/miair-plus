package media

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSyncBarrierCoordinatesAllSpeakers(t *testing.T) {
	b := NewSyncBarrier(2, 2*time.Second)
	var anchorCalls int
	var mu sync.Mutex
	anchorFn := func() int64 {
		mu.Lock()
		anchorCalls++
		mu.Unlock()
		return 12345
	}

	var wg sync.WaitGroup
	results := make([]struct {
		anchor int64
		synced bool
		t      time.Time
	}, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		a, ok, err := b.Wait(context.Background(), "sp-a", anchorFn)
		if err != nil {
			t.Errorf("sp-a err: %v", err)
		}
		results[0] = struct {
			anchor int64
			synced bool
			t      time.Time
		}{a, ok, time.Now()}
	}()

	time.Sleep(60 * time.Millisecond)

	go func() {
		defer wg.Done()
		a, ok, err := b.Wait(context.Background(), "sp-b", anchorFn)
		if err != nil {
			t.Errorf("sp-b err: %v", err)
		}
		results[1] = struct {
			anchor int64
			synced bool
			t      time.Time
		}{a, ok, time.Now()}
	}()

	wg.Wait()
	if !results[0].synced || !results[1].synced {
		t.Fatalf("expected both speakers synced, got %+v", results)
	}
	if results[0].anchor != 12345 || results[1].anchor != 12345 {
		t.Fatalf("expected identical anchor 12345, got %d and %d", results[0].anchor, results[1].anchor)
	}
	if anchorCalls != 1 {
		t.Fatalf("expected anchor computed once, got %d", anchorCalls)
	}
	diff := results[0].t.Sub(results[1].t)
	if diff < 0 {
		diff = -diff
	}
	if diff > 50*time.Millisecond {
		t.Fatalf("expected simultaneous release, got skew %v", diff)
	}

	// Late joiner after release should not block and should report synced=false.
	_, lateSynced, err := b.Wait(context.Background(), "sp-c", anchorFn)
	if err != nil || lateSynced {
		t.Fatalf("expected late joiner synced=false err=nil, got synced=%v err=%v", lateSynced, err)
	}
}

func TestSyncBarrierTimeoutReleasesFirstSpeaker(t *testing.T) {
	b := NewSyncBarrier(2, 80*time.Millisecond)
	start := time.Now()
	anchor, synced, err := b.Wait(context.Background(), "sp-only", func() int64 { return 77 })
	elapsed := time.Since(start)
	if err != nil || !synced || anchor != 77 {
		t.Fatalf("unexpected timeout release: anchor=%d synced=%v err=%v", anchor, synced, err)
	}
	if elapsed < 60*time.Millisecond {
		t.Fatalf("released too early: %v", elapsed)
	}
}

func TestLiveSyncBarrierAndPerSpeakerDelay(t *testing.T) {
	live := NewLive(128*1024, "audio/mpeg")
	defer live.Close()

	// Prefix garbage + valid MPEG1 Layer3 frame sync (0xFF 0xFB) + payload.
	payload := append([]byte{0x01, 0x02, 0x03, 0xFF, 0xFB, 0x90, 0x64}, make([]byte, 2048)...)
	for i := 7; i < len(payload); i++ {
		payload[i] = byte(i % 251)
	}
	if _, err := live.Write(payload); err != nil {
		t.Fatal(err)
	}

	delays := map[string]int{"sp-fast": 90, "sp-slow": 0}
	live.SetSyncOptions(2, 49152, 500*time.Millisecond, func(did string) int {
		return delays[did]
	})

	srv := httptest.NewServer(live)
	defer srv.Close()

	// HEAD must return immediately without touching the SyncBarrier.
	headResp, err := http.Head(srv.URL + "?sp=sp-fast")
	if err != nil || headResp.StatusCode != 200 {
		t.Fatalf("HEAD failed: %v", err)
	}
	headResp.Body.Close()

	type res struct {
		firstByteAt time.Time
		head        []byte
	}
	out := map[string]res{}
	var mu sync.Mutex
	var wg sync.WaitGroup

	fetch := func(did string) {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", AppendSpeakerParam(srv.URL, did, ""), nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s GET err: %v", did, err)
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 16)
		n, _ := resp.Body.Read(buf)
		mu.Lock()
		out[did] = res{firstByteAt: time.Now(), head: append([]byte(nil), buf[:n]...)}
		mu.Unlock()
	}

	wg.Add(2)
	go fetch("sp-fast")
	time.Sleep(25 * time.Millisecond)
	go fetch("sp-slow")
	wg.Wait()

	fast, slow := out["sp-fast"], out["sp-slow"]
	if len(fast.head) < 2 || len(slow.head) < 2 {
		t.Fatalf("short read: fast=%d slow=%d", len(fast.head), len(slow.head))
	}
	// Both must start on the exact same aligned MPEG sync header (0xFF 0xFB).
	if fast.head[0] != 0xFF || fast.head[1] != 0xFB || slow.head[0] != 0xFF || slow.head[1] != 0xFB {
		t.Fatalf("expected MPEG frame sync alignment, got fast=%x slow=%x", fast.head[:4], slow.head[:4])
	}
	// sp-fast had 90ms delay so its first byte must arrive after sp-slow.
	delta := fast.firstByteAt.Sub(slow.firstByteAt)
	if delta < 55*time.Millisecond {
		t.Fatalf("expected sp-fast delayed by ~90ms relative to sp-slow, got %v", delta)
	}
}

func TestHelpersAndCalibrationPCM(t *testing.T) {
	u := AppendSpeakerParam("http://192.168.1.2:8311/live/abc", "did-1", "sync-9")
	if !strings.Contains(u, "sp=did-1") || !strings.Contains(u, "sync=sync-9") {
		t.Fatalf("unexpected URL: %s", u)
	}
	if IsRangeProbe("") || IsRangeProbe("bytes=0-") {
		t.Fatal("empty and open-ended bytes=0- must not be treated as probes")
	}
	if !IsRangeProbe("bytes=0-1") || !IsRangeProbe("bytes=1024-2048") {
		t.Fatal("bounded range must be treated as probe")
	}
	pcm := GenerateCalibrationPCM(44100, 2)
	// 2 bars * 4 beats * 0.8s * 44100 * 4 bytes = 1,128,960 bytes.
	if len(pcm) != 1128960 {
		t.Fatalf("unexpected calibration PCM size: %d", len(pcm))
	}
	// Ensure non-zero audio energy exists on beat 1.
	nonZero := false
	for _, b := range pcm[:4096] {
		if b != 0 {
			nonZero = true
			break
		}
	}
	if !nonZero {
		t.Fatal("expected non-zero click energy on beat 1")
	}
}

func TestLiveMultiBitrateTierRoutingAndSharedBarrier(t *testing.T) {
	primary := NewLive(128*1024, "audio/mpeg")
	tier128 := NewLive(128*1024, "audio/mpeg")
	defer primary.Close()

	// Distinct recognizable MP3 sync payloads per bitrate tier.
	p320 := append([]byte{0xFF, 0xFB, 0xE0, 0x64}, make([]byte, 1024)...)
	for i := 4; i < len(p320); i++ {
		p320[i] = 0x32
	}
	p128 := append([]byte{0xFF, 0xFB, 0x90, 0x64}, make([]byte, 1024)...)
	for i := 4; i < len(p128); i++ {
		p128[i] = 0x12
	}
	_, _ = primary.Write(p320)
	_, _ = tier128.Write(p128)

	barrier := NewSyncBarrier(2, 500*time.Millisecond)
	primary.SetSharedSync(barrier, BitrateWindowBytes(320, 1500), nil)
	tier128.SetSharedSync(barrier, BitrateWindowBytes(128, 1500), nil)
	primary.SetBitrateTiers(320, []BitrateTier{{Bitrate: 128, Live: tier128}}, func(did string) int {
		if did == "sp-24g" {
			return 128
		}
		return 320
	})

	if len(primary.ExtraTiers()) != 1 || primary.ExtraTiers()[0].Bitrate != 128 {
		t.Fatalf("unexpected extra tiers: %+v", primary.ExtraTiers())
	}

	srv := httptest.NewServer(primary)
	defer srv.Close()

	got := map[string][]byte{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	fetch := func(did string) {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", AppendSpeakerParam(srv.URL, did, ""), nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s err: %v", did, err)
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 16)
		n, _ := resp.Body.Read(buf)
		mu.Lock()
		got[did] = append([]byte(nil), buf[:n]...)
		mu.Unlock()
	}

	wg.Add(2)
	go fetch("sp-5g")
	time.Sleep(25 * time.Millisecond)
	go fetch("sp-24g")
	wg.Wait()

	if len(got["sp-5g"]) < 6 || got["sp-5g"][4] != 0x32 {
		t.Fatalf("expected sp-5g routed to 320k primary ring, got %x", got["sp-5g"])
	}
	if len(got["sp-24g"]) < 6 || got["sp-24g"][4] != 0x12 {
		t.Fatalf("expected sp-24g routed to 128k tier ring, got %x", got["sp-24g"])
	}
}
