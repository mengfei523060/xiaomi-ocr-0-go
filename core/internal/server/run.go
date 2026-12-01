package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"xiaomi-ocr-app/internal/pipeline"
)

// docWire/kieWire/vqaWire 把 pipeline 强类型结果组装成响应 result 的
// wire 形态（与 Python 版逐键一致）：document 恒有 mode/markdown/usage；
// KIE 成功 json+usage，失败 json=null+raw+warning+usage；VQA answer+usage。
func docWire(r pipeline.DocResult) map[string]any {
	return map[string]any{"mode": r.Mode, "markdown": r.Markdown, "usage": r.Usage}
}

func kieWire(r pipeline.KIEResult) map[string]any {
	if r.JSON != nil {
		return map[string]any{"json": r.JSON, "usage": r.Usage}
	}
	return map[string]any{"json": nil, "raw": r.Raw, "warning": r.Warning, "usage": r.Usage}
}

func vqaWire(r pipeline.VQAResult) map[string]any {
	return map[string]any{"answer": r.Answer, "usage": r.Usage}
}

// runImageTask 图像任务编排，输出字段与 Python 版 _run_image_task 对齐。
func (s *Server) runImageTask(r *http.Request, req map[string]any) (map[string]any, error) {
	cfg, err := parseConfig(req)
	if err != nil {
		return nil, err
	}
	task := strOr(req, "task")
	if task == "" {
		task = "document"
	}
	imageB64 := strOr(req, "image_base64")
	if imageB64 == "" {
		return nil, &pipeline.ApiError{Msg: "请先选择一张图片"}
	}
	maxTokens := intOr(req, "max_tokens", pipeline.DefaultMaxTokens)
	started := time.Now()
	ctx := r.Context()

	var (
		content string
		wire    map[string]any
		usage   = map[string]any{}
		warning string
		mode    = orDefault(strOr(req, "mode"), "page")
	)
	switch task {
	case "kie":
		kr, kerr := pipeline.KIEImage(ctx, cfg, imageB64,
			parseFields(strOr(req, "fields")), maxTokens, nil)
		if kerr != nil {
			return nil, kerr
		}
		wire = kieWire(kr)
		usage = kr.Usage
		if kr.JSON != nil {
			content = marshalIndent2(kr.JSON)
		} else {
			// 失败形态：content 是整个 result 的 pretty JSON（保留 Python 行为）
			content = marshalIndent2(wire)
			warning = kr.Warning
		}
	case "vqa":
		vr, verr := pipeline.VQAImage(ctx, cfg, imageB64, strOr(req, "question"), nil)
		if verr != nil {
			return nil, verr
		}
		wire = vqaWire(vr)
		content = vr.Answer
		usage = vr.Usage
	default:
		dr, derr := pipeline.OCRImage(ctx, cfg, imageB64, mode, maxTokens, strOr(req, "prompt"), nil)
		if derr != nil {
			return nil, derr
		}
		wire = docWire(dr)
		content = dr.Markdown
		mode = dr.Mode
		usage = dr.Usage
	}
	return map[string]any{
		"content":    content,
		"result":     wire,
		"model":      cfg.Model,
		"latency_ms": time.Since(started).Milliseconds(),
		"usage":      usage,
		"warning":    warning,
		"mode":       mode,
	}, nil
}

// marshalIndent2 对齐 Python json.dumps(..., ensure_ascii=False, indent=2)。
func marshalIndent2(v any) string {
	data, err := pipeline.MarshalIndentOrdered(v, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}

func parseFields(raw string) []string {
	raw = strings.NewReplacer("，", ",", "\n", ",").Replace(raw)
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	req := s.readJSON(w, r)
	if req == nil {
		return
	}
	out, err := s.runImageTask(r, req)
	if err != nil {
		s.json(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	s.json(w, http.StatusOK, out)
}

// handleRunStream SSE：progress 来自任务内部，done/error 收尾。
func (s *Server) handleRunStream(w http.ResponseWriter, r *http.Request) {
	req := s.readJSON(w, r)
	if req == nil {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	send := func(event string, data any) {
		payload, err := pipeline.MarshalNoEscape(data)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload)
		if flusher != nil {
			flusher.Flush()
		}
	}
	out, err := s.runImageTask(r, req)
	if err != nil {
		send("error", map[string]any{"error": err.Error()})
		return
	}
	send("done", out)
}

// handleExport 表单导出：content + format(md|json) → 附件下载。
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	body, err := readLimited(r, maxBody)
	values, perr := url.ParseQuery(string(body))
	if err != nil || perr != nil {
		s.json(w, http.StatusBadRequest, map[string]any{"error": "导出大小无效"})
		return
	}
	content := values.Get("content")
	extension := values.Get("format")
	if extension == "" {
		extension = "md"
	}
	if content == "" || (extension != "md" && extension != "json") {
		s.json(w, http.StatusBadRequest, map[string]any{"error": "导出需要 content 和 md/json 格式"})
		return
	}
	s.sendBytes(w, []byte(content), "application/octet-stream", map[string]string{
		"Content-Disposition": `attachment; filename="xiaomi-ocr-result.` + extension + `"`,
	})
}
