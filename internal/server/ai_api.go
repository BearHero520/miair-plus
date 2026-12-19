package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/BearHero520/miair-plus/internal/ai"
	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/diagnostics"
)

func (a *API) aiAPI(w http.ResponseWriter, r *http.Request, path string) {
	switch r.Method + " " + path {
	case "GET ai/config":
		a.aiGetConfig(w)
	case "POST ai/config":
		a.aiSaveConfig(w, r)
	case "POST ai/models":
		a.aiListModels(w, r)
	case "POST ai/chat":
		a.aiChat(w, r)
	case "POST ai/speak":
		a.aiSpeak(w, r)
	case "POST ai/stop":
		a.aiStop(w, r)
	case "DELETE ai/history":
		a.Manager.aiEngine.ClearHistory()
		jsonOut(w, map[string]any{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func (a *API) aiGetConfig(w http.ResponseWriter) {
	st := a.Store.Snapshot()
	cfg := st.AI
	jsonOut(w, map[string]any{
		"enabled":            cfg.Enabled,
		"base_url":           cfg.BaseURL,
		"has_api_key":        strings.TrimSpace(cfg.APIKey) != "",
		"api_key_masked":     ai.MaskAPIKey(cfg.APIKey),
		"model":              cfg.Model,
		"system_prompt":      cfg.SystemPrompt,
		"auto_speak":         cfg.AutoSpeak,
		"stream_speak":       cfg.StreamSpeak,
		"default_speaker":    cfg.DefaultSpeaker,
		"voice_takeover":     cfg.VoiceTakeover,
		"trigger_prefixes":   cfg.TriggerPrefixes,
		"exit_keywords":      cfg.ExitKeywords,
		"interrupt_prompt":   cfg.InterruptPrompt,
		"keep_alive_sec":     cfg.KeepAliveSec,
		"poll_seconds":       cfg.PollSeconds,
		"include_context":    cfg.IncludeContext,
		"tts_mode":           cfg.TTSMode,
		"tts_base_url":       cfg.TTSBaseURL,
		"has_tts_api_key":    strings.TrimSpace(cfg.TTSAPIKey) != "",
		"tts_api_key_masked": ai.MaskAPIKey(cfg.TTSAPIKey),
		"tts_model":          cfg.TTSModel,
		"tts_voice":          cfg.TTSVoice,
		"status":             a.Manager.aiEngine.Status(),
	})
}

func (a *API) aiSaveConfig(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Enabled         *bool     `json:"enabled"`
		BaseURL         *string   `json:"base_url"`
		APIKey          *string   `json:"api_key"`
		ClearAPIKey     bool      `json:"clear_api_key"`
		Model           *string   `json:"model"`
		SystemPrompt    *string   `json:"system_prompt"`
		AutoSpeak       *bool     `json:"auto_speak"`
		StreamSpeak     *bool     `json:"stream_speak"`
		DefaultSpeaker  *string   `json:"default_speaker"`
		VoiceTakeover   *bool     `json:"voice_takeover"`
		TriggerPrefixes *[]string `json:"trigger_prefixes"`
		ExitKeywords    *[]string `json:"exit_keywords"`
		InterruptPrompt *string   `json:"interrupt_prompt"`
		KeepAliveSec    *int      `json:"keep_alive_sec"`
		PollSeconds     *int      `json:"poll_seconds"`
		IncludeContext  *bool     `json:"include_context"`
		TTSMode         *string   `json:"tts_mode"`
		TTSBaseURL      *string   `json:"tts_base_url"`
		TTSAPIKey       *string   `json:"tts_api_key"`
		ClearTTSAPIKey  bool      `json:"clear_tts_api_key"`
		TTSModel        *string   `json:"tts_model"`
		TTSVoice        *string   `json:"tts_voice"`
	}
	if !decode(w, r, &p) {
		return
	}
	err := a.Store.Update(func(s *config.State) error {
		if p.Enabled != nil {
			s.AI.Enabled = *p.Enabled
		}
		if p.BaseURL != nil {
			cleanURL, err := ai.ValidateBaseURL(*p.BaseURL)
			if err != nil {
				return err
			}
			s.AI.BaseURL = cleanURL
		}
		if p.ClearAPIKey {
			s.AI.APIKey = ""
		} else if p.APIKey != nil && strings.TrimSpace(*p.APIKey) != "" {
			key := strings.TrimSpace(*p.APIKey)
			if len(key) > 512 {
				return errors.New("API Key 过长")
			}
			s.AI.APIKey = key
		}
		if p.Model != nil {
			m := strings.TrimSpace(*p.Model)
			if len(m) > 128 {
				return errors.New("模型名称过长")
			}
			if m == "" {
				m = "deepseek-chat"
			}
			s.AI.Model = m
		}
		if p.SystemPrompt != nil {
			sp := strings.TrimSpace(*p.SystemPrompt)
			if len(sp) > 4000 {
				return errors.New("系统提示词不能超过 4000 字节")
			}
			s.AI.SystemPrompt = sp
		}
		if p.AutoSpeak != nil {
			s.AI.AutoSpeak = *p.AutoSpeak
		}
		if p.StreamSpeak != nil {
			s.AI.StreamSpeak = *p.StreamSpeak
		}
		if p.DefaultSpeaker != nil {
			if *p.DefaultSpeaker != "" {
				if _, ok := s.Speakers[*p.DefaultSpeaker]; !ok {
					return errors.New("默认播报音箱不存在")
				}
			}
			s.AI.DefaultSpeaker = *p.DefaultSpeaker
		}
		if p.VoiceTakeover != nil {
			s.AI.VoiceTakeover = *p.VoiceTakeover
		}
		if p.TriggerPrefixes != nil {
			cleaned := make([]string, 0, len(*p.TriggerPrefixes))
			for _, raw := range *p.TriggerPrefixes {
				v := strings.TrimSpace(raw)
				if v != "" && len(cleaned) < 12 {
					cleaned = append(cleaned, v)
				}
			}
			s.AI.TriggerPrefixes = cleaned
		}
		if p.ExitKeywords != nil {
			cleaned := make([]string, 0, len(*p.ExitKeywords))
			for _, raw := range *p.ExitKeywords {
				v := strings.TrimSpace(raw)
				if v != "" && len(cleaned) < 12 {
					cleaned = append(cleaned, v)
				}
			}
			s.AI.ExitKeywords = cleaned
		}
		if p.InterruptPrompt != nil {
			v := strings.TrimSpace(*p.InterruptPrompt)
			if len(v) > 64 {
				return errors.New("抢占打断短语过长")
			}
			s.AI.InterruptPrompt = v
		}
		if p.KeepAliveSec != nil {
			if *p.KeepAliveSec < 0 || *p.KeepAliveSec > 180 {
				return errors.New("连续对话保持时间需在 0 至 180 秒之间")
			}
			s.AI.KeepAliveSec = *p.KeepAliveSec
		}
		if p.PollSeconds != nil {
			if *p.PollSeconds < 1 || *p.PollSeconds > 15 {
				return errors.New("轮询间隔需在 1 至 15 秒之间")
			}
			s.AI.PollSeconds = *p.PollSeconds
		}
		if p.IncludeContext != nil {
			s.AI.IncludeContext = *p.IncludeContext
		}
		if p.TTSMode != nil {
			if *p.TTSMode != "xiaoai" && *p.TTSMode != "openai" {
				return errors.New("不支持的播报音色模式")
			}
			s.AI.TTSMode = *p.TTSMode
		}
		if p.TTSBaseURL != nil {
			raw := strings.TrimSpace(*p.TTSBaseURL)
			if raw == "" {
				s.AI.TTSBaseURL = ""
			} else {
				cleanURL, err := ai.ValidateBaseURL(raw)
				if err != nil {
					return errors.New("自定义 TTS 地址需为有效的 http 或 https 地址")
				}
				s.AI.TTSBaseURL = cleanURL
			}
		}
		if p.ClearTTSAPIKey {
			s.AI.TTSAPIKey = ""
		} else if p.TTSAPIKey != nil && strings.TrimSpace(*p.TTSAPIKey) != "" {
			key := strings.TrimSpace(*p.TTSAPIKey)
			if len(key) > 512 {
				return errors.New("TTS API Key 过长")
			}
			s.AI.TTSAPIKey = key
		}
		if p.TTSModel != nil {
			m := strings.TrimSpace(*p.TTSModel)
			if len(m) > 128 {
				return errors.New("TTS 模型名过长")
			}
			s.AI.TTSModel = m
		}
		if p.TTSVoice != nil {
			v := strings.TrimSpace(*p.TTSVoice)
			if len(v) > 128 {
				return errors.New("TTS 音色名过长")
			}
			s.AI.TTSVoice = v
		}
		return nil
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	a.Manager.aiEngine.Wake()
	diagnostics.Event("info", "DeepSeek", "实验性 AI 问答配置已更新", nil)
	a.aiGetConfig(w)
}

func (a *API) aiListModels(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
	}
	if r.ContentLength > 0 {
		if !decode(w, r, &req) {
			return
		}
	}
	st := a.Store.Snapshot()
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		baseURL = st.AI.BaseURL
	}
	cleanURL, err := ai.ValidateBaseURL(baseURL)
	if err != nil {
		fail(w, 400, err)
		return
	}
	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" {
		apiKey = st.AI.APIKey
	}
	models, err := ai.ListModels(r.Context(), nil, cleanURL, apiKey)
	if err != nil {
		diagnostics.Event("warn", "DeepSeek", "模型列表获取失败", map[string]string{"接口": cleanURL, "原因": err.Error()})
		fail(w, 400, err)
		return
	}
	diagnostics.Event("info", "DeepSeek", "已获取模型列表", map[string]string{"接口": cleanURL, "数量": fmt.Sprintf("%d", len(models))})
	jsonOut(w, map[string]any{"models": models})
}

func (a *API) buildContextSummary() string {
	host, port, count, running, codec := a.Manager.Info()
	ap2Running, ap2Err := a.Manager.AirPlay2Info()
	proc := a.Manager.AudioProcess()
	snaps := a.Manager.Snapshots()
	var b strings.Builder
	b.WriteString("\n\n【当前 MiAir Plus 设备实时状态，仅在用户询问设备或排查问题时参考】\n")
	fmt.Fprintf(&b, "- 投送服务: 运行=%v, NAS地址=%s:%d, 已启用音箱数=%d, FFmpeg可用=%v\n", running, host, port, count, codec)
	fmt.Fprintf(&b, "- AirPlay 2: 运行=%v, 异常=%s\n", ap2Running, ap2Err)
	fmt.Fprintf(&b, "- 音频处理: EQ预设=%s, 动态响度=%v, 转码码率=%dk\n", proc.EQPreset, proc.Loudness, proc.Bitrate)
	for _, s := range snaps {
		if !s.Enabled {
			continue
		}
		fmt.Fprintf(&b, "- 音箱「%s」(%s): 状态=%s, AirPlay活跃=%v\n", s.DLNAName, s.Hardware, s.State, s.AirPlay)
	}
	return b.String()
}

func (a *API) aiChat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Messages       []ai.Message `json:"messages"`
		Model          string       `json:"model"`
		SpeakerDID     string       `json:"speaker_did"`
		AutoSpeak      *bool        `json:"auto_speak"`
		IncludeContext *bool        `json:"include_context"`
	}
	if !decode(w, r, &req) {
		return
	}
	if len(req.Messages) == 0 || len(req.Messages) > 40 {
		fail(w, 400, errors.New("消息列表不能为空且最多 40 条"))
		return
	}

	st := a.Store.Snapshot()
	cfg := st.AI
	if !cfg.Enabled {
		fail(w, 400, errors.New("请先开启「实验性 DeepSeek 问答」总开关"))
		return
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		fail(w, 400, errors.New("请先填写 DeepSeek API Key"))
		return
	}
	if strings.TrimSpace(req.Model) != "" {
		cfg.Model = strings.TrimSpace(req.Model)
	}

	includeCtx := cfg.IncludeContext
	if req.IncludeContext != nil {
		includeCtx = *req.IncludeContext
	}
	autoSpeak := cfg.AutoSpeak
	if req.AutoSpeak != nil {
		autoSpeak = *req.AutoSpeak
	}

	sysPrompt := strings.TrimSpace(cfg.SystemPrompt)
	if sysPrompt == "" {
		sysPrompt = config.DefaultAIConfig().SystemPrompt
	}
	if includeCtx {
		sysPrompt += a.buildContextSummary()
	}

	msgs := make([]ai.Message, 0, len(req.Messages)+1)
	msgs = append(msgs, ai.Message{Role: "system", Content: sysPrompt})
	lastUserQuery := ""
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		if m.Role == "user" {
			lastUserQuery = content
		}
		msgs = append(msgs, ai.Message{Role: m.Role, Content: content})
	}
	if lastUserQuery == "" {
		fail(w, 400, errors.New("请输入提问内容"))
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, errors.New("当前连接不支持流式输出"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	sendEvent := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	// Immediately flush connection acknowledgment so reverse proxies (fnOS gateway/nginx)
	// open the stream right away and the UI confirms backend dispatch.
	startedAt := time.Now()
	sendEvent(map[string]any{"status": "connecting", "model": cfg.Model})
	diagnostics.Event("info", "DeepSeek", "发起网页问答请求", map[string]string{
		"模型": cfg.Model,
		"接口": cfg.BaseURL,
		"问题": truncateRunes(lastUserQuery, 48),
	})

	var sess *ai.SpeechSession
	var splitter ai.SentenceBuffer
	speakerName := ""
	speakErr := ""
	if autoSpeak && cfg.StreamSpeak {
		if s, name, sErr := a.Manager.aiEngine.StartSpeechSession(a.ctx, req.SpeakerDID); sErr == nil {
			sess = s
			speakerName = name
		} else {
			speakErr = sErr.Error()
		}
	}

	answer, reasoning, err := ai.ChatStream(r.Context(), nil, cfg, msgs, func(chunk ai.StreamChunk) {
		sendEvent(chunk)
		if sess != nil && chunk.Delta != "" {
			for _, sentence := range splitter.Push(chunk.Delta) {
				sess.Enqueue(sentence)
			}
		}
	})
	if err != nil {
		if sess != nil {
			sess.Cancel()
		}
		a.Manager.aiEngine.RecordTurn(ai.Turn{Source: "web", Query: lastUserQuery, Error: err.Error()})
		diagnostics.Event("error", "DeepSeek", "网页问答调用失败", map[string]string{
			"模型": cfg.Model,
			"耗时": fmt.Sprintf("%d ms", time.Since(startedAt).Milliseconds()),
			"原因": err.Error(),
		})
		sendEvent(map[string]any{"error": err.Error(), "done": true})
		return
	}

	spoken := false
	if sess != nil {
		if tail := splitter.Flush(); tail != "" {
			sess.Enqueue(tail)
		}
		sess.Finish()
		spoken = true
	} else if autoSpeak && strings.TrimSpace(answer) != "" {
		speakCtx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		name, sErr := a.Manager.aiEngine.SpeakAnswer(speakCtx, req.SpeakerDID, answer)
		cancel()
		speakerName = name
		if sErr != nil {
			speakErr = sErr.Error()
		} else {
			spoken = true
		}
	}

	a.Manager.aiEngine.RecordTurn(ai.Turn{
		Source:    "web",
		Speaker:   speakerName,
		Query:     lastUserQuery,
		Reasoning: reasoning,
		Answer:    answer,
		Spoken:    spoken,
		Error:     speakErr,
	})
	diagnostics.Event("info", "DeepSeek", "网页问答已完成", map[string]string{
		"模型": cfg.Model,
		"耗时": fmt.Sprintf("%d ms", time.Since(startedAt).Milliseconds()),
		"字数": fmt.Sprintf("%d", len([]rune(answer))),
		"朗读": map[bool]string{true: "已推送", false: "未朗读"}[spoken],
	})

	sendEvent(map[string]any{
		"done":         true,
		"spoken":       spoken,
		"speaker_name": speakerName,
		"speak_error":  speakErr,
	})
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "…"
}

func (a *API) aiSpeak(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SpeakerDID string `json:"speaker_did"`
		Text       string `json:"text"`
	}
	if !decode(w, r, &req) {
		return
	}
	name, err := a.Manager.aiEngine.SpeakAnswer(r.Context(), req.SpeakerDID, req.Text)
	if err != nil {
		diagnostics.Event("warn", "DeepSeek", "手动朗读推送失败", map[string]string{"音箱": name, "原因": err.Error()})
		fail(w, 400, err)
		return
	}
	diagnostics.Event("info", "DeepSeek", "已推送回复至音箱朗读", map[string]string{"音箱": name})
	jsonOut(w, map[string]any{"ok": true, "speaker_name": name, "message": "已发送至 " + name + " 朗读"})
}

func (a *API) aiStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SpeakerDID string `json:"speaker_did"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := a.Manager.aiEngine.StopSpeaker(r.Context(), req.SpeakerDID); err != nil {
		diagnostics.Event("warn", "DeepSeek", "停止音箱播报失败", map[string]string{"原因": err.Error()})
		fail(w, 400, err)
		return
	}
	diagnostics.Event("info", "DeepSeek", "已手动停止音箱播报", nil)
	jsonOut(w, map[string]any{"ok": true, "message": "已发送停止播报指令"})
}
