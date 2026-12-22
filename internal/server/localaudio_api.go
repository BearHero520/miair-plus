package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/diagnostics"
	"github.com/BearHero520/miair-plus/internal/localaudio"
)

func (a *API) localAudioAPI(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case r.Method == "GET" && path == "local-audio/devices":
		diag := a.Manager.LocalAudioDiagnostics()
		saved := a.Store.Snapshot().Speakers
		localSaved := map[string]config.Speaker{}
		for did, sp := range saved {
			if sp.IsLocal() {
				localSaved[did] = sp
			}
		}
		jsonOut(w, map[string]any{
			"platform":           diag.Platform,
			"supported":          diag.Supported,
			"dev_snd_exists":     diag.DevSndExists,
			"dev_snd_accessible": diag.DevSndAccessible,
			"alsa_config_path":   diag.ALSAConfigPath,
			"backend":            diag.Backend,
			"backend_ready":      diag.BackendReady,
			"devices":            diag.Devices,
			"status":             diag.Status,
			"hint":               diag.Hint,
			"saved_speakers":     localSaved,
		})
	case r.Method == "POST" && path == "local-audio/enable":
		var p struct {
			DID         string `json:"did"`
			Name        string `json:"name"`
			DLNAName    string `json:"dlna_name"`
			AudioDevice string `json:"audio_device"`
			AudioBus    string `json:"audio_bus"`
			Hardware    string `json:"hardware"`
			Enabled     bool   `json:"enabled"`
			DelayMS     *int   `json:"delay_ms"`
			AutoDelay   *bool  `json:"auto_delay"`
		}
		if !decode(w, r, &p) {
			return
		}
		p.DID = strings.TrimSpace(p.DID)
		if !config.IsLocalDID(p.DID) || len(p.DID) > 96 {
			fail(w, 400, errors.New("无效的本机声卡标识"))
			return
		}
		p.AudioDevice = strings.TrimSpace(p.AudioDevice)
		if p.AudioDevice != "" {
			if err := localaudio.ValidateALSADevice(p.AudioDevice); err != nil {
				fail(w, 400, err)
				return
			}
		}
		if p.DLNAName != "" && !validName(strings.TrimSpace(p.DLNAName)) {
			fail(w, 400, errors.New("投送名称需 1–40 个字符且不能包含控制字符"))
			return
		}
		if p.DelayMS != nil && (*p.DelayMS < 0 || *p.DelayMS > 3000) {
			fail(w, 400, errors.New("声卡延迟补偿范围为 0–3000 ms"))
			return
		}
		var savedSpeaker config.Speaker
		err := a.Store.Update(func(s *config.State) error {
			sp, exists := s.Speakers[p.DID]
			if !exists {
				if p.AudioDevice == "" {
					return errors.New("缺少 ALSA 声卡设备地址")
				}
				name := strings.TrimSpace(p.Name)
				if name == "" {
					name = "USB 声卡"
				}
				hw := strings.TrimSpace(p.Hardware)
				if hw == "" {
					if p.AudioBus == "usb" {
						hw = "LOCAL_USB"
					} else {
						hw = "LOCAL_AUDIO"
					}
				}
				sp = config.Speaker{
					DID:         p.DID,
					DeviceID:    p.DID,
					Name:        name,
					DLNAName:    strings.TrimSpace(p.DLNAName),
					Hardware:    hw,
					Type:        "local",
					AudioDevice: p.AudioDevice,
					AudioBus:    strings.TrimSpace(p.AudioBus),
					AutoDelay:   p.AutoDelay == nil && p.DelayMS == nil,
				}
			} else {
				sp.Type = "local"
				if p.AudioDevice != "" {
					sp.AudioDevice = p.AudioDevice
				}
				if strings.TrimSpace(p.Name) != "" {
					sp.Name = strings.TrimSpace(p.Name)
				}
				if strings.TrimSpace(p.AudioBus) != "" {
					sp.AudioBus = strings.TrimSpace(p.AudioBus)
				}
				if strings.TrimSpace(p.Hardware) != "" {
					sp.Hardware = strings.TrimSpace(p.Hardware)
				}
				if p.DLNAName != "" {
					sp.DLNAName = strings.TrimSpace(p.DLNAName)
				}
			}
			sp.Enabled = p.Enabled
			if p.DelayMS != nil {
				sp.DelayMS = *p.DelayMS
			}
			if p.AutoDelay != nil {
				sp.AutoDelay = *p.AutoDelay
			}
			s.Speakers[p.DID] = sp
			savedSpeaker = sp
			return nil
		})
		if err != nil {
			fail(w, 400, err)
			return
		}
		if savedSpeaker.AutoDelay {
			a.Manager.RefreshAutoDelays()
			if updated, ok := a.Store.Snapshot().Speakers[savedSpeaker.DID]; ok {
				savedSpeaker = updated
			}
		} else {
			a.Manager.UpdateLocalSpeakerDelay(savedSpeaker.DID, savedSpeaker.DelayMS)
		}
		a.Manager.Schedule()
		diagnostics.Event("info", "本机声卡", "声卡音箱状态已更新", map[string]string{
			"名称": savedSpeaker.DisplayName(),
			"设备": savedSpeaker.AudioDevice,
			"启用": map[bool]string{true: "是", false: "否"}[savedSpeaker.Enabled],
		})
		jsonOut(w, map[string]any{"ok": true, "speaker": savedSpeaker})
	case r.Method == "DELETE" && strings.HasPrefix(path, "local-audio/"):
		did := strings.TrimPrefix(path, "local-audio/")
		if !config.IsLocalDID(did) {
			fail(w, 400, errors.New("仅可移除本机声卡设备"))
			return
		}
		err := a.Store.Update(func(s *config.State) error {
			if _, ok := s.Speakers[did]; !ok {
				return errors.New("本机声卡设备不存在")
			}
			delete(s.Speakers, did)
			if s.AirPlay2Target == did {
				s.AirPlay2Target = ""
			}
			if s.MiPlayTarget == did {
				s.MiPlayTarget = ""
			}
			filtered := s.MultiRoom.Speakers[:0]
			for _, id := range s.MultiRoom.Speakers {
				if id != did {
					filtered = append(filtered, id)
				}
			}
			s.MultiRoom.Speakers = filtered
			if len(filtered) < 2 {
				s.MultiRoom.Enabled = false
			}
			return nil
		})
		if err != nil {
			fail(w, 404, err)
			return
		}
		a.Manager.Schedule()
		jsonOut(w, map[string]any{"ok": true})
	case r.Method == "POST" && path == "local-audio/test":
		var p struct {
			AudioDevice string `json:"audio_device"`
		}
		if !decode(w, r, &p) {
			return
		}
		dev := strings.TrimSpace(p.AudioDevice)
		if err := localaudio.ValidateALSADevice(dev); err != nil {
			fail(w, 400, err)
			return
		}
		if err := a.Manager.TestLocalAudio(r.Context(), dev); err != nil {
			diagnostics.Event("warn", "本机声卡", "声卡发声测试失败", map[string]string{"设备": dev, "原因": err.Error()})
			fail(w, 400, err)
			return
		}
		diagnostics.Event("info", "本机声卡", "声卡发声测试成功", map[string]string{"设备": dev})
		jsonOut(w, map[string]any{"ok": true, "message": "测试提示音已发送至声卡"})
	case r.Method == "POST" && path == "local-audio/calibrate":
		var p struct {
			DID string `json:"did"`
		}
		if !decode(w, r, &p) {
			return
		}
		did := strings.TrimSpace(p.DID)
		if !config.IsLocalDID(did) {
			fail(w, 400, errors.New("仅支持本机声卡延迟自适应测算"))
			return
		}
		est, err := a.Manager.CalibrateLocalDelay(r.Context(), did)
		if err != nil {
			fail(w, 400, err)
			return
		}
		jsonOut(w, map[string]any{
			"ok":             true,
			"recommended_ms": est.RecommendedMS,
			"method":         est.Method,
			"bitrate_kbps":   est.BitrateKbps,
			"peer_count":     est.PeerCount,
			"detail":         est.Detail,
		})
	default:
		http.NotFound(w, r)
	}
}
