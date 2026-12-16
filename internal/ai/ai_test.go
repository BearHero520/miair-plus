package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/xiaomi"
)

func TestBuildEndpointURL(t *testing.T) {
	cases := map[string]string{
		"":                                            "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com":                    "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/":                   "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/v1":                 "https://api.deepseek.com/v1/chat/completions",
		"http://192.168.1.2:11434/v1/chat/completions": "http://192.168.1.2:11434/v1/chat/completions",
	}
	for in, want := range cases {
		if got := BuildEndpointURL(in); got != want {
			t.Fatalf("BuildEndpointURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeForSpeech(t *testing.T) {
	raw := "## 结论\n**今天天气**很好，建议出门。详见 [预报](https://example.com) 和 `go test`。\n```go\nfmt.Println(1)\n```"
	got := SanitizeForSpeech(raw)
	for _, forbidden := range []string{"**", "##", "`", "https://", "Println"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("expected sanitized speech without %q, got %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "今天天气") || !strings.Contains(got, "预报") {
		t.Fatalf("unexpected sanitized speech: %q", got)
	}
}

func TestMatchTrigger(t *testing.T) {
	prefixes := []string{"请问", "DeepSeek"}
	if q, ok := MatchTrigger("请问今天适合跑步吗", prefixes); !ok || q != "今天适合跑步吗" {
		t.Fatalf("unexpected match: %q %v", q, ok)
	}
	if q, ok := MatchTrigger("deepseek，讲个笑话", prefixes); !ok || q != "讲个笑话" {
		t.Fatalf("unexpected case-insensitive match: %q %v", q, ok)
	}
	if _, ok := MatchTrigger("播放周杰伦的歌", prefixes); ok {
		t.Fatal("should not match unrelated query")
	}
}

func TestListModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-models" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"id":"deepseek-chat"},{"id":"deepseek-reasoner"}]}`)
	}))
	defer srv.Close()

	models, err := ListModels(context.Background(), srv.Client(), srv.URL, "sk-models")
	if err != nil {
		t.Fatalf("ListModels error: %v", err)
	}
	if len(models) != 2 || models[0] != "deepseek-chat" || models[1] != "deepseek-reasoner" {
		t.Fatalf("unexpected models: %v", models)
	}
}

func TestChatStreamSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test-123" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"先思考一下\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"你好，\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"我是 DeepSeek。\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	var deltas, reasons []string
	ans, reas, err := ChatStream(context.Background(), srv.Client(), config.AIConfig{
		BaseURL: srv.URL,
		APIKey:  "sk-test-123",
		Model:   "deepseek-reasoner",
	}, []Message{{Role: "user", Content: "hi"}}, func(c StreamChunk) {
		if c.Delta != "" {
			deltas = append(deltas, c.Delta)
		}
		if c.Reasoning != "" {
			reasons = append(reasons, c.Reasoning)
		}
	})
	if err != nil {
		t.Fatalf("ChatStream error: %v", err)
	}
	if ans != "你好，我是 DeepSeek。" || reas != "先思考一下" {
		t.Fatalf("got ans=%q reas=%q", ans, reas)
	}
	if len(deltas) != 2 || len(reasons) != 1 {
		t.Fatalf("unexpected chunk counts: %v %v", deltas, reasons)
	}
}

type fakeSpeakerClient struct {
	mu      sync.Mutex
	rec     xiaomi.ConversationRecord
	spoken  []string
	played  []string
	paused  int
}

func (f *fakeSpeakerClient) Speak(_ context.Context, _ config.Speaker, text string) error {
	f.mu.Lock()
	f.spoken = append(f.spoken, text)
	f.mu.Unlock()
	return nil
}
func (f *fakeSpeakerClient) Play(_ context.Context, _ config.Speaker, uri string) error {
	f.mu.Lock()
	f.played = append(f.played, uri)
	f.mu.Unlock()
	return nil
}
func (f *fakeSpeakerClient) Operation(_ context.Context, _ config.Speaker, action string) error {
	f.mu.Lock()
	if action == "pause" {
		f.paused++
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeSpeakerClient) LatestConversation(_ context.Context, _ config.Speaker) (xiaomi.ConversationRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rec, nil
}

func TestVoiceTakeoverEnginePollOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"**外面晴天**，适合出门。\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sp := config.Speaker{DID: "d1", DeviceID: "dev1", Name: "客厅音箱", Hardware: "L17A", Enabled: true}
	cfg := config.DefaultAIConfig()
	cfg.Enabled = true
	cfg.VoiceTakeover = true
	cfg.StreamSpeak = false
	cfg.InterruptPrompt = "稍等"
	cfg.KeepAliveSec = 60
	cfg.BaseURL = srv.URL
	cfg.APIKey = "sk-test"

	fake := &fakeSpeakerClient{rec: xiaomi.ConversationRecord{Time: 1000, Query: "请问历史记录"}}
	eng := NewEngine(store, fake, nil)
	eng.http = srv.Client()

	// First poll establishes baseline timestamp and must NOT replay old query.
	if err := eng.pollOnce(context.Background(), cfg, sp); err != nil {
		t.Fatal(err)
	}
	if len(fake.spoken) != 0 {
		t.Fatalf("expected baseline poll not to speak, got %v", fake.spoken)
	}

	// Second poll with newer matching utterance triggers preempt prompt + DeepSeek + sanitized TTS.
	fake.mu.Lock()
	fake.rec = xiaomi.ConversationRecord{Time: 2000, Query: "请问今天天气怎么样"}
	fake.mu.Unlock()
	if err := eng.pollOnce(context.Background(), cfg, sp); err != nil {
		t.Fatal(err)
	}
	if len(fake.spoken) != 2 || fake.spoken[0] != "稍等" || fake.spoken[1] != "外面晴天，适合出门。" {
		t.Fatalf("unexpected spoken output: %v", fake.spoken)
	}
	if st := eng.Status(); st.TriggerCount != 1 || len(st.RecentTurns) != 1 || !st.RecentTurns[0].Spoken {
		t.Fatalf("unexpected engine status: %+v", st)
	}

	// Third poll inside Keep-Alive window does NOT require a trigger prefix!
	fake.mu.Lock()
	fake.rec = xiaomi.ConversationRecord{Time: 3000, Query: "那晚上需要带伞吗"}
	fake.mu.Unlock()
	if err := eng.pollOnce(context.Background(), cfg, sp); err != nil {
		t.Fatal(err)
	}
	if st := eng.Status(); st.TriggerCount != 2 {
		t.Fatalf("expected keep-alive follow-up to trigger, count=%d", st.TriggerCount)
	}

	// Fourth poll with exit keyword ends Keep-Alive cleanly without calling DeepSeek.
	fake.mu.Lock()
	fake.rec = xiaomi.ConversationRecord{Time: 4000, Query: "退出对话"}
	fake.mu.Unlock()
	if err := eng.pollOnce(context.Background(), cfg, sp); err != nil {
		t.Fatal(err)
	}
	if st := eng.Status(); st.TriggerCount != 2 {
		t.Fatalf("exit keyword should not trigger LLM, count=%d", st.TriggerCount)
	}
}

func TestSentenceBufferAndCustomTTS(t *testing.T) {
	var sb SentenceBuffer
	var got []string
	for _, tok := range []string{"第一句", "先告诉你天气很好。", "第二句", "记得多喝水！", "最后补充"} {
		got = append(got, sb.Push(tok)...)
	}
	if tail := sb.Flush(); tail != "" {
		got = append(got, tail)
	}
	if len(got) != 3 || got[0] != "第一句先告诉你天气很好。" || got[1] != "第二句记得多喝水！" || got[2] != "最后补充" {
		t.Fatalf("unexpected sentence split: %#v", got)
	}

	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(make([]byte, 512))
	}))
	defer ttsSrv.Close()

	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sp := config.Speaker{DID: "d1", DeviceID: "dev1", Name: "客厅音箱", Hardware: "L17A", Enabled: true}
	_ = store.Update(func(s *config.State) error {
		s.Speakers["d1"] = sp
		s.AI.TTSMode = "openai"
		s.AI.TTSBaseURL = ttsSrv.URL
		return nil
	})
	fake := &fakeSpeakerClient{}
	eng := NewEngine(store, fake, func(mp3 []byte) (string, error) {
		return "http://192.168.1.10:8311/ai-tts/clip1.mp3", nil
	})
	eng.http = ttsSrv.Client()

	if _, err := eng.SpeakAnswer(context.Background(), "d1", "你好世界"); err != nil {
		t.Fatalf("SpeakAnswer custom TTS failed: %v", err)
	}
	if len(fake.played) != 1 || fake.played[0] != "http://192.168.1.10:8311/ai-tts/clip1.mp3" {
		t.Fatalf("expected custom TTS audio URL played, got %v", fake.played)
	}
}
