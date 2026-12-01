package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"xiaomi-ocr-app/internal/model"
	"xiaomi-ocr-app/internal/pipeline"
)

// book 作业生命周期的 wire 快照测试（Phase 0 的“钉子”）：
// 通过 HTTP 黑盒钉死 /api/book 系列端点的 JSON 键集与稳定值，
// 使后续把 jobs 弱类型 map 重构为 bookJob 强类型后可原样复用本测试，
// wire 变化会立即红。fake runPDF 注入，不依赖 Ollama/PDFium。

func newTestBookServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	srv := New(dir, dir, model.New(dir))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

func postBook(t *testing.T, ts *httptest.Server) map[string]any {
	t.Helper()
	pdfB64 := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake"))
	body := fmt.Sprintf(`{"config":{"backend":"ollama","base_url":"http://127.0.0.1:11434",`+
		`"model":"xiaomi-ocr-0:latest"},"pdf_base64":"%s","pdf_name":"t.pdf"}`, pdfB64)
	resp, err := http.Post(ts.URL+"/api/book", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /api/book = %d: %s", resp.StatusCode, b)
	}
	return decodeJSON(t, resp.Body)
}

func getJSON(t *testing.T, ts *httptest.Server, path string) map[string]any {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s = %d: %s", path, resp.StatusCode, b)
	}
	return decodeJSON(t, resp.Body)
}

func decodeJSON(t *testing.T, r io.Reader) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.NewDecoder(r).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantKeys(t *testing.T, obj map[string]any, want ...string) {
	t.Helper()
	got := make([]string, 0, len(obj))
	for k := range obj {
		got = append(got, k)
	}
	sort.Strings(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("JSON 键集 = %v，应为 %v", got, want)
	}
}

// waitStatus 轮询直到 status == want（或超时），返回最后一次载荷。
func waitStatus(t *testing.T, ts *httptest.Server, id, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var job map[string]any
	for time.Now().Before(deadline) {
		job = getJSON(t, ts, "/api/book/"+id)
		if job["status"] == want {
			return job
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待 status=%s 超时，最后载荷: %v", want, job)
	return job
}

// runPDF 假实现共用的成功载荷（与 pipeline.OCRPdf 的返回一致）。
func fakePDFResult(markdown string, usage map[string]any) pipeline.PDFResult {
	return pipeline.PDFResult{Pages: 2, Mode: "page", Markdown: markdown, Usage: usage}
}

func TestBookStartResponse(t *testing.T) {
	_, ts := newTestBookServer(t)
	// 不注入 fake：真实 OCRPdf 会因未加载 PDFium 立即失败；
	// 只断言 POST 响应自身的 wire 形状（此刻多为 queued/running 竞态，忽略）。
	out := postBook(t, ts)
	wantKeys(t, out, "concurrency", "id", "mode", "source")
	if out["mode"] != "page" || out["source"] != "t.pdf" {
		t.Errorf("POST 响应异常: %v", out)
	}
}

func TestBookJobDoneWireShape(t *testing.T) {
	srv, ts := newTestBookServer(t)
	srv.runPDF = func(ctx context.Context, cfg pipeline.Config, raw []byte, mode string, maxPages *int,
		dpi, maxTokens, concurrency int, prompt string,
		onRender func(page int, png []byte), onPage func(page int, res pipeline.PageResult, total int),
		cancelled func() bool) (pipeline.PDFResult, error) {
		if string(raw) != "%PDF-1.4 fake" {
			t.Errorf("runPDF 收到的原始字节异常: %q", raw)
		}
		onRender(1, []byte("png1"))
		onRender(2, []byte("png2"))
		onPage(1, pipeline.PageResult{OK: true, Text: "甲页", Usage: map[string]any{"total_tokens": 10}, MS: 12}, 2)
		onPage(2, pipeline.PageResult{OK: false, Text: "<!-- 第 2 页解析失败 -->",
			Usage: map[string]any{}, MS: 7, Err: "boom"}, 2)
		return fakePDFResult("甲页\n\n---\n\n乙页", map[string]any{"total_tokens": 10}), nil
	}

	id := postBook(t, ts)["id"].(string)
	job := waitStatus(t, ts, id, "done")

	wantKeys(t, job,
		"cancel", "concurrency", "created", "done", "elapsed_ms", "error",
		"has_markdown", "mode", "model", "page_log", "result_path",
		"source", "started_ms", "status", "total", "usage")
	if job["status"] != "done" || job["done"] != float64(2) || job["total"] != float64(2) {
		t.Errorf("done/total 异常: %v", job)
	}
	if job["error"] != "" { // done 阶段 error 键必须存在（无警告时为空串）
		t.Errorf("done 阶段 error 应为空串: %#v", job["error"])
	}
	if job["has_markdown"] != true || job["cancel"] != false {
		t.Errorf("has_markdown/cancel 异常: %v", job)
	}
	if job["model"] != "xiaomi-ocr-0:latest" || job["source"] != "t.pdf" || job["mode"] != "page" {
		t.Errorf("model/source/mode 异常: %v", job)
	}
	rows, _ := job["page_log"].([]any)
	if len(rows) != 2 {
		t.Fatalf("page_log 行数 = %d，应为 2", len(rows))
	}
	row0, _ := rows[0].(map[string]any)
	wantKeys(t, row0, "chars", "error", "img", "ms", "ok", "page")
	if row0["page"] != float64(1) || row0["ok"] != true || row0["error"] != "" ||
		row0["img"] != fmt.Sprintf("/api/book/%s/page/1", id) {
		t.Errorf("page_log[0] 异常: %v", row0)
	}
	row1, _ := rows[1].(map[string]any)
	if row1["ok"] != false || row1["error"] != "boom" {
		t.Errorf("page_log[1] 失败行异常: %v", row1)
	}
	usage, _ := job["usage"].(map[string]any)
	if usage["total_tokens"] != float64(10) {
		t.Errorf("usage 异常: %v", usage)
	}

	// /raw 载荷
	raw := getJSON(t, ts, "/api/book/"+id+"/raw")
	wantKeys(t, raw, "chars", "elapsed_ms", "id", "markdown", "status")
	if raw["markdown"] != "甲页\n\n---\n\n乙页" || raw["chars"] != float64(11) ||
		raw["status"] != "done" || raw["id"] != id {
		t.Errorf("/raw 载荷异常: %v", raw)
	}

	// 落盘副作用：合并 Markdown 与逐页 PNG
	md, err := os.ReadFile(filepath.Join(srv.BookTmp, id+".md"))
	if err != nil || string(md) != "甲页\n\n---\n\n乙页" {
		t.Errorf("落盘 .md 异常: %v %q", err, md)
	}
	for _, p := range []string{"p0001.png", "p0002.png"} {
		if _, err := os.Stat(filepath.Join(srv.BookTmp, id, "pages", p)); err != nil {
			t.Errorf("缺页图 %s: %v", p, err)
		}
	}
	// status 载荷不得含内部键
	for _, leak := range []string{"markdown", "pages_dir"} {
		if _, ok := job[leak]; ok {
			t.Errorf("status 泄漏内部键 %s", leak)
		}
	}
}

func TestBookJobCancelWire(t *testing.T) {
	srv, ts := newTestBookServer(t)
	srv.runPDF = func(ctx context.Context, cfg pipeline.Config, raw []byte, mode string, maxPages *int,
		dpi, maxTokens, concurrency int, prompt string,
		onRender func(page int, png []byte), onPage func(page int, res pipeline.PageResult, total int),
		cancelled func() bool) (pipeline.PDFResult, error) {
		onPage(1, pipeline.PageResult{OK: true, Text: "一页", Usage: map[string]any{}, MS: 5}, 2)
		for !cancelled() {
			time.Sleep(10 * time.Millisecond)
		}
		return pipeline.PDFResult{}, &pipeline.ApiError{Msg: "cancelled"}
	}

	id := postBook(t, ts)["id"].(string)
	waitStatus(t, ts, id, "running") // 确保已进入作业执行期

	resp, err := http.Post(ts.URL+"/api/book/"+id+"/cancel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out := decodeJSON(t, resp.Body); out["ok"] != true {
		t.Errorf("cancel 响应异常: %v", out)
	}

	job := waitStatus(t, ts, id, "cancelled")
	// 取消态：无 error / elapsed_ms / result_path，但 cancel=true、page_log 保留；
	// 已有完成页时 usage 键存在（哪怕是空对象）。
	wantKeys(t, job,
		"cancel", "concurrency", "created", "done", "has_markdown",
		"mode", "model", "page_log", "source", "started_ms", "status", "total", "usage")
	if job["cancel"] != true {
		t.Errorf("cancel 应为 true: %v", job)
	}

	// 未知作业 404
	resp404, err := http.Get(ts.URL + "/api/book/doesnotexist")
	if err != nil {
		t.Fatal(err)
	}
	defer resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Errorf("未知作业状态码 = %d，应为 404", resp404.StatusCode)
	}
}

// wire 组装纯函数：document/KIE/VQA 的 result 形态与 Python 版逐键一致。
func TestImageWireShapes(t *testing.T) {
	doc := docWire(pipeline.DocResult{Mode: "page", Markdown: "md", Usage: map[string]any{"total_tokens": 3}})
	wantKeys(t, doc, "markdown", "mode", "usage")

	ok := kieWire(pipeline.KIEResult{JSON: map[string]any{"a": "b"}, Usage: map[string]any{"total_tokens": 2}})
	wantKeys(t, ok, "json", "usage")

	bad := kieWire(pipeline.KIEResult{Raw: "text", Warning: "模型输出中没有 JSON 对象", Usage: map[string]any{"total_tokens": 1}})
	wantKeys(t, bad, "json", "raw", "warning", "usage")
	if bad["json"] != nil {
		t.Errorf("KIE 失败形态 json 应为 null: %v", bad["json"])
	}

	vqa := vqaWire(pipeline.VQAResult{Answer: "答", Usage: map[string]any{"total_tokens": 4}})
	wantKeys(t, vqa, "answer", "usage")
}

// 与 Python 对齐：并发完成顺序 ≠ 页序时，page_log 按页号排序输出。
func TestBookPageLogSortedByPage(t *testing.T) {
	srv, ts := newTestBookServer(t)
	srv.runPDF = func(ctx context.Context, cfg pipeline.Config, raw []byte, mode string, maxPages *int,
		dpi, maxTokens, concurrency int, prompt string,
		onRender func(page int, png []byte), onPage func(page int, res pipeline.PageResult, total int),
		cancelled func() bool) (pipeline.PDFResult, error) {
		onPage(2, pipeline.PageResult{OK: true, Text: "乙", Usage: map[string]any{}, MS: 1}, 2)
		onPage(1, pipeline.PageResult{OK: true, Text: "甲", Usage: map[string]any{}, MS: 2}, 2)
		return fakePDFResult("甲乙", map[string]any{}), nil
	}
	id := postBook(t, ts)["id"].(string)
	job := waitStatus(t, ts, id, "done")
	rows, _ := job["page_log"].([]any)
	if len(rows) != 2 {
		t.Fatalf("page_log 行数 = %d，应为 2", len(rows))
	}
	r0, _ := rows[0].(map[string]any)
	r1, _ := rows[1].(map[string]any)
	if r0["page"] != float64(1) || r1["page"] != float64(2) {
		t.Errorf("page_log 未按页号排序: %v %v", r0, r1)
	}
}

// 与 Python 对齐：带警告的完成（status=error 但产物存在）同样出现
// result_path/elapsed_ms/usage 键——Python 是「字段已 set 即出现」。
func TestBookWarningDoneKeys(t *testing.T) {
	srv, ts := newTestBookServer(t)
	warning := "部分页面解析失败，已保留可恢复的输出。"
	srv.runPDF = func(ctx context.Context, cfg pipeline.Config, raw []byte, mode string, maxPages *int,
		dpi, maxTokens, concurrency int, prompt string,
		onRender func(page int, png []byte), onPage func(page int, res pipeline.PageResult, total int),
		cancelled func() bool) (pipeline.PDFResult, error) {
		onPage(1, pipeline.PageResult{OK: false, Text: "<!-- 第 1 页解析失败 -->",
			Usage: map[string]any{}, MS: 3, Err: "boom"}, 1)
		return pipeline.PDFResult{Pages: 1, Mode: "page", Markdown: "部分输出",
			Usage: map[string]any{}, Warning: warning}, nil
	}
	id := postBook(t, ts)["id"].(string)
	job := waitStatus(t, ts, id, "error")
	wantKeys(t, job,
		"cancel", "concurrency", "created", "done", "elapsed_ms", "error", "has_markdown",
		"mode", "model", "page_log", "result_path", "source", "started_ms", "status",
		"total", "usage")
	if job["error"] != warning {
		t.Errorf("warning 态 error 异常: %#v", job["error"])
	}
	if _, err := os.Stat(filepath.Join(srv.BookTmp, id+".md")); err != nil {
		t.Errorf("warning 态应落盘 .md: %v", err)
	}
}

// 与 Python 对齐：ensure_ascii=False —— 响应字节里非 ASCII 与 <>& 原样出现，
// 不得出现 \uXXXX / \u003c 转义（KIE prompt/content 同理）。
func TestChineseBytesNotEscaped(t *testing.T) {
	srv, ts := newTestBookServer(t)
	srv.runPDF = func(ctx context.Context, cfg pipeline.Config, raw []byte, mode string, maxPages *int,
		dpi, maxTokens, concurrency int, prompt string,
		onRender func(page int, png []byte), onPage func(page int, res pipeline.PageResult, total int),
		cancelled func() bool) (pipeline.PDFResult, error) {
		return fakePDFResult("中文 <table>表</table>", map[string]any{}), nil
	}
	id := postBook(t, ts)["id"].(string)
	waitStatus(t, ts, id, "done")
	resp, err := http.Get(ts.URL + "/api/book/" + id + "/raw")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	if !strings.Contains(body, "中文") || !strings.Contains(body, "<table>") {
		t.Errorf("响应应原样输出非 ASCII/HTML 字符: %s", b)
	}
}

func TestBookJobErrorWire(t *testing.T) {
	srv, ts := newTestBookServer(t)
	srv.runPDF = func(ctx context.Context, cfg pipeline.Config, raw []byte, mode string, maxPages *int,
		dpi, maxTokens, concurrency int, prompt string,
		onRender func(page int, png []byte), onPage func(page int, res pipeline.PageResult, total int),
		cancelled func() bool) (pipeline.PDFResult, error) {
		return pipeline.PDFResult{}, &pipeline.ApiError{Msg: "模型服务不可用"}
	}

	id := postBook(t, ts)["id"].(string)
	job := waitStatus(t, ts, id, "error")
	wantKeys(t, job,
		"cancel", "concurrency", "created", "done", "error", "has_markdown",
		"mode", "model", "page_log", "source", "started_ms", "status", "total")
	if job["error"] != "模型服务不可用" {
		t.Errorf("error 载荷异常: %#v", job["error"])
	}
	for _, absent := range []string{"elapsed_ms", "result_path", "usage"} {
		if _, ok := job[absent]; ok {
			t.Errorf("error 态不应含 %s", absent)
		}
	}
}
