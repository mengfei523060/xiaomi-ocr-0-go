// Package pipeline 移植自 app/core/ocr_pipeline.py：
// 模型配置规范化、连接检查、两个推理通道（OpenAI 兼容 / Ollama 原生）与
// document / KIE / VQA / PDF 任务编排。region 版面模式（依赖从未安装的
// PaddleX，恒定回退整页）已于 2026-11-30 移除，mode 只接受 page。
package pipeline

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"xiaomi-ocr-app/internal/imaging"
)

// ApiError 是面向用户的业务错误（HTTP 502 / 作业页失败注释）。
type ApiError struct{ Msg string }

func (e *ApiError) Error() string { return e.Msg }

func errf(format string, args ...any) *ApiError {
	return &ApiError{Msg: fmt.Sprintf(format, args...)}
}

type Config struct {
	Backend     string
	BaseURL     string
	Model       string
	APIKey      string
	Temperature float64
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isLoopback(rawurl string) bool {
	u, err := url.Parse(rawurl)
	if err != nil {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

// NormalizeConfig 校验并规范化 UI 随每个请求发来的模型设置（对齐 normalize_config）。
func NormalizeConfig(raw map[string]any) (Config, error) {
	if raw == nil {
		return Config{}, errf("缺少模型配置")
	}
	asString := func(key string) string {
		v, _ := raw[key].(string)
		return strings.TrimSpace(v)
	}
	backend := strings.ToLower(orDefault(asString("backend"), "openai"))
	if backend != "openai" && backend != "ollama" {
		return Config{}, errf("backend 必须是 openai 或 ollama")
	}
	base := strings.TrimRight(asString("base_url"), "/")
	model := asString("model")
	apiKey := asString("api_key")
	if base == "" {
		return Config{}, errf("请填写模型 API 地址（Base URL）")
	}
	if model == "" {
		return Config{}, errf("请填写模型名称")
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return Config{}, errf("API 地址需要以 http:// 或 https:// 开头")
	}
	base = strings.TrimRight(strings.TrimSuffix(base, "/chat/completions"), "/")
	if backend == "ollama" {
		base = strings.TrimSuffix(base, "/v1")
		base = strings.TrimSuffix(base, "/api")
		base = strings.TrimRight(base, "/")
		if parsed.Scheme != "http" || !isLoopbackHost(parsed.Hostname()) {
			return Config{}, errf("Ollama 原生接口需要本机 http 地址（如 http://127.0.0.1:11434）")
		}
	} else {
		path := strings.TrimRight(parsed.Path, "/")
		if path == "" || path == "/" || !strings.HasSuffix(path, "/v1") {
			base += "/v1"
		}
	}
	temperature := 0.0
	if v, ok := raw["temperature"]; ok {
		f, isNum := v.(float64)
		_, isBool := v.(bool)
		// JSON 数字解码只可能是 float64；!(f>=0&&f<=2) 一并覆盖 NaN/±Inf/越界
		if isBool || !isNum || !(f >= 0 && f <= 2) {
			return Config{}, errf("temperature 需在 0～2 之间")
		}
		temperature = f
	}
	return Config{Backend: backend, BaseURL: base, Model: model, APIKey: apiKey, Temperature: temperature}, nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

var apiClient = &http.Client{Timeout: 600 * time.Second}

func request(ctx context.Context, method, rawurl string, body []byte, apiKey string) ([]byte, int, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}

// Chat 对一张已规范化的 PNG 图像执行一次推理；slots 控制并发。
func Chat(ctx context.Context, cfg Config, png []byte, prompt string, maxTokens int,
	slots chan struct{}) (text string, usage map[string]any, err error) {
	if slots != nil {
		slots <- struct{}{}
		defer func() { <-slots }()
	}
	if cfg.Backend == "ollama" {
		return chatOllama(ctx, cfg, png, prompt, maxTokens)
	}
	return chatOpenAI(ctx, cfg, png, prompt, maxTokens)
}

func chatOpenAI(ctx context.Context, cfg Config, png []byte, prompt string, maxTokens int) (string, map[string]any, error) {
	payload := map[string]any{
		"model": cfg.Model,
		"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)}},
			map[string]any{"type": "text", "text": prompt},
		}}},
		"max_tokens":  maxTokens,
		"temperature": cfg.Temperature,
		"top_p":       0.8,
	}
	if isLoopback(cfg.BaseURL) {
		// 本机 vLLM / SGLang 扩展字段；云端 API 会拒绝未知字段。
		payload["presence_penalty"] = 0.0
		payload["repetition_penalty"] = 1.0
		payload["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	}
	// payload 全为基本类型 + base64 字符串，序列化不会失败
	body, _ := json.Marshal(payload)
	raw, status, err := request(ctx, http.MethodPost, cfg.BaseURL+"/chat/completions", body, cfg.APIKey)
	if err != nil {
		return "", nil, errf("模型服务不可用（%s/chat/completions）: %v", cfg.BaseURL, err)
	}
	if status < 200 || status >= 300 {
		low := strings.ToLower(string(raw))
		if status == 400 && strings.Contains(low, "maximum context length") {
			return "", nil, errf("图像/提示词加输出超出模型上下文，请调小 max_tokens 或输入尺寸")
		}
		return "", nil, errf("模型服务返回 HTTP %d: %s", status, clip(string(raw), 400))
	}
	var data struct {
		Choices []struct {
			FinishReason string          `json:"finish_reason"`
			Message      json.RawMessage `json:"message"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(raw, &data); err != nil || len(data.Choices) == 0 {
		// 解码失败时 Choices 必为空，两分支同文案（对齐 Python「模型返回格式异常」）
		return "", nil, errf("模型返回格式异常: %s", clip(string(raw), 300))
	}
	text, err := extractContent(data.Choices[0].Message, raw)
	if err != nil {
		return "", nil, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil, errf("模型返回了空结果")
	}
	if data.Choices[0].FinishReason == "length" {
		return "", nil, errf("输出被截断（max_tokens=%d），请在模型上下文允许范围内调大 max_tokens", maxTokens)
	}
	if data.Usage == nil {
		data.Usage = map[string]any{}
	}
	return text, data.Usage, nil
}

// extractContent 兼容 string 与分段数组两种 message.content 形态。
func extractContent(message json.RawMessage, rawAll []byte) (string, error) {
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(message, &msg); err != nil || len(msg.Content) == 0 {
		return "", errf("模型返回格式异常: %s", clip(string(rawAll), 300))
	}
	var s string
	if err := json.Unmarshal(msg.Content, &s); err == nil {
		return s, nil
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(msg.Content, &parts); err == nil {
		var sb strings.Builder
		for _, p := range parts {
			var obj struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(p, &obj) == nil && obj.Text != "" {
				sb.WriteString(obj.Text)
			} else {
				var plain string
				if json.Unmarshal(p, &plain) == nil {
					sb.WriteString(plain)
				}
			}
		}
		return sb.String(), nil
	}
	return "", errf("模型返回格式异常: %s", clip(string(rawAll), 300))
}

const ollamaNumCtx = 32768

func chatOllama(ctx context.Context, cfg Config, png []byte, prompt string, maxTokens int) (string, map[string]any, error) {
	img, err := imaging.Decode(png)
	if err != nil {
		return "", nil, err
	}
	prepared, visualTokens, err := imaging.PrepareImageForOllama(img)
	if err != nil {
		return "", nil, errf("%v", err)
	}
	if maxTokens < 1 || visualTokens+maxTokens >= ollamaNumCtx {
		return "", nil, errf("图像与输出预算超过 Ollama 上下文；请缩小图像或降低 max_tokens")
	}
	payload := map[string]any{
		"model":    cfg.Model,
		"prompt":   renderOllamaPrompt(prompt),
		"images":   []string{base64.StdEncoding.EncodeToString(prepared)},
		"raw":      true,
		"stream":   false,
		"truncate": false,
		"options": map[string]any{
			"temperature":    cfg.Temperature,
			"repeat_penalty": 1,
			"seed":           0,
			"num_ctx":        ollamaNumCtx,
			"num_predict":    maxTokens,
		},
	}
	body, _ := json.Marshal(payload)
	raw, status, err := request(ctx, http.MethodPost, cfg.BaseURL+"/api/generate", body, cfg.APIKey)
	if err != nil {
		return "", nil, errf("Ollama 不可用（%s）: %v", cfg.BaseURL, err)
	}
	if status < 200 || status >= 300 {
		return "", nil, errf("Ollama HTTP %d: %s", status, clip(string(raw), 500))
	}
	var data struct {
		Error           string `json:"error"`
		DoneReason      string `json:"done_reason"`
		Response        string `json:"response"`
		PromptEvalCount int    `json:"prompt_eval_count"`
		EvalCount       int    `json:"eval_count"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", nil, errf("Ollama 返回格式异常: %s", clip(string(raw), 300))
	}
	if data.Error != "" {
		return "", nil, errf("%s", data.Error)
	}
	if data.DoneReason == "length" {
		return "", nil, errf("输出被截断（max_tokens=%d），请在模型上下文允许范围内调大 max_tokens，或缩小输入", maxTokens)
	}
	if strings.TrimSpace(data.Response) == "" {
		return "", nil, errf("Ollama 返回了空结果")
	}
	return data.Response, map[string]any{
		"prompt_tokens":     data.PromptEvalCount,
		"completion_tokens": data.EvalCount,
		"total_tokens":      data.PromptEvalCount + data.EvalCount,
	}, nil
}

// renderOllamaPrompt 单图单轮、enable_thinking=false 的模板；
// [img-0] 由 Ollama 展开为视觉分隔符与图像嵌入。
func renderOllamaPrompt(prompt string) string {
	return "<|im_start|>user\n[img-0]" + strings.TrimSpace(prompt) +
		"<|im_end|>\n<|im_start|>assistant\n<think>\n\n</think>\n\n"
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
