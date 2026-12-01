// Package server 移植自 app/server.py：HTTP 路由、请求校验、SSE 进度、
// PDF 作业与导出。接口语义与字段名逐一对齐 Python 版，前端直接复用。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"xiaomi-ocr-app/internal/model"
	"xiaomi-ocr-app/internal/pipeline"
)

const maxBody = 80 * 1024 * 1024 // 80 MB（PDF 整本）

type Server struct {
	WebDir   string
	BookTmp  string
	ModelMgr *model.Manager

	jobs   map[string]*bookJob
	jobsMu sync.Mutex

	// runPDF 是 PDF 逐页解析入口（默认 pipeline.OCRPdf）。单测注入假实现，
	// 即可不依赖 Ollama/PDFium 测作业生命周期与 JSON 形状。
	runPDF func(ctx context.Context, cfg pipeline.Config, raw []byte, mode string, maxPages *int,
		dpi, maxTokens, concurrency int, prompt string,
		onRender func(page int, png []byte), onPage func(page int, res pipeline.PageResult, total int),
		cancelled func() bool) (pipeline.PDFResult, error)
}

// New：outRoot 为可写运行目录（root/out，可用 XOC_OUT 覆盖）。
func New(root, outRoot string, mgr *model.Manager) *Server {
	s := &Server{
		WebDir:  filepath.Join(root, "web"),
		BookTmp: filepath.Join(outRoot, "books"),
		jobs:    map[string]*bookJob{}, ModelMgr: mgr,
	}
	s.runPDF = pipeline.OCRPdf
	// 与 Python 版对齐：作业表只在内存，旧上传件/页图/导出随重启不可达，启动即清空。
	_ = os.RemoveAll(s.BookTmp)
	_ = os.MkdirAll(s.BookTmp, 0o755)
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/env", s.handleEnv)
	mux.HandleFunc("/api/model", s.handleModel)
	mux.HandleFunc("/api/model/serve", s.requirePOST(s.handleModelServe))
	mux.HandleFunc("/api/run", s.requirePOST(s.handleRun))
	mux.HandleFunc("/api/run/stream", s.requirePOST(s.handleRunStream))
	mux.HandleFunc("/api/export", s.requirePOST(s.handleExport))
	mux.HandleFunc("/api/book", s.requirePOST(s.handleBookStart))
	mux.HandleFunc("/api/book/", s.handleBookSub)

	fileServer := http.FileServer(http.FS(os.DirFS(s.WebDir)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// 注意：绝不能把 "/" 改写为 "/index.html" 再交给 FileServer——
		// ServeFile 会把 URL 以 /index.html 结尾的请求 301 回目录，
		// 与改写叠加形成重定向循环（表现为页面一直打不开）。
		// FileServer 对 "/" 自带 index.html 处理。
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			// 仅放行 web/ 下的真实文件，目录路径统一 404（Join 自带 Clean）。
			full := filepath.Join(s.WebDir, strings.TrimPrefix(r.URL.Path, "/"))
			if !strings.HasPrefix(full, s.WebDir+string(os.PathSeparator)) {
				http.NotFound(w, r)
				return
			}
			if st, err := os.Stat(full); err != nil || st.IsDir() {
				http.NotFound(w, r)
				return
			}
		}
		// 本地 UI 资源成本≈0：禁用启发式缓存，杜绝升级后浏览器
		// 仍展示旧页面（“改了 UI 打开还是老样子”）的问题。
		w.Header().Set("Cache-Control", "no-store")
		fileServer.ServeHTTP(w, r)
	})
	// 不设 CORS：与 Python 版一致，跨源请求读不回响应（本机服务防白嫖）。
	return mux
}

func (s *Server) requirePOST(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			s.json(w, http.StatusMethodNotAllowed, map[string]any{"error": "需要 POST"})
			return
		}
		h(w, r)
	}
}

// ── 响应工具 ─────────────────────────────────────────────────────────────

func (s *Server) json(w http.ResponseWriter, status int, obj any) {
	data, err := pipeline.MarshalNoEscape(obj) // 对齐 Python ensure_ascii=False
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func (s *Server) sendBytes(w http.ResponseWriter, data []byte, ctype string, extra map[string]string) {
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	for k, v := range extra {
		w.Header().Set(k, v)
	}
	_, _ = w.Write(data)
}

func (s *Server) readJSON(w http.ResponseWriter, r *http.Request) map[string]any {
	body, err := readLimited(r, maxBody)
	if err != nil {
		s.json(w, http.StatusBadRequest, map[string]any{"error": "缺少或过大的 Content-Length"})
		return nil
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		s.json(w, http.StatusBadRequest, map[string]any{"error": "请求体必须是 JSON 对象"})
		return nil
	}
	if err := validateRequest(req); err != nil {
		s.json(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return nil
	}
	return req
}

// readLimited 读取请求体；Content-Length 缺失/超上限按失败处理（防住无界读取）。
func readLimited(r *http.Request, limit int64) ([]byte, error) {
	if r.ContentLength <= 0 || r.ContentLength > limit {
		return nil, fmt.Errorf("bad length")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, fmt.Errorf("bad body")
	}
	return body, nil
}

// ── 请求校验（对齐 validate_request / valid_number） ──────────────────────

func validateRequest(req map[string]any) error {
	for _, key := range []string{"task", "prompt", "fields", "question", "mode",
		"image_base64", "pdf_base64", "pdf_name"} {
		if v, ok := req[key]; ok {
			if _, isStr := v.(string); v != nil && !isStr {
				return fmt.Errorf("%s 必须是字符串", key)
			}
		}
	}
	if err := validNumber(req, "max_tokens", 1, 16384); err != nil {
		return err
	}
	if err := validNumber(req, "concurrency", 1, 16); err != nil {
		return err
	}
	if err := validNumber(req, "dpi", 36, 300); err != nil {
		return err
	}
	if err := validNumber(req, "max_pages", 1, 10000); err != nil {
		return err
	}
	if v, ok := req["task"].(string); ok {
		t := strings.ToLower(strings.TrimSpace(v))
		if t != "document" && t != "kie" && t != "vqa" {
			return fmt.Errorf("task 必须是 document、kie 或 vqa")
		}
		req["task"] = t
	}
	return nil
}

func validNumber(req map[string]any, key string, low, high int) error {
	v, ok := req[key]
	if !ok || v == nil {
		return nil
	}
	f, isNum := v.(float64)
	if _, isBool := v.(bool); isBool || !isNum || f != float64(int(f)) || int(f) < low || int(f) > high {
		return fmt.Errorf("%s 必须是 %d～%d 之间的整数", key, low, high)
	}
	return nil
}

func intOr(req map[string]any, key string, def int) int {
	if v, ok := req[key].(float64); ok && v != 0 {
		return int(v)
	}
	return def
}

func strOr(req map[string]any, key string) string {
	s, _ := req[key].(string)
	return s
}

func parseConfig(req map[string]any) (pipeline.Config, error) {
	cfgRaw, _ := req["config"].(map[string]any)
	return pipeline.NormalizeConfig(cfgRaw)
}

// ── GET 端点 ─────────────────────────────────────────────────────────────

func (s *Server) handleEnv(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, map[string]any{
		"defaults": pipeline.Defaults,
		"app":      "xiaomi-ocr-app",
	})
}

func (s *Server) handleModel(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.ModelMgr.Status())
}

func (s *Server) handleModelServe(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.ModelMgr.ServeStart())
}
