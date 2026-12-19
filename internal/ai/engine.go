package ai

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/diagnostics"
	"github.com/BearHero520/miair-plus/internal/xiaomi"
)

// Turn records a web or voice-takeover DeepSeek Q&A exchange.
type Turn struct {
	ID        string `json:"id"`
	Time      string `json:"time"`
	Source    string `json:"source"` // "web" | "voice"
	Speaker   string `json:"speaker,omitempty"`
	Query     string `json:"query"`
	Reasoning string `json:"reasoning,omitempty"`
	Answer    string `json:"answer"`
	Spoken    bool   `json:"spoken"`
	Error     string `json:"error,omitempty"`
}

type EngineStatus struct {
	Active          bool   `json:"active"`
	SpeakerDID      string `json:"speaker_did,omitempty"`
	SpeakerName     string `json:"speaker_name,omitempty"`
	LastPoll        string `json:"last_poll,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	LastHeardQuery  string `json:"last_heard_query,omitempty"`
	LastHeardTime   string `json:"last_heard_time,omitempty"`
	TriggerCount    int    `json:"trigger_count"`
	KeepAliveActive bool   `json:"keep_alive_active"`
	KeepAliveUntil  string `json:"keep_alive_until,omitempty"`
	RecentTurns     []Turn `json:"recent_turns"`
}

// SpeakerClient abstracts Xiaomi cloud operations so unit tests can mock them.
type SpeakerClient interface {
	Speak(ctx context.Context, s config.Speaker, text string) error
	Play(ctx context.Context, s config.Speaker, uri string) error
	Operation(ctx context.Context, s config.Speaker, action string) error
	LatestConversation(ctx context.Context, s config.Speaker) (xiaomi.ConversationRecord, error)
}

// SpeechSession streams sanitized sentences to a speaker sequentially and supports instant abort.
type SpeechSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	ch     chan string
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	spoken bool
	err    string
}

func (s *SpeechSession) Enqueue(sentence string) {
	sentence = strings.TrimSpace(sentence)
	if sentence == "" {
		return
	}
	select {
	case <-s.ctx.Done():
	case s.ch <- sentence:
	}
}

func (s *SpeechSession) Finish() {
	s.once.Do(func() { close(s.ch) })
}

func (s *SpeechSession) Wait() (bool, string) {
	s.Finish()
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spoken, s.err
}

func (s *SpeechSession) Cancel() {
	s.cancel()
}

type Engine struct {
	store      *config.Store
	client     SpeakerClient
	publishTTS func(mp3 []byte) (string, error)
	http       *http.Client
	wake       chan struct{}

	mu             sync.RWMutex
	active         bool
	speakerDID     string
	speakerName    string
	lastPoll       time.Time
	lastError      string
	lastLoggedErr  string
	lastHeardQuery string
	lastHeardTime  time.Time
	triggerCount   int
	turns          []Turn
	voiceMemory    []Message
	lastSeenTime   map[string]int64
	keepAliveUntil map[string]time.Time
	activeSpeech   *SpeechSession
}

func NewEngine(store *config.Store, client SpeakerClient, publishTTS func([]byte) (string, error)) *Engine {
	return &Engine{
		store:          store,
		client:         client,
		publishTTS:     publishTTS,
		http:           &http.Client{Timeout: 90 * time.Second},
		wake:           make(chan struct{}, 1),
		lastSeenTime:   map[string]int64{},
		keepAliveUntil: map[string]time.Time{},
	}
}

func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) RecordTurn(t Turn) {
	if t.ID == "" {
		t.ID = config.Random(8)
	}
	if t.Time == "" {
		t.Time = time.Now().Format(time.RFC3339)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.turns = append([]Turn{t}, e.turns...)
	if len(e.turns) > 50 {
		e.turns = e.turns[:50]
	}
}

func (e *Engine) ClearHistory() {
	e.mu.Lock()
	e.turns = nil
	e.voiceMemory = nil
	e.keepAliveUntil = map[string]time.Time{}
	e.mu.Unlock()
}

func (e *Engine) cancelActiveSpeech() {
	e.mu.Lock()
	cur := e.activeSpeech
	e.activeSpeech = nil
	e.mu.Unlock()
	if cur != nil {
		cur.Cancel()
	}
}

func (e *Engine) Status() EngineStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()
	turns := make([]Turn, len(e.turns))
	copy(turns, e.turns)
	lastPoll := ""
	if !e.lastPoll.IsZero() {
		lastPoll = e.lastPoll.Format(time.RFC3339)
	}
	keepActive := false
	keepUntil := ""
	if e.speakerDID != "" {
		if until, ok := e.keepAliveUntil[e.speakerDID]; ok && time.Now().Before(until) {
			keepActive = true
			keepUntil = until.Format(time.RFC3339)
		}
	}
	lastHeardTime := ""
	if !e.lastHeardTime.IsZero() {
		lastHeardTime = e.lastHeardTime.Format(time.RFC3339)
	}
	return EngineStatus{
		Active:          e.active,
		SpeakerDID:      e.speakerDID,
		SpeakerName:     e.speakerName,
		LastPoll:        lastPoll,
		LastError:       e.lastError,
		LastHeardQuery:  e.lastHeardQuery,
		LastHeardTime:   lastHeardTime,
		TriggerCount:    e.triggerCount,
		KeepAliveActive: keepActive,
		KeepAliveUntil:  keepUntil,
		RecentTurns:     turns,
	}
}

func resolveSpeaker(st config.State, preferred string) (config.Speaker, bool) {
	if preferred != "" {
		if sp, ok := st.Speakers[preferred]; ok && sp.Enabled {
			return sp, true
		}
	}
	if st.AI.DefaultSpeaker != "" {
		if sp, ok := st.Speakers[st.AI.DefaultSpeaker]; ok && sp.Enabled {
			return sp, true
		}
	}
	ids := make([]string, 0, len(st.Speakers))
	for did, sp := range st.Speakers {
		if sp.Enabled {
			ids = append(ids, did)
		}
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return config.Speaker{}, false
	}
	return st.Speakers[ids[0]], true
}

func (e *Engine) ResolveSpeaker(preferred string) (config.Speaker, bool) {
	return resolveSpeaker(e.store.Snapshot(), preferred)
}

// speakChunk dispatches one sanitized text chunk via OpenAI-compatible TTS + LAN audio URL
// (falling back cleanly to XiaoAI native TTS if custom TTS fails or is disabled).
func (e *Engine) speakChunk(ctx context.Context, cfg config.AIConfig, sp config.Speaker, text string) error {
	if cfg.TTSMode == "openai" && strings.TrimSpace(cfg.TTSBaseURL) != "" && e.publishTTS != nil {
		mp3, err := SynthesizeSpeech(ctx, e.http, cfg, text)
		if err == nil {
			if audioURL, pErr := e.publishTTS(mp3); pErr == nil && audioURL != "" {
				if playErr := e.client.Play(ctx, sp, audioURL); playErr == nil {
					return nil
				} else {
					diagnostics.Event("warn", "DeepSeek", "自定义音色播放失败，已回退小爱原生朗读", map[string]string{"原因": playErr.Error()})
				}
			}
		} else if ctx.Err() == nil {
			diagnostics.Event("warn", "DeepSeek", "自定义 TTS 合成失败，已回退小爱原生朗读", map[string]string{"原因": err.Error()})
		}
	}
	return e.client.Speak(ctx, sp, text)
}

// StartSpeechSession opens a preemptible sequential speech queue for streaming sentences.
func (e *Engine) StartSpeechSession(parent context.Context, speakerDID string) (*SpeechSession, string, error) {
	if e.client == nil {
		return nil, "", errors.New("小米客户端未就绪")
	}
	st := e.store.Snapshot()
	sp, ok := resolveSpeaker(st, speakerDID)
	if !ok {
		return nil, "", errors.New("请先启用至少一台小爱音箱")
	}
	e.cancelActiveSpeech()

	ctx, cancel := context.WithCancel(parent)
	sess := &SpeechSession{
		ctx:    ctx,
		cancel: cancel,
		ch:     make(chan string, 32),
		done:   make(chan struct{}),
	}
	e.mu.Lock()
	e.activeSpeech = sess
	e.mu.Unlock()

	cfg := st.AI
	go func() {
		defer close(sess.done)
		defer cancel()
		first := true
		for {
			select {
			case <-ctx.Done():
				return
			case sentence, ok := <-sess.ch:
				if !ok {
					return
				}
				if !first {
					// Pacing gap handled right after previous sentence finished below.
				}
				first = false
				callCtx, callCancel := context.WithTimeout(ctx, 18*time.Second)
				err := e.speakChunk(callCtx, cfg, sp, sentence)
				callCancel()
				if err != nil {
					if ctx.Err() == nil {
						sess.mu.Lock()
						sess.err = err.Error()
						sess.mu.Unlock()
					}
					return
				}
				sess.mu.Lock()
				sess.spoken = true
				sess.mu.Unlock()

				// Wait estimated speaking duration before sending next chunk if more sentences follow.
				// Peek/wait cleanly so the final sentence doesn't hold the HTTP response unnecessarily
				// once the producer closes the channel, while still pacing multi-sentence streams.
				pace := EstimateSpeechDuration(sentence)
				timer := time.NewTimer(pace)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case nextSentence, ok := <-sess.ch:
					if !ok {
						timer.Stop()
						return
					}
					// Wait for current sentence to finish before playing nextSentence.
					select {
					case <-ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
					// Play the prefetched nextSentence in a loop cleanly via recursion-free pushback?
					// Wait inline right here so ordering stays exact!
					for {
						c2, cancel2 := context.WithTimeout(ctx, 18*time.Second)
						e2 := e.speakChunk(c2, cfg, sp, nextSentence)
						cancel2()
						if e2 != nil {
							if ctx.Err() == nil {
								sess.mu.Lock()
								sess.err = e2.Error()
								sess.mu.Unlock()
							}
							return
						}
						t2 := time.NewTimer(EstimateSpeechDuration(nextSentence))
						select {
						case <-ctx.Done():
							t2.Stop()
							return
						case ns, more := <-sess.ch:
							if !more {
								t2.Stop()
								return
							}
							select {
							case <-ctx.Done():
								t2.Stop()
								return
							case <-t2.C:
							}
							nextSentence = ns
						case <-t2.C:
							goto nextLoop
						}
					}
				case <-timer.C:
				}
			nextLoop:
			}
		}
	}()

	return sess, sp.DisplayName(), nil
}

// Run supervises Tier 2 XiaoAI voice takeover polling. Zero network activity when disabled.
func (e *Engine) Run(ctx context.Context) {
	backoff := time.Duration(0)
	for {
		st := e.store.Snapshot()
		aiCfg := st.AI
		sp, hasSpeaker := resolveSpeaker(st, aiCfg.DefaultSpeaker)
		ready := aiCfg.Enabled && aiCfg.VoiceTakeover && strings.TrimSpace(aiCfg.APIKey) != "" && st.Xiaomi.ServiceToken != "" && hasSpeaker && e.client != nil

		if !ready {
			e.mu.Lock()
			e.active = false
			e.speakerDID = ""
			e.speakerName = ""
			if aiCfg.Enabled && aiCfg.VoiceTakeover {
				switch {
				case strings.TrimSpace(aiCfg.APIKey) == "":
					e.lastError = "未配置 DeepSeek API Key"
				case st.Xiaomi.ServiceToken == "":
					e.lastError = "小米账号未连接"
				case !hasSpeaker:
					e.lastError = "没有已启用的音箱"
				}
			} else {
				e.lastError = ""
			}
			e.mu.Unlock()
			backoff = 0
			select {
			case <-ctx.Done():
				return
			case <-e.wake:
			case <-time.After(10 * time.Second):
			}
			continue
		}

		e.mu.Lock()
		e.active = true
		e.speakerDID = sp.DID
		e.speakerName = sp.DisplayName()
		e.mu.Unlock()

		if err := e.pollOnce(ctx, aiCfg, sp); err != nil {
			if ctx.Err() != nil {
				return
			}
			errMsg := err.Error()
			e.mu.Lock()
			e.lastError = errMsg
			shouldLog := e.lastLoggedErr != errMsg
			e.lastLoggedErr = errMsg
			e.mu.Unlock()
			if shouldLog {
				diagnostics.Event("warn", "DeepSeek", "小爱语音轮询异常", map[string]string{"音箱": sp.DisplayName(), "原因": errMsg})
			}
			if backoff == 0 {
				backoff = 3 * time.Second
			} else if backoff < 30*time.Second {
				backoff *= 2
			}
		} else {
			e.mu.Lock()
			e.lastError = ""
			e.lastLoggedErr = ""
			e.mu.Unlock()
			backoff = 0
		}

		wait := time.Duration(aiCfg.PollSeconds) * time.Second
		if wait < time.Second {
			wait = time.Second
		}
		if backoff > wait {
			wait = backoff
		}
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-time.After(wait):
		}
	}
}

func (e *Engine) pollOnce(ctx context.Context, cfg config.AIConfig, sp config.Speaker) error {
	pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	rec, err := e.client.LatestConversation(pollCtx, sp)
	cancel()

	e.mu.Lock()
	e.lastPoll = time.Now()
	e.mu.Unlock()

	if err != nil {
		return err
	}
	if rec.Time == 0 || rec.Query == "" {
		return nil
	}

	e.mu.Lock()
	e.lastHeardQuery = rec.Query
	e.lastHeardTime = time.UnixMilli(rec.Time)
	prev, initialized := e.lastSeenTime[sp.DID]
	if !initialized {
		// Baseline existing history on startup so historical utterances never replay.
		e.lastSeenTime[sp.DID] = rec.Time
		e.mu.Unlock()
		return nil
	}
	if rec.Time <= prev {
		e.mu.Unlock()
		return nil
	}
	e.lastSeenTime[sp.DID] = rec.Time
	keepUntil := e.keepAliveUntil[sp.DID]
	e.mu.Unlock()

	// 1. Check voice exit / stop keywords first so user can interrupt anytime.
	if MatchExit(rec.Query, cfg.ExitKeywords) {
		e.cancelActiveSpeech()
		e.mu.Lock()
		delete(e.keepAliveUntil, sp.DID)
		e.mu.Unlock()
		stopCtx, stopCancel := context.WithTimeout(ctx, 4*time.Second)
		_ = e.client.Operation(stopCtx, sp, "pause")
		stopCancel()
		diagnostics.Event("info", "DeepSeek", "收到语音停止/退出指令，已中止播报并结束连续对话", map[string]string{"音箱": sp.DisplayName(), "指令": rec.Query})
		return nil
	}

	// 2. Match trigger prefix OR accept directly when inside Keep-Alive continuous conversation window.
	question, matched := MatchTrigger(rec.Query, cfg.TriggerPrefixes)
	inKeepAlive := cfg.KeepAliveSec > 0 && time.Now().Before(keepUntil)
	if !matched {
		if !inKeepAlive {
			return nil
		}
		question = strings.TrimSpace(rec.Query)
	}

	// Refresh Keep-Alive continuous conversation window.
	if cfg.KeepAliveSec > 0 {
		e.mu.Lock()
		e.keepAliveUntil[sp.DID] = time.Now().Add(time.Duration(cfg.KeepAliveSec) * time.Second)
		e.mu.Unlock()
	}

	diagnostics.Event("info", "DeepSeek", "命中音箱语音问答", map[string]string{"音箱": sp.DisplayName(), "问题": question, "连续对话": map[bool]string{true: "是", false: "否"}[inKeepAlive]})

	// 3. Preempt XiaoAI's native reply (pause + optional short mibrain override prompt).
	e.cancelActiveSpeech()
	preemptCtx, preemptCancel := context.WithTimeout(ctx, 3*time.Second)
	_ = e.client.Operation(preemptCtx, sp, "pause")
	if prompt := strings.TrimSpace(cfg.InterruptPrompt); prompt != "" {
		_ = e.client.Speak(preemptCtx, sp, prompt)
	}
	preemptCancel()

	sysPrompt := strings.TrimSpace(cfg.SystemPrompt)
	if sysPrompt == "" {
		sysPrompt = config.DefaultAIConfig().SystemPrompt
	}

	e.mu.RLock()
	msgs := make([]Message, 0, len(e.voiceMemory)+2)
	msgs = append(msgs, Message{Role: "system", Content: sysPrompt})
	msgs = append(msgs, e.voiceMemory...)
	msgs = append(msgs, Message{Role: "user", Content: question})
	e.mu.RUnlock()

	// 4. Stream sentences directly to speaker as DeepSeek generates when StreamSpeak is enabled.
	var sess *SpeechSession
	var splitter SentenceBuffer
	if cfg.StreamSpeak {
		if s, _, sErr := e.StartSpeechSession(ctx, sp.DID); sErr == nil {
			sess = s
		}
	}

	chatCtx, chatCancel := context.WithTimeout(ctx, 50*time.Second)
	answer, reasoning, err := ChatStream(chatCtx, e.http, cfg, msgs, func(chunk StreamChunk) {
		if sess != nil && chunk.Delta != "" {
			for _, sentence := range splitter.Push(chunk.Delta) {
				sess.Enqueue(sentence)
			}
		}
	})
	chatCancel()

	turn := Turn{
		Source:    "voice",
		Speaker:   sp.DisplayName(),
		Query:     question,
		Reasoning: reasoning,
		Answer:    answer,
	}
	if err != nil {
		if sess != nil {
			sess.Cancel()
		}
		turn.Error = err.Error()
		e.RecordTurn(turn)
		diagnostics.Event("error", "DeepSeek", "语音问答请求失败", map[string]string{"原因": err.Error()})
		return err
	}

	if sess != nil {
		if tail := splitter.Flush(); tail != "" {
			sess.Enqueue(tail)
		}
		spoken, sErr := sess.Wait()
		turn.Spoken = spoken
		if sErr != "" {
			turn.Error = "音箱播报失败: " + sErr
		}
	} else {
		spoken := SanitizeForSpeech(answer)
		if spoken != "" {
			speakCtx, speakCancel := context.WithTimeout(ctx, 18*time.Second)
			if sErr := e.speakChunk(speakCtx, cfg, sp, spoken); sErr != nil {
				turn.Error = "音箱播报失败: " + sErr.Error()
			} else {
				turn.Spoken = true
			}
			speakCancel()
		}
	}

	// Refresh Keep-Alive timer again after finishing response so user has the full window to follow up.
	if cfg.KeepAliveSec > 0 {
		e.mu.Lock()
		e.keepAliveUntil[sp.DID] = time.Now().Add(time.Duration(cfg.KeepAliveSec) * time.Second)
		e.mu.Unlock()
	}

	e.mu.Lock()
	e.triggerCount++
	e.voiceMemory = append(e.voiceMemory, Message{Role: "user", Content: question}, Message{Role: "assistant", Content: answer})
	if len(e.voiceMemory) > 12 {
		e.voiceMemory = e.voiceMemory[len(e.voiceMemory)-12:]
	}
	e.mu.Unlock()

	e.RecordTurn(turn)
	diagnostics.Event("info", "DeepSeek", "已完成语音问答播报", map[string]string{"音箱": sp.DisplayName()})
	return nil
}

// SpeakAnswer sanitizes and speaks text on the specified or default speaker (using custom TTS if configured).
func (e *Engine) SpeakAnswer(ctx context.Context, speakerDID, text string) (string, error) {
	if e.client == nil {
		return "", errors.New("小米客户端未就绪")
	}
	st := e.store.Snapshot()
	sp, ok := resolveSpeaker(st, speakerDID)
	if !ok {
		return "", errors.New("请先启用至少一台小爱音箱")
	}
	cleaned := SanitizeForSpeech(text)
	if cleaned == "" {
		return "", errors.New("没有可朗读的内容")
	}
	e.cancelActiveSpeech()
	if err := e.speakChunk(ctx, st.AI, sp, cleaned); err != nil {
		return sp.DisplayName(), err
	}
	return sp.DisplayName(), nil
}

// StopSpeaker cancels any active speech queue and pauses the target speaker.
func (e *Engine) StopSpeaker(ctx context.Context, speakerDID string) error {
	e.cancelActiveSpeech()
	if e.client == nil {
		return errors.New("小米客户端未就绪")
	}
	sp, ok := e.ResolveSpeaker(speakerDID)
	if !ok {
		return errors.New("未找到目标音箱")
	}
	e.mu.Lock()
	delete(e.keepAliveUntil, sp.DID)
	e.mu.Unlock()
	return e.client.Operation(ctx, sp, "pause")
}
