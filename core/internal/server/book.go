package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"xiaomi-ocr-app/internal/pipeline"
)

// ── 作业存储（替代 Python JOBS 弱类型 map 的强类型实现） ──────────────────

// pageLogRow 是逐页解析记录的一行。字段声明顺序即 JSON 键顺序，
// 与旧 map 实现的按 key 排序输出逐字节一致（便于 wire 对比）。
type pageLogRow struct {
	Chars int    `json:"chars"`
	Err   string `json:"error"`
	Img   string `json:"img"`
	MS    int64  `json:"ms"`
	OK    bool   `json:"ok"`
	Page  int    `json:"page"`
}

// bookJob 是一个 PDF 书籍作业。除 Cancel（atomic.Bool，取消端点写、
// 作业协程读）外，全部字段读写都在 jobsMu 内进行。
// 状态机：queued → running → done / error / cancelled。
type bookJob struct {
	ID          string
	Status      string
	Model       string
	Source      string
	Mode        string
	Concurrency int
	Created     int64
	Total       int
	Done        int
	StartedMS   int64 // running 起非零；payload 以此决定 page_log/started_ms 键是否出现
	ElapsedMS   int64
	PageLog     []pageLogRow
	Usage       map[string]any // nil 表示 wire 上不出现 usage 键
	Error       string         // done 阶段即使无警告也以空串出现（对齐旧行为）
	ResultPath  string
	Markdown    string
	PagesDir    string
	Cancel      atomic.Bool
}

// statusPayload 按生命周期组装 GET /api/book/{id} 载荷。
// 键的存在性与 Python 版逐一对应：queued 无 started_ms/page_log/usage，
// running 起出现（page_log 空数组也出现）；终局看「字段是否已 set」——
// 完成（含带警告的 error 态）出现 error(可空串)/result_path/elapsed_ms/usage，
// 硬失败只有 error；markdown 与 pages_dir 永不出现在 status。
// page_log 按页号排序（对齐 Python 每次 append 后 sorted()）。
// map 序列化按 key 排序。调用方须持 jobsMu。
func statusPayload(j *bookJob) map[string]any {
	out := map[string]any{
		"status": j.Status, "total": j.Total, "done": j.Done, "model": j.Model,
		"source": j.Source, "created": j.Created, "cancel": j.Cancel.Load(),
		"concurrency": j.Concurrency, "mode": j.Mode,
		"has_markdown": j.Markdown != "",
	}
	if j.StartedMS != 0 {
		out["page_log"] = slices.Clone(j.PageLog) // 解锁后序列化，先快照防并发 append
		out["started_ms"] = j.StartedMS
	}
	if j.Usage != nil {
		out["usage"] = j.Usage // MergeUsage 每次生成新 map，赋值后不再被改
	}
	switch {
	case j.ResultPath != "": // 完成或带警告完成：产物落盘，键随之出现
		out["error"] = j.Error
		out["result_path"] = j.ResultPath
		out["elapsed_ms"] = j.ElapsedMS
	case j.Status == "error": // 硬失败：只有 error
		out["error"] = j.Error
	}
	return out
}

func newJobID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ── POST /api/book ───────────────────────────────────────────────────────

func (s *Server) handleBookStart(w http.ResponseWriter, r *http.Request) {
	req := s.readJSON(w, r)
	if req == nil {
		return
	}
	cfg, err := parseConfig(req)
	if err != nil {
		s.json(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(orDefault(strOr(req, "mode"), "page")))
	if mode != "page" {
		s.json(w, http.StatusBadRequest, map[string]any{"error": "PDF mode 必须是 page"})
		return
	}
	maxTokens := intOr(req, "max_tokens", pipeline.DefaultMaxTokens)
	var maxPages *int
	if v, ok := req["max_pages"].(float64); ok { // validate 已保证 1..10000
		n := int(v)
		maxPages = &n
	}
	dpi := intOr(req, "dpi", 150)
	concurrency := intOr(req, "concurrency", 2) // validate 已保证 1..16
	prompt := strOr(req, "prompt")

	pdfName := strings.TrimSpace(orDefault(strOr(req, "pdf_name"), "book.pdf"))
	b64 := strOr(req, "pdf_base64")
	if b64 == "" {
		s.json(w, http.StatusBadRequest, map[string]any{"error": "请上传 PDF"})
		return
	}
	raw, derr := pipeline.DecodeB64(b64, "PDF")
	if derr != nil {
		s.json(w, http.StatusBadRequest, map[string]any{"error": "PDF 保存失败: " + derr.Error()})
		return
	}

	jid := newJobID()
	job := &bookJob{
		ID: jid, Status: "queued", Total: 0, Done: 0, Model: cfg.Model, Source: pdfName,
		Created: time.Now().Unix(), Concurrency: concurrency, Mode: mode,
	}
	s.jobsMu.Lock()
	s.jobs[jid] = job
	s.jobsMu.Unlock()
	go s.runBookJob(job, cfg, raw, maxTokens, maxPages, dpi, concurrency, prompt, mode)
	s.json(w, http.StatusOK, map[string]any{
		"id": jid, "source": pdfName, "concurrency": concurrency, "mode": mode})
}

// ── /api/book/{id}[/raw|/page/N|/cancel] ─────────────────────────────────

func (s *Server) handleBookSub(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/") // ["api","book",id,…]
	if len(parts) < 3 {
		http.NotFound(w, r)
		return
	}
	jid := parts[2]
	if r.Method == http.MethodPost && len(parts) >= 4 && parts[3] == "cancel" {
		s.jobsMu.Lock()
		job := s.jobs[jid]
		s.jobsMu.Unlock()
		if job == nil {
			s.json(w, http.StatusNotFound, map[string]any{"error": "job not found"})
			return
		}
		job.Cancel.Store(true)
		s.json(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if len(parts) >= 4 && parts[3] == "raw" {
		s.bookRaw(w, jid)
		return
	}
	if len(parts) >= 5 && parts[3] == "page" {
		s.bookPage(w, jid, parts[4])
		return
	}
	s.bookStatus(w, jid)
}

// withJob 持锁查作业并执行闭包；作业不存在返回 false（三端点共用锁纪律）。
func (s *Server) withJob(jid string, f func(job *bookJob)) bool {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	job := s.jobs[jid]
	if job == nil {
		return false
	}
	f(job)
	return true
}

func (s *Server) bookStatus(w http.ResponseWriter, jid string) {
	var payload map[string]any
	if s.withJob(jid, func(job *bookJob) { payload = statusPayload(job) }) {
		s.json(w, http.StatusOK, payload)
		return
	}
	s.json(w, http.StatusNotFound, map[string]any{"error": "job not found"})
}

func (s *Server) bookRaw(w http.ResponseWriter, jid string) {
	var out map[string]any
	s.withJob(jid, func(job *bookJob) {
		// elapsed_ms 仅完成过终局才有值，其余阶段以 null 出现（对齐旧行为）
		var elapsed any
		if job.ResultPath != "" {
			elapsed = job.ElapsedMS
		}
		out = map[string]any{
			"id": jid, "status": job.Status, "markdown": job.Markdown,
			"chars": len([]rune(job.Markdown)), "elapsed_ms": elapsed,
		}
	})
	if out == nil {
		s.json(w, http.StatusNotFound, map[string]any{"error": "job not found"})
		return
	}
	s.json(w, http.StatusOK, out)
}

func (s *Server) bookPage(w http.ResponseWriter, jid, pageS string) {
	var pagesDir string
	found := s.withJob(jid, func(job *bookJob) { pagesDir = job.PagesDir })
	if !found {
		http.Error(w, "job not found", http.StatusNotFound)
		return
	}
	n, err := strconv.Atoi(pageS)
	if err != nil {
		http.Error(w, "bad page", http.StatusBadRequest)
		return
	}
	if pagesDir == "" {
		http.Error(w, "page not found", http.StatusNotFound)
		return
	}
	fp := filepath.Join(pagesDir, fmt.Sprintf("p%04d.png", n))
	data, err := os.ReadFile(fp)
	if err != nil {
		http.Error(w, "page not found", http.StatusNotFound)
		return
	}
	s.sendBytes(w, data, "image/png", map[string]string{"Cache-Control": "max-age=3600"})
}

// ── 作业执行（对齐 run_book_job） ─────────────────────────────────────────

func (s *Server) runBookJob(job *bookJob, cfg pipeline.Config, raw []byte, maxTokens int,
	maxPages *int, dpi, concurrency int, prompt, mode string) {
	pagesDir := filepath.Join(s.BookTmp, job.ID, "pages")
	_ = os.MkdirAll(pagesDir, 0o755)
	started := time.Now()
	s.jobsMu.Lock()
	job.PagesDir = pagesDir
	job.Status = "running"
	job.PageLog = []pageLogRow{}
	job.StartedMS = started.UnixMilli()
	s.jobsMu.Unlock()

	cancelled := func() bool { return job.Cancel.Load() }

	onRender := func(page int, png []byte) {
		_ = os.WriteFile(filepath.Join(pagesDir, fmt.Sprintf("p%04d.png", page)), png, 0o644)
		s.jobsMu.Lock()
		if page > job.Total {
			job.Total = page
		}
		s.jobsMu.Unlock()
	}

	onPage := func(page int, res pipeline.PageResult, total int) {
		s.jobsMu.Lock()
		job.PageLog = append(job.PageLog, pageLogRow{
			Chars: len([]rune(res.Text)), Err: res.Err,
			Img: fmt.Sprintf("/api/book/%s/page/%d", job.ID, page),
			MS:  res.MS, OK: res.OK, Page: page,
		})
		slices.SortFunc(job.PageLog, func(a, b pageLogRow) int { return a.Page - b.Page })
		job.Usage = pipeline.MergeUsage(job.Usage, res.Usage)
		job.Done = len(job.PageLog)
		s.jobsMu.Unlock()
	}

	result, err := s.runPDF(context.Background(), cfg, raw, mode, maxPages, dpi, maxTokens,
		concurrency, prompt, onRender, onPage, cancelled)
	if cancelled() {
		s.jobsMu.Lock()
		job.Status = "cancelled"
		s.jobsMu.Unlock()
		return
	}
	if err != nil {
		s.jobsMu.Lock()
		job.Status, job.Error = "error", err.Error()
		s.jobsMu.Unlock()
		return
	}
	markdown := result.Markdown
	outPath := filepath.Join(s.BookTmp, job.ID+".md")
	_ = os.WriteFile(outPath, []byte(markdown), 0o644)
	status := "done"
	if result.Warning != "" {
		status = "error"
	}
	usage := result.Usage
	if usage == nil {
		usage = map[string]any{} // 对齐旧 mapOf 语义：done 阶段 usage 键必现
	}
	s.jobsMu.Lock()
	job.Status, job.Error, job.Markdown = status, result.Warning, markdown
	job.ResultPath = outPath
	job.Usage = usage
	job.ElapsedMS = time.Since(started).Milliseconds()
	job.Total = result.Pages
	s.jobsMu.Unlock()
}
