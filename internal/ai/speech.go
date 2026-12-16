package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BearHero520/miair-plus/internal/config"
)

// SentenceBuffer splits streaming LLM deltas into natural spoken chunks
// so the speaker starts talking on the first finished sentence (~1-2s latency).
type SentenceBuffer struct {
	buf strings.Builder
}

func (b *SentenceBuffer) Push(delta string) []string {
	if delta == "" {
		return nil
	}
	b.buf.WriteString(delta)
	var out []string
	for {
		s := b.buf.String()
		cut := findSentenceCut(s)
		if cut <= 0 {
			break
		}
		chunk := SanitizeForSpeech(s[:cut])
		rest := s[cut:]
		b.buf.Reset()
		b.buf.WriteString(rest)
		if chunk != "" {
			out = append(out, chunk)
		}
	}
	return out
}

func (b *SentenceBuffer) Flush() string {
	s := SanitizeForSpeech(b.buf.String())
	b.buf.Reset()
	return s
}

func findSentenceCut(s string) int {
	runes := 0
	for i, r := range s {
		runes++
		endIdx := i + utf8.RuneLen(r)
		switch r {
		case '。', '！', '？', '!', '?', '\n':
			if runes >= 8 {
				return endIdx
			}
		case '；', ';':
			if runes >= 18 {
				return endIdx
			}
		case '，', ',':
			if runes >= 42 {
				return endIdx
			}
		}
		if runes >= 80 {
			return endIdx
		}
	}
	return 0
}

// EstimateSpeechDuration approximates spoken playback duration for pacing
// sequential TTS chunks across all Xiaomi speaker models without fragile status polling.
func EstimateSpeechDuration(text string) time.Duration {
	n := utf8.RuneCountInString(strings.TrimSpace(text))
	if n == 0 {
		return 0
	}
	ms := int(float64(n)*235.0) + 550
	if ms < 1300 {
		ms = 1300
	}
	if ms > 18000 {
		ms = 18000
	}
	return time.Duration(ms) * time.Millisecond
}

// MatchExit returns true if a voice utterance requests stopping TTS or exiting conversation.
func MatchExit(query string, keywords []string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	q = strings.Trim(q, "，,。!！?？ ")
	if q == "" {
		return false
	}
	for _, raw := range keywords {
		k := strings.ToLower(strings.TrimSpace(raw))
		if k == "" {
			continue
		}
		if q == k || strings.HasPrefix(q, k) || (utf8.RuneCountInString(q) <= 8 && strings.Contains(q, k)) {
			return true
		}
	}
	return false
}

// BuildSpeechURL resolves an OpenAI-compatible /v1/audio/speech endpoint.
func BuildSpeechURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return ""
	}
	if strings.HasSuffix(base, "/audio/speech") {
		return base
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return strings.TrimSuffix(base, "/chat/completions") + "/audio/speech"
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/audio/speech"
	}
	return base + "/v1/audio/speech"
}

// SynthesizeSpeech calls an OpenAI-compatible TTS endpoint (e.g. SiliconFlow, Edge-TTS gateway,
// Doubao/OpenAI proxy) and returns MP3 audio bytes ready to host over MiAir Plus's LAN server.
func SynthesizeSpeech(ctx context.Context, httpClient *http.Client, cfg config.AIConfig, text string) ([]byte, error) {
	endpoint := BuildSpeechURL(cfg.TTSBaseURL)
	if endpoint == "" {
		return nil, errors.New("未配置第三方 TTS 地址")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	model := strings.TrimSpace(cfg.TTSModel)
	if model == "" {
		model = "tts-1"
	}
	voice := strings.TrimSpace(cfg.TTSVoice)
	if voice == "" {
		voice = "zh-CN-XiaoxiaoNeural"
	}
	payload, err := json.Marshal(map[string]any{
		"model":           model,
		"input":           text,
		"voice":           voice,
		"response_format": "mp3",
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "audio/mpeg")
	if key := strings.TrimSpace(cfg.TTSAPIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("自定义 TTS 请求失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 TTS 音频失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := extractAPIError(body)
		if msg != "" {
			return nil, fmt.Errorf("自定义 TTS 返回 HTTP %d: %s", resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("自定义 TTS 返回 HTTP %d", resp.StatusCode)
	}
	if len(body) < 128 {
		return nil, errors.New("自定义 TTS 返回的音频内容为空")
	}
	return body, nil
}
