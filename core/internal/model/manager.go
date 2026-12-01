// Package model 检测模型运行时：模型三平台统一走 Ollama
// （默认 http://127.0.0.1:11434，APP_OLLAMA_URL 可覆盖）。
// 前置要求（用户侧一次性完成）：安装并启动 Ollama，且已拉取 xiaomi-ocr-0
// 模型（ollama pull longwayxu/xiaomi-ocr-0）。App 不随包 GGUF、不导入、
// 不下载——只做探测与对接已装好的模型；Ollama 是共享系统服务，
// 本 App 不拉起、也不停止它。所有探测请求都用短超时。
package model

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

type Manager struct {
	OutDir    string // 可写运行目录（书籍作业缓存等，由 server 使用）
	OllamaURL string
}

func New(outDir string) *Manager {
	url := os.Getenv("APP_OLLAMA_URL")
	if url == "" {
		url = "http://127.0.0.1:11434"
	}
	return &Manager{OutDir: outDir, OllamaURL: url}
}

// modelDisplayName 供 UI 展示。
const modelDisplayName = "Xiaomi-OCR-0 0.8B"

// pullHint 模型缺失时给用户的安装命令。
const pullHint = "ollama pull longwayxu/xiaomi-ocr-0"

// modelNamesPreferred 模型名候选（按优先级）：官方库标签 → 裸名标签 →
// 历史本地导入标签（xiaomi-ocr-0:app，老用户无缝沿用）。
var modelNamesPreferred = []string{
	"longwayxu/xiaomi-ocr-0:latest",
	"longwayxu/xiaomi-ocr-0:bf16",
	"xiaomi-ocr-0:latest",
	"xiaomi-ocr-0:app",
}

// PlatformDir 返回平台目录名：macos/ linux/ windows/
// （根目录下的平台分发目录，内含可执行文件与随包 PDFium 库）。
func PlatformDir() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

var quickClient = &http.Client{Timeout: 400 * time.Millisecond}

func getJSON(client *http.Client, url string) map[string]any {
	resp, err := client.Get(url)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil {
		return nil
	}
	return out
}

func (m *Manager) ollamaNames() []string {
	data := getJSON(quickClient, m.OllamaURL+"/api/tags")
	if data == nil {
		return nil
	}
	var names []string
	list, _ := data["models"].([]any)
	for _, it := range list {
		if mm, ok := it.(map[string]any); ok {
			if n, _ := mm["name"].(string); n != "" {
				names = append(names, n)
			}
		}
	}
	return names
}

// ollamaReachable 报告 Ollama 服务是否在线（不论有没有模型）。
func (m *Manager) ollamaReachable() bool {
	return getJSON(quickClient, m.OllamaURL+"/api/version") != nil
}

// matchOllamaModel 在已安装模型里找 xiaomi-ocr-0：先按候选优先级精确匹配，
// 未命中再接受任何包含 "xiaomi-ocr-0" 的标签（自定义 tag 的本地模型）。
func matchOllamaModel(names []string) string {
	for _, want := range modelNamesPreferred {
		if i := slices.Index(names, want); i >= 0 {
			return names[i]
		}
	}
	if i := slices.IndexFunc(names, func(n string) bool {
		return strings.Contains(n, "xiaomi-ocr-0")
	}); i >= 0 {
		return names[i]
	}
	return ""
}

func (m *Manager) configFor(modelName string) map[string]any {
	return map[string]any{"backend": "ollama", "base_url": m.OllamaURL, "model": modelName}
}

// ServeStart 对接已装好的模型；找不到时返回带安装指引的错误。幂等。
func (m *Manager) ServeStart() map[string]any {
	names := m.ollamaNames()
	if installed := matchOllamaModel(names); installed != "" {
		return map[string]any{"ok": true, "reused": true, "config": m.configFor(installed)}
	}
	if _, err := exec.LookPath("ollama"); err != nil {
		return map[string]any{"ok": false,
			"error": "未安装 ollama：先到 https://ollama.com 安装（三平台），再执行 " + pullHint}
	}
	if len(names) == 0 && !m.ollamaReachable() {
		return map[string]any{"ok": false, "error": "Ollama 服务未运行：先执行 ollama serve 再试"}
	}
	return map[string]any{"ok": false,
		"error": "Ollama 中未找到 xiaomi-ocr-0 模型：请先执行 " + pullHint + "（约 1.8 GB）"}
}

// Status 是 UI 加载时用的轻量总览。
func (m *Manager) Status() map[string]any {
	_, ollamaExeErr := exec.LookPath("ollama")
	names := m.ollamaNames()
	reachable := len(names) > 0 || (ollamaExeErr == nil && m.ollamaReachable())
	installed := matchOllamaModel(names)

	var preferred map[string]any
	source := ""
	if installed != "" {
		preferred = m.configFor(installed)
		source = "ollama"
	}

	return map[string]any{
		"installed": installed != "",
		"model":     modelDisplayName,
		"runtimes": map[string]any{
			"ollama": map[string]any{
				"binary":    ollamaExeErr == nil,
				"reachable": reachable,
				"model":     nilIfEmpty(installed),
			},
		},
		"preferred":        preferred, // nil map 序列化为 null
		"preferred_source": source,
		"hint":             pullHint,
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
