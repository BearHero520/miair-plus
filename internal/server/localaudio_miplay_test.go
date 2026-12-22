package server

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/BearHero520/miair-plus/internal/config"
)

func reserveFreeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestLocalAudioSpeakerLifecycleWithoutXiaomiLogin(t *testing.T) {
	a := testAPI(t)
	t.Cleanup(a.Manager.Close)
	token := setupToken(t, a)

	// Unauthenticated access is rejected.
	if w := callAPI(a, "GET", "local-audio/devices", "", ""); w.Code != 401 {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// Host diagnostics endpoint returns structured status on any OS.
	w := callAPI(a, "GET", "local-audio/devices", "", token)
	if w.Code != 200 {
		t.Fatalf("devices status %d: %s", w.Code, w.Body.String())
	}
	var diag struct {
		Platform string                    `json:"platform"`
		Status   string                    `json:"status"`
		Hint     string                    `json:"hint"`
		Saved    map[string]config.Speaker `json:"saved_speakers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Platform == "" || diag.Status == "" {
		t.Fatalf("unexpected diagnostics payload: %+v", diag)
	}

	// Invalid enable requests are rejected cleanly.
	for _, body := range []string{
		`{"did":"not-local","audio_device":"plughw:CARD=DAC,DEV=0","enabled":true}`,
		`{"did":"local:alsa:DAC:0","audio_device":"bad;rm -rf /","enabled":true}`,
		`{"did":"local:alsa:DAC:0","audio_device":"plughw:CARD=DAC,DEV=0","enabled":true,"delay_ms":-1}`,
		`{"did":"local:alsa:DAC:0","audio_device":"plughw:CARD=DAC,DEV=0","enabled":true,"delay_ms":3001}`,
	} {
		if w = callAPI(a, "POST", "local-audio/enable", body, token); w.Code != 400 {
			t.Fatalf("expected 400 for %s, got %d: %s", body, w.Code, w.Body.String())
		}
	}

	// Enable a local USB soundcard without logging into any Xiaomi account.
	dlnaPort := reserveFreeTCPPort(t)
	if err := a.Store.Update(func(s *config.State) error {
		s.Hostname = "127.0.0.1"
		s.DLNAPort = dlnaPort
		s.AirPlay = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	enableBody := `{
		"did":"local:alsa:USBDAC:0",
		"name":"桌面 USB DAC",
		"dlna_name":"桌面 HiFi",
		"audio_device":"plughw:CARD=USBDAC,DEV=0",
		"audio_bus":"usb",
		"enabled":true,
		"delay_ms":900
	}`
	w = callAPI(a, "POST", "local-audio/enable", enableBody, token)
	if w.Code != 200 {
		t.Fatalf("enable failed %d: %s", w.Code, w.Body.String())
	}

	if err := a.Manager.Apply(); err != nil {
		t.Fatalf("Apply without Xiaomi login failed: %v", err)
	}
	_, _, count, running, _ := a.Manager.Info()
	if !running || count != 1 {
		t.Fatalf("expected 1 running local renderer without Xiaomi login, got running=%v count=%d", running, count)
	}

	// Verify /speakers exposes local metadata fields.
	w = callAPI(a, "GET", "speakers", "", token)
	if w.Code != 200 {
		t.Fatalf("speakers failed %d: %s", w.Code, w.Body.String())
	}
	var speakers []struct {
		DID         string `json:"did"`
		DLNAName    string `json:"dlna_name"`
		Hardware    string `json:"hardware"`
		Type        string `json:"type"`
		AudioDevice string `json:"audio_device"`
		AudioBus    string `json:"audio_bus"`
		DelayMS     int    `json:"delay_ms"`
		Enabled     bool   `json:"enabled"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &speakers); err != nil {
		t.Fatal(err)
	}
	if len(speakers) != 1 {
		t.Fatalf("expected 1 speaker, got %d", len(speakers))
	}
	sp := speakers[0]
	if sp.DID != "local:alsa:USBDAC:0" || sp.Type != "local" || sp.Hardware != "LOCAL_USB" || sp.AudioDevice != "plughw:CARD=USBDAC,DEV=0" || sp.AudioBus != "usb" || sp.DelayMS != 900 || !sp.Enabled || sp.DLNAName != "桌面 HiFi" {
		t.Fatalf("unexpected speaker snapshot: %+v", sp)
	}

	// Update delay_ms through /settings and reject out-of-range delay.
	if w = callAPI(a, "POST", "settings", `{"speakers":{"local:alsa:USBDAC:0":{"delay_ms":3001}}}`, token); w.Code != 400 {
		t.Fatalf("expected 400 for out-of-range delay, got %d", w.Code)
	}
	if w = callAPI(a, "POST", "settings", `{"speakers":{"local:alsa:USBDAC:0":{"delay_ms":1250}}}`, token); w.Code != 200 {
		t.Fatalf("settings delay update failed %d: %s", w.Code, w.Body.String())
	}
	if got := a.Store.Snapshot().Speakers["local:alsa:USBDAC:0"].DelayMS; got != 1250 {
		t.Fatalf("delay_ms=%d, want 1250", got)
	}

	// Adaptive calibration computes a bitrate-aware delay and turns on auto_delay.
	if w = callAPI(a, "POST", "local-audio/calibrate", `{"did":"local:alsa:USBDAC:0"}`, token); w.Code != 200 {
		t.Fatalf("calibrate failed %d: %s", w.Code, w.Body.String())
	}
	var cal struct {
		OK            bool   `json:"ok"`
		RecommendedMS int    `json:"recommended_ms"`
		Method        string `json:"method"`
		Detail        string `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cal); err != nil {
		t.Fatal(err)
	}
	if !cal.OK || cal.RecommendedMS < 150 || cal.RecommendedMS > 2500 || cal.Detail == "" {
		t.Fatalf("unexpected calibration result: %+v", cal)
	}
	if spAfterCal := a.Store.Snapshot().Speakers["local:alsa:USBDAC:0"]; !spAfterCal.AutoDelay || spAfterCal.DelayMS != cal.RecommendedMS {
		t.Fatalf("calibrate did not persist auto_delay/delay_ms: %+v", spAfterCal)
	}
	// Changing audio_bitrate automatically re-adapts auto_delay speakers (320k has smaller liveStartWindow lag than 192k).
	if w = callAPI(a, "POST", "settings", `{"audio_bitrate":320}`, token); w.Code != 200 {
		t.Fatalf("bitrate update failed %d: %s", w.Code, w.Body.String())
	}
	if adapted := a.Store.Snapshot().Speakers["local:alsa:USBDAC:0"].DelayMS; adapted >= cal.RecommendedMS {
		t.Fatalf("expected 320k auto delay (%d ms) to be lower than 192k (%d ms)", adapted, cal.RecommendedMS)
	}

	// Wire local speaker into targets & multi-room, then delete it and confirm cleanup.
	_ = a.Store.Update(func(s *config.State) error {
		s.Speakers["cloud-1"] = config.Speaker{DID: "cloud-1", Name: "小爱音箱", Enabled: true}
		s.AirPlay2Target = "local:alsa:USBDAC:0"
		s.MiPlayTarget = "local:alsa:USBDAC:0"
		s.MultiRoom = config.MultiRoomConfig{Enabled: true, Speakers: []string{"local:alsa:USBDAC:0", "cloud-1"}}
		return nil
	})
	if w = callAPI(a, "DELETE", "local-audio/cloud-1", "", token); w.Code != 400 {
		t.Fatalf("deleting non-local speaker should fail with 400, got %d", w.Code)
	}
	if w = callAPI(a, "DELETE", "local-audio/local:alsa:USBDAC:0", "", token); w.Code != 200 {
		t.Fatalf("delete local speaker failed %d: %s", w.Code, w.Body.String())
	}
	st := a.Store.Snapshot()
	if _, exists := st.Speakers["local:alsa:USBDAC:0"]; exists {
		t.Fatal("local speaker was not deleted")
	}
	if st.AirPlay2Target != "" || st.MiPlayTarget != "" || st.MultiRoom.Enabled || len(st.MultiRoom.Speakers) != 1 {
		t.Fatalf("references not cleaned up after delete: ap2=%q mp=%q mr=%+v", st.AirPlay2Target, st.MiPlayTarget, st.MultiRoom)
	}
}

func TestMiPlaySettingsLifecycleAndBackupRoundTrip(t *testing.T) {
	a := testAPI(t)
	t.Cleanup(a.Manager.Close)
	token := setupToken(t, a)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dlnaPort := reserveFreeTCPPort(t)
	mpPort := reserveFreeTCPPort(t)

	// Invalid MiPlay settings are rejected without mutating state.
	for _, body := range []string{
		`{"miplay_port":1023}`,
		`{"miplay_port":65536}`,
		`{"miplay_device_type":"projector"}`,
		`{"miplay_target":"missing-speaker"}`,
	} {
		if w := callAPI(a, "POST", "settings", body, token); w.Code != 400 {
			t.Fatalf("expected 400 for %s, got %d: %s", body, w.Code, w.Body.String())
		}
	}

	// Enable a local soundcard and configure MiPlay targeting it.
	if err := a.Store.Update(func(s *config.State) error {
		s.Hostname = "127.0.0.1"
		s.DLNAPort = dlnaPort
		s.FFmpeg = exe
		s.AirPlay = false
		s.Speakers["local:alsa:DAC:0"] = config.Speaker{
			DID:         "local:alsa:DAC:0",
			DeviceID:    "local:alsa:DAC:0",
			Name:        "USB DAC",
			Hardware:    "LOCAL_USB",
			Type:        "local",
			AudioDevice: "plughw:CARD=DAC,DEV=0",
			AudioBus:    "usb",
			DelayMS:     800,
			Enabled:     true,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	patch := fmt.Sprintf(`{"miplay_enabled":true,"miplay_name":"客厅妙播","miplay_port":%d,"miplay_target":"local:alsa:DAC:0","miplay_device_type":"display_speaker"}`, mpPort)
	if w := callAPI(a, "POST", "settings", patch, token); w.Code != 200 {
		t.Fatalf("save MiPlay settings failed %d: %s", w.Code, w.Body.String())
	}

	if err := a.Manager.Apply(); err != nil {
		t.Fatalf("Apply with MiPlay failed: %v", err)
	}

	// Verify /status and /settings report MiPlay running.
	w := callAPI(a, "GET", "status", "", token)
	if w.Code != 200 {
		t.Fatalf("status failed %d: %s", w.Code, w.Body.String())
	}
	var stResp struct {
		MiPlayEnabled bool   `json:"miplay_enabled"`
		MiPlayRunning bool   `json:"miplay_running"`
		MiPlayError   string `json:"miplay_error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &stResp); err != nil {
		t.Fatal(err)
	}
	if !stResp.MiPlayEnabled || !stResp.MiPlayRunning || stResp.MiPlayError != "" {
		t.Fatalf("expected MiPlay running in /status, got %+v", stResp)
	}

	// Verify /diagnostics includes local_audio & miplay while keeping checks length 4.
	w = callAPI(a, "GET", "diagnostics", "", token)
	if w.Code != 200 {
		t.Fatalf("diagnostics failed %d: %s", w.Code, w.Body.String())
	}
	var diagResp struct {
		Checks     []map[string]any `json:"checks"`
		LocalAudio map[string]any   `json:"local_audio"`
		MiPlay     map[string]any   `json:"miplay"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &diagResp); err != nil {
		t.Fatal(err)
	}
	if len(diagResp.Checks) != 4 || diagResp.LocalAudio == nil || diagResp.MiPlay == nil {
		t.Fatalf("unexpected diagnostics payload: checks=%d local=%v miplay=%v", len(diagResp.Checks), diagResp.LocalAudio, diagResp.MiPlay)
	}

	// Verify config export/import round-trips MiPlay and local delay_ms cleanly.
	w = callAPI(a, "GET", "settings/export", "", token)
	if w.Code != 200 {
		t.Fatalf("export failed %d: %s", w.Code, w.Body.String())
	}
	var backup configBackup
	if err := json.Unmarshal(w.Body.Bytes(), &backup); err != nil {
		t.Fatal(err)
	}
	if backup.Settings.MiPlayEnabled == nil || !*backup.Settings.MiPlayEnabled ||
		backup.Settings.MiPlayName == nil || *backup.Settings.MiPlayName != "客厅妙播" ||
		backup.Settings.MiPlayPort == nil || *backup.Settings.MiPlayPort != mpPort ||
		backup.Settings.MiPlayDeviceType == nil || *backup.Settings.MiPlayDeviceType != "display_speaker" ||
		backup.Settings.Speakers["local:alsa:DAC:0"].DelayMS == nil || *backup.Settings.Speakers["local:alsa:DAC:0"].DelayMS != 800 {
		t.Fatalf("backup missing MiPlay or local delay fields: %s", w.Body.String())
	}

	// Mutate settings, then import backup and verify restoration.
	newName := "书房妙播"
	newDelay := 1100
	backup.Settings.MiPlayName = &newName
	spPatch := backup.Settings.Speakers["local:alsa:DAC:0"]
	spPatch.DelayMS = &newDelay
	backup.Settings.Speakers["local:alsa:DAC:0"] = spPatch
	raw, _ := json.Marshal(backup)
	if w = callAPI(a, "POST", "settings/import", string(raw), token); w.Code != 200 {
		t.Fatalf("import failed %d: %s", w.Code, w.Body.String())
	}
	after := a.Store.Snapshot()
	if after.MiPlayName != "书房妙播" || after.Speakers["local:alsa:DAC:0"].DelayMS != 1100 {
		t.Fatalf("import did not restore MiPlay/delay: name=%q delay=%d", after.MiPlayName, after.Speakers["local:alsa:DAC:0"].DelayMS)
	}

	// Older backups omitting MiPlay fields preserve current values.
	backup.Settings.MiPlayEnabled = nil
	backup.Settings.MiPlayName = nil
	backup.Settings.MiPlayPort = nil
	backup.Settings.MiPlayTarget = nil
	backup.Settings.MiPlayDeviceType = nil
	oldRaw, _ := json.Marshal(backup)
	if strings.Contains(string(oldRaw), "miplay_name") {
		t.Fatalf("expected omitted miplay_name in old backup JSON: %s", string(oldRaw))
	}
	if w = callAPI(a, "POST", "settings/import", string(oldRaw), token); w.Code != 200 {
		t.Fatalf("old backup import failed %d: %s", w.Code, w.Body.String())
	}
	if a.Store.Snapshot().MiPlayName != "书房妙播" || a.Store.Snapshot().MiPlayPort != mpPort {
		t.Fatalf("old backup unexpectedly clobbered MiPlay fields: %+v", a.Store.Snapshot())
	}
}
