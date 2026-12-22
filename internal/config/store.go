// Package config owns bounded, private, atomically persisted application state.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Speaker struct {
	DID           string `json:"did"`
	DeviceID      string `json:"device_id"`
	Name          string `json:"name"`
	DLNAName      string `json:"dlna_name"`
	Hardware      string `json:"hardware"`
	Type          string `json:"type,omitempty"`
	AudioDevice   string `json:"audio_device,omitempty"`
	AudioBus      string `json:"audio_bus,omitempty"`
	DelayMS       int    `json:"delay_ms,omitempty"`
	AutoDelay     bool   `json:"auto_delay,omitempty"`
	Bitrate       int    `json:"bitrate,omitempty"`
	Enabled       bool   `json:"enabled"`
	Compatibility bool   `json:"compatibility_mode"`
}

func IsLocalDID(did string) bool {
	return strings.HasPrefix(did, "local:")
}

func (s Speaker) IsLocal() bool {
	return s.Type == "local" || IsLocalDID(s.DID)
}

func (s Speaker) DisplayName() string {
	if s.DLNAName != "" {
		return s.DLNAName
	}
	return s.Name
}

type Credentials struct {
	UserID       string `json:"user_id"`
	PassToken    string `json:"pass_token"`
	ServiceToken string `json:"service_token"`
	Security     string `json:"ssecurity"`
	DeviceID     string `json:"device_id"`
	IssuedAt     int64  `json:"issued_at"`
}
type AIConfig struct {
	Enabled         bool     `json:"enabled"`
	BaseURL         string   `json:"base_url"`
	APIKey          string   `json:"api_key"`
	Model           string   `json:"model"`
	SystemPrompt    string   `json:"system_prompt"`
	AutoSpeak       bool     `json:"auto_speak"`
	StreamSpeak     bool     `json:"stream_speak"`
	DefaultSpeaker  string   `json:"default_speaker"`
	VoiceTakeover   bool     `json:"voice_takeover"`
	TriggerPrefixes []string `json:"trigger_prefixes"`
	ExitKeywords    []string `json:"exit_keywords"`
	InterruptPrompt string   `json:"interrupt_prompt"`
	KeepAliveSec    int      `json:"keep_alive_sec"`
	PollSeconds     int      `json:"poll_seconds"`
	IncludeContext  bool     `json:"include_context"`
	TTSMode         string   `json:"tts_mode"` // "xiaoai" | "openai"
	TTSBaseURL      string   `json:"tts_base_url"`
	TTSAPIKey       string   `json:"tts_api_key"`
	TTSModel        string   `json:"tts_model"`
	TTSVoice        string   `json:"tts_voice"`
}

func DefaultAIConfig() AIConfig {
	return AIConfig{
		Enabled:         false,
		BaseURL:         "https://api.deepseek.com",
		Model:           "deepseek-chat",
		SystemPrompt:    "你是接入小爱音箱的 DeepSeek 语音助手。回答准确、自然、口语化，尽量简洁，避免输出冗长 Markdown 符号以便音箱朗读。",
		AutoSpeak:       false,
		StreamSpeak:     true,
		VoiceTakeover:   false,
		TriggerPrefixes: []string{"请问", "问一下", "帮我问", "deepseek"},
		ExitKeywords:    []string{"闭嘴", "停止", "退出对话", "结束对话", "退下"},
		InterruptPrompt: "稍等",
		KeepAliveSec:    45,
		PollSeconds:     1,
		IncludeContext:  true,
		TTSMode:         "xiaoai",
		TTSBaseURL:      "",
		TTSModel:        "tts-1",
		TTSVoice:        "zh-CN-XiaoxiaoNeural",
	}
}

type EQProfile struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Bands []float64 `json:"bands"`
}

type MultiRoomConfig struct {
	Enabled  bool     `json:"enabled"`
	Speakers []string `json:"speakers"`
}

type State struct {
	AutoCheckUpdate bool               `json:"auto_check_update"`
	Alarms          []Alarm            `json:"alarms,omitempty"`
	Version         int                `json:"schema_version"`
	Username        string             `json:"username"`
	PasswordHash    string             `json:"password_hash"`
	Secret          string             `json:"secret"`
	AuthRevision    int                `json:"auth_revision"`
	Hostname        string             `json:"hostname"`
	DLNAPort        int                `json:"dlna_port"`
	AirPlay         bool               `json:"airplay_enabled"`
	AirPlay2         bool               `json:"airplay2_enabled"`
	AirPlay2Port     int                `json:"airplay2_port"`
	AirPlay2Target   string             `json:"airplay2_target"`
	MiPlayEnabled    bool               `json:"miplay_enabled"`
	MiPlayName       string             `json:"miplay_name"`
	MiPlayPort       int                `json:"miplay_port"`
	MiPlayTarget     string             `json:"miplay_target"`
	MiPlayDeviceType string             `json:"miplay_device_type"`
	AutoPlay        bool               `json:"auto_play_on_set_uri"`
	AutoRecover     bool               `json:"auto_restart"`
	DefaultVolume   int                `json:"default_volume"`
	CacheMB         int                `json:"cache_mb"`
	FFmpeg          string             `json:"ffmpeg_path"`
	AudioID         string             `json:"default_audio_id"`
	AudioEQPreset   string             `json:"audio_eq_preset"`
	AudioEQBands    []float64          `json:"audio_eq_bands,omitempty"`
	AudioEQProfiles []EQProfile        `json:"audio_eq_profiles,omitempty"`
	AudioLoudness   bool               `json:"audio_loudness"`
	AudioBitrate    int                `json:"audio_bitrate"`
	MultiRoom       MultiRoomConfig    `json:"multi_room"`
	AI              AIConfig           `json:"ai"`
	Xiaomi          Credentials        `json:"xiaomi"`
	Speakers        map[string]Speaker `json:"speakers"`
}
type Store struct {
	mu    sync.RWMutex
	path  string
	state State
}

func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "miair-plus.json"), state: State{AutoCheckUpdate: true, Version: 1, Secret: Random(32), DLNAPort: 8311, AirPlay2Port: 7000, MiPlayName: "MiAir Plus", MiPlayPort: 8899, MiPlayDeviceType: "speaker", AirPlay: true, AutoPlay: true, AutoRecover: true, DefaultVolume: 40, CacheMB: 32, AudioID: "1582971365183456177", AudioEQPreset: "flat", AudioBitrate: 192, AI: DefaultAIConfig(), Speakers: map[string]Speaker{}}}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err = json.Unmarshal(b, &s.state); err != nil {
			return nil, errors.New("配置文件损坏，请从备份恢复；程序未覆盖原文件")
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(b, &fields) == nil {
			if _, exists := fields["auto_check_update"]; !exists {
				s.state.AutoCheckUpdate = true
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if s.state.Speakers == nil {
		s.state.Speakers = map[string]Speaker{}
	}
	if s.state.AudioEQPreset == "" {
		s.state.AudioEQPreset = "flat"
	}
	if s.state.AudioBitrate == 0 {
		s.state.AudioBitrate = 192
	}
	if s.state.MiPlayPort == 0 {
		s.state.MiPlayPort = 8899
	}
	if strings.TrimSpace(s.state.MiPlayName) == "" {
		s.state.MiPlayName = "MiAir Plus"
	}
	switch s.state.MiPlayDeviceType {
	case "speaker", "display_speaker", "tv":
	default:
		s.state.MiPlayDeviceType = "speaker"
	}
	defAI := DefaultAIConfig()
	if s.state.AI.BaseURL == "" {
		s.state.AI.BaseURL = defAI.BaseURL
	}
	if s.state.AI.Model == "" {
		s.state.AI.Model = defAI.Model
	}
	if s.state.AI.SystemPrompt == "" {
		s.state.AI.SystemPrompt = defAI.SystemPrompt
	}
	if s.state.AI.PollSeconds < 1 || s.state.AI.PollSeconds > 15 {
		s.state.AI.PollSeconds = defAI.PollSeconds
	}
	if s.state.AI.TriggerPrefixes == nil {
		s.state.AI.TriggerPrefixes = defAI.TriggerPrefixes
	}
	if s.state.AI.ExitKeywords == nil {
		s.state.AI.ExitKeywords = defAI.ExitKeywords
	}
	if s.state.AI.TTSMode != "xiaoai" && s.state.AI.TTSMode != "openai" {
		s.state.AI.TTSMode = defAI.TTSMode
	}
	if s.state.AI.TTSModel == "" {
		s.state.AI.TTSModel = defAI.TTSModel
	}
	if s.state.AI.TTSVoice == "" {
		s.state.AI.TTSVoice = defAI.TTSVoice
	}
	if s.state.Secret == "" {
		s.state.Secret = Random(32)
	}
	if s.state.Xiaomi.DeviceID == "" {
		s.state.Xiaomi.DeviceID = Random(16)
	}
	if err = s.Update(func(*State) error { return nil }); err != nil {
		return nil, err
	}
	return s, nil
}
func clone(s State) State {
	result := s
	result.Alarms = append([]Alarm(nil), s.Alarms...)
	result.MultiRoom.Speakers = append([]string(nil), s.MultiRoom.Speakers...)
	result.AudioEQBands = append([]float64(nil), s.AudioEQBands...)
	if len(s.AudioEQProfiles) > 0 {
		result.AudioEQProfiles = make([]EQProfile, len(s.AudioEQProfiles))
		for i, p := range s.AudioEQProfiles {
			p.Bands = append([]float64(nil), p.Bands...)
			result.AudioEQProfiles[i] = p
		}
	}
	result.AI.TriggerPrefixes = append([]string(nil), s.AI.TriggerPrefixes...)
	result.AI.ExitKeywords = append([]string(nil), s.AI.ExitKeywords...)
	result.Speakers = make(map[string]Speaker, len(s.Speakers))
	for k, v := range s.Speakers {
		result.Speakers[k] = v
	}
	return result
}
func (s *Store) Snapshot() State   { s.mu.RLock(); defer s.mu.RUnlock(); return clone(s.state) }
func (s *Store) Directory() string { return filepath.Dir(s.path) }
func (s *Store) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.state)
	if err := fn(&next); err != nil {
		return err
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".config-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.state = next
	return nil
}
