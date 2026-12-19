package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BearHero520/miair-plus/internal/config"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type StreamChunk struct {
	Delta     string `json:"delta,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	Done      bool   `json:"done,omitempty"`
	Error     string `json:"error,omitempty"`
}

var (
	reCodeBlock = regexp.MustCompile("(?s)```.*?```")
	reInline    = regexp.MustCompile("`([^`]*)`")
	reLink      = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reHeading   = regexp.MustCompile(`(?m)^\s*#{1,6}\s*`)
	reBullet    = regexp.MustCompile(`(?m)^\s*[-*•]\s+`)
	reMarkdown  = regexp.MustCompile(`[*_~>|]+`)
	reSpaces    = regexp.MustCompile(`\s+`)
)

// ValidateBaseURL checks that BaseURL is a valid HTTP or HTTPS endpoint.
func ValidateBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "https://api.deepseek.com", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("API 地址需为有效的 http 或 https 地址")
	}
	return strings.TrimRight(raw, "/"), nil
}

// BuildEndpointURL resolves the OpenAI-compatible chat completions URL.
func BuildEndpointURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

// BuildModelsURL resolves the OpenAI-compatible models list URL.
func BuildModelsURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return strings.TrimSuffix(base, "/chat/completions") + "/models"
	}
	if strings.HasSuffix(base, "/models") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/models"
	}
	return base + "/v1/models"
}

// ListModels fetches available model IDs from DeepSeek or any OpenAI-compatible endpoint.
func ListModels(ctx context.Context, httpClient *http.Client, baseURL, apiKey string) ([]string, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("请先填写 API Key 再获取模型列表")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, BuildModelsURL(baseURL), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("获取模型列表失败: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		msg := extractAPIError(body)
		if resp.StatusCode == 401 {
			return nil, errors.New("API Key 无效或无权读取模型列表")
		}
		if msg != "" {
			return nil, fmt.Errorf("模型接口返回 HTTP %d: %s", resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("模型接口返回 HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, errors.New("模型列表响应格式异常")
	}
	seen := map[string]bool{}
	models := make([]string, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		id := strings.TrimSpace(item.ID)
		if id != "" && !seen[id] {
			seen[id] = true
			models = append(models, id)
		}
	}
	if len(models) == 0 {
		return nil, errors.New("接口未返回可用模型")
	}
	return models, nil
}

// MaskAPIKey returns a redacted preview suitable for UI display.
func MaskAPIKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	runes := []rune(key)
	if len(runes) <= 8 {
		return "****"
	}
	return string(runes[:3]) + "••••" + string(runes[len(runes)-4:])
}

// SanitizeForSpeech strips Markdown markup and bounds text length for XiaoAI TTS.
func SanitizeForSpeech(text string) string {
	s := reCodeBlock.ReplaceAllString(text, "，代码片段略，")
	s = reInline.ReplaceAllString(s, "$1")
	s = reLink.ReplaceAllString(s, "$1")
	s = reHeading.ReplaceAllString(s, "")
	s = reBullet.ReplaceAllString(s, "")
	s = reMarkdown.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "。")
	s = strings.ReplaceAll(s, "\n", "。")
	s = reSpaces.ReplaceAllString(strings.TrimSpace(s), " ")
	for strings.Contains(s, "。。") {
		s = strings.ReplaceAll(s, "。。", "。")
	}
	s = strings.TrimSpace(strings.TrimLeft(s, "。 "))
	const maxRunes = 420
	if utf8.RuneCountInString(s) > maxRunes {
		runes := []rune(s)
		cut := string(runes[:maxRunes])
		if idx := strings.LastIndexAny(cut, "。！？!?"); idx > len(cut)/2 {
			cut = cut[:idx+len("。")]
		}
		s = strings.TrimSpace(cut)
	}
	return s
}

// MatchTrigger checks whether a voice utterance matches any configured trigger prefix.
func MatchTrigger(query string, prefixes []string) (string, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", false
	}
	if len(prefixes) == 0 {
		return q, true
	}
	lowerQ := strings.ToLower(q)
	for _, raw := range prefixes {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		lowerP := strings.ToLower(p)
		if strings.HasPrefix(lowerQ, lowerP) {
			rest := strings.TrimSpace(q[len(p):])
			rest = strings.TrimLeft(rest, "，,。:：!！?？ ")
			if rest != "" {
				return rest, true
			}
		}
	}
	return "", false
}

// ChatStream sends a streaming chat completion request to DeepSeek / OpenAI-compatible API.
func ChatStream(ctx context.Context, httpClient *http.Client, cfg config.AIConfig, messages []Message, onChunk func(StreamChunk)) (string, string, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return "", "", errors.New("请先在右侧配置 DeepSeek API Key")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 90 * time.Second}
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = "deepseek-chat"
	}

	reqBody := map[string]any{
		"model":    model,
		"messages": messages,
		"stream":   true,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, BuildEndpointURL(cfg.BaseURL), bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("连接 DeepSeek 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		msg := extractAPIError(body)
		switch resp.StatusCode {
		case 401:
			return "", "", errors.New("API Key 无效或已过期，请检查配置")
		case 402:
			return "", "", errors.New("DeepSeek 账户余额不足，请充值后重试")
		case 429:
			return "", "", errors.New("请求过于频繁，请稍后再试")
		default:
			if msg != "" {
				return "", "", fmt.Errorf("DeepSeek 返回 HTTP %d: %s", resp.StatusCode, msg)
			}
			return "", "", fmt.Errorf("DeepSeek 返回 HTTP %d", resp.StatusCode)
		}
	}

	// Fallback: some OpenAI-compatible relays ignore stream=true and return a single application/json response.
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "application/json") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		var full struct {
			Choices []struct {
				Message struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"message"`
			} `json:"choices"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &full); err != nil {
			return "", "", fmt.Errorf("接口返回了异常 JSON 响应: %w", err)
		}
		if full.Error.Message != "" {
			return "", "", fmt.Errorf("模型接口报错: %s", full.Error.Message)
		}
		if len(full.Choices) == 0 {
			return "", "", errors.New("模型未返回任何回复内容")
		}
		msg := full.Choices[0].Message
		if msg.ReasoningContent != "" && onChunk != nil {
			onChunk(StreamChunk{Reasoning: msg.ReasoningContent})
		}
		if msg.Content != "" && onChunk != nil {
			onChunk(StreamChunk{Delta: msg.Content})
		}
		return msg.Content, msg.ReasoningContent, nil
	}

	var answerBuf, reasonBuf strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var evt struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &evt); err != nil {
			continue
		}
		if evt.Error.Message != "" {
			return answerBuf.String(), reasonBuf.String(), fmt.Errorf("模型流式报错: %s", evt.Error.Message)
		}
		if len(evt.Choices) == 0 {
			continue
		}
		d := evt.Choices[0].Delta
		if d.ReasoningContent != "" {
			reasonBuf.WriteString(d.ReasoningContent)
			if onChunk != nil {
				onChunk(StreamChunk{Reasoning: d.ReasoningContent})
			}
		}
		if d.Content != "" {
			answerBuf.WriteString(d.Content)
			if onChunk != nil {
				onChunk(StreamChunk{Delta: d.Content})
			}
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return answerBuf.String(), reasonBuf.String(), fmt.Errorf("读取流式响应中断: %w", err)
	}
	if strings.TrimSpace(answerBuf.String()) == "" && strings.TrimSpace(reasonBuf.String()) == "" {
		return "", "", errors.New("模型返回为空，请检查模型名称或 API 地址是否支持流式输出")
	}
	return answerBuf.String(), reasonBuf.String(), nil
}

func extractAPIError(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error.Message != "" {
		return parsed.Error.Message
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}
