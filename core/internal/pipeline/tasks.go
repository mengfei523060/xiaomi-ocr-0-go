package pipeline

import (
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"regexp"
	"strings"
	"sync"
	"time"

	"xiaomi-ocr-app/internal/imaging"
	"xiaomi-ocr-app/internal/pdfium"
	"xiaomi-ocr-app/internal/postprocess"
)

// PdfiumLibPath 在进程启动时注入（<macos|linux|windows>/ 分发目录内的随包库）。
var PdfiumLibPath string

// documentPrompt 是整页解析的默认提示词（对齐 Python 版 PROMPTS["document"]）。
const documentPrompt = "Extract all information from the main body of the document image and represent it " +
	"in markdown format, ignoring headers and footers. Tables should be expressed in OTSL " +
	"format, formulas in the document should be represented using LATEX format, and the " +
	"parsing should be organized according to the reading order."

// DefaultMaxTokens 默认输出预算；Defaults 仅供 /api/env 广播给前端（对齐 Python 版 DEFAULTS）。
const DefaultMaxTokens = 4096

var Defaults = map[string]any{
	"max_tokens": DefaultMaxTokens, "temperature": 0.0, "concurrency": 4, "dpi": 150,
}

// DecodeB64 解码 data-URL 或裸 base64。
func DecodeB64(value, label string) ([]byte, error) {
	raw := value
	// 对齐 Python：value.split(",", 1)[-1] —— 永远剥掉首个逗号之前的前缀。
	if i := strings.Index(raw, ","); i >= 0 {
		raw = raw[i+1:]
	}
	if data, err := base64.StdEncoding.DecodeString(raw); err == nil {
		return data, nil
	}
	if data, err := base64.RawStdEncoding.DecodeString(raw); err == nil {
		return data, nil
	}
	return nil, errf("%s 的 base64 无效或被截断", label)
}

// normalizeImage 对应 _image_png：EXIF 矫正 + 等比缩到 ≤2048 + PNG。
func normalizeImage(raw []byte) ([]byte, error) {
	img, err := imaging.Decode(raw)
	if err != nil {
		return nil, err
	}
	return imaging.EncodePNG(imaging.ToRGBA3(imaging.FitToEdge(img, imaging.MaxImageEdge)))
}

// normalizeUploadB64 解码图像入参（data-URL 或裸 base64）并规范化为 PNG。
func normalizeUploadB64(imageB64 string) ([]byte, error) {
	raw, err := DecodeB64(imageB64, "图像")
	if err != nil {
		return nil, err
	}
	return normalizeImage(raw)
}

// DocResult 是整页解析结果（wire 键：mode/markdown/usage）。
type DocResult struct {
	Mode     string
	Markdown string
	Usage    map[string]any
}

// OCRImage 图像任务：page 整页解析（region 版面模式已于 2026-11-30 移除）。
func OCRImage(ctx context.Context, cfg Config, imageB64, mode string, maxTokens int,
	prompt string, slots chan struct{}) (DocResult, error) {
	if mode != "page" {
		return DocResult{}, errf("mode 必须是 page")
	}
	png, err := normalizeUploadB64(imageB64)
	if err != nil {
		return DocResult{}, err
	}
	return OCRImagePNG(ctx, cfg, png, prompt, maxTokens, slots)
}

// OCRImagePNG 用已经渲染/规范化的 PNG 直接执行整页解析（PDF 逐页复用）。
func OCRImagePNG(ctx context.Context, cfg Config, png []byte, prompt string, maxTokens int,
	slots chan struct{}) (DocResult, error) {
	text, usage, err := Chat(ctx, cfg, png, orDefault(prompt, documentPrompt), maxTokens, slots)
	if err != nil {
		return DocResult{}, err
	}
	return DocResult{Mode: "page", Markdown: postprocess.FinalizeDocument(text), Usage: usage}, nil
}

var kieJSONRe = regexp.MustCompile(`(?s)\{.*\}`)

// KIEResult 字段提取结果：成功时 JSON 为 *Ordered（保模型输出键序）；
// 解析失败时 JSON 为 nil，Raw/Warning 携带上下文（对齐 Python 版返回形态）。
// Usage 与 Python 一致：成功/失败路径都原样带出模型 usage。
type KIEResult struct {
	JSON    any
	Raw     string
	Warning string
	Usage   map[string]any
}

// KIEImage 字段提取：schema 有序拼进提示词，返回保持模型输出键序。
func KIEImage(ctx context.Context, cfg Config, imageB64 string, fields []string,
	maxTokens int, slots chan struct{}) (KIEResult, error) {
	png, err := normalizeUploadB64(imageB64)
	if err != nil {
		return KIEResult{}, err
	}
	prompt := "Extract the key information from the document image as a JSON object. Use concise field names. " +
		"Return JSON only; use an empty string for missing values."
	if len(fields) > 0 {
		prompt = "Extract key information in the image\n\nPlease output the key information in JSON format " +
			"according to the following schema:\n" + orderedSchema(fields)
	}
	text, usage, err := Chat(ctx, cfg, png, prompt, maxTokens, slots)
	if err != nil {
		return KIEResult{}, err
	}
	match := kieJSONRe.FindString(text)
	if match == "" {
		return KIEResult{Raw: text, Warning: "模型输出中没有 JSON 对象", Usage: usage}, nil
	}
	data, perr := ParseOrderedJSON(match)
	if perr != nil {
		return KIEResult{Raw: text, Warning: "模型输出中的 JSON 无法解析", Usage: usage}, nil
	}
	if len(fields) > 0 {
		selected := NewOrdered()
		for _, f := range fields {
			if v, ok := data.Get(f); ok {
				selected.Set(f, v)
			} else {
				selected.Set(f, "")
			}
		}
		data = selected
	}
	return KIEResult{JSON: data, Usage: usage}, nil
}

// VQAResult 图像问答结果（wire 键：answer、usage）。
type VQAResult struct {
	Answer string
	Usage  map[string]any
}

// VQAImage 图像问答。
func VQAImage(ctx context.Context, cfg Config, imageB64, question string,
	slots chan struct{}) (VQAResult, error) {
	if strings.TrimSpace(question) == "" {
		return VQAResult{}, errf("请输入关于图像内容的问题")
	}
	png, err := normalizeUploadB64(imageB64)
	if err != nil {
		return VQAResult{}, err
	}
	prompt := strings.TrimSpace(question) + "\nAnswer the question using a single word or phrase."
	text, usage, err := Chat(ctx, cfg, png, prompt, 1024, slots)
	if err != nil {
		return VQAResult{}, err
	}
	return VQAResult{Answer: text, Usage: usage}, nil
}

// PageResult 单页 OCR 结果（page_log 与合并 Markdown 的原料）。
type PageResult struct {
	OK    bool
	Text  string
	Usage map[string]any
	MS    int64
	Err   string
}

// PDFResult 是整本 PDF 的解析结果（wire 键：pages/mode/markdown/usage/
// blank_pages/failed_pages/warning）。
type PDFResult struct {
	Pages       int
	Mode        string
	Markdown    string
	Usage       map[string]any
	BlankPages  int
	FailedPages int
	Warning     string
}

// OCRPdf 渲染并逐页并发解析；onRender/onPage 回调给作业层。
// cancelled 返回 true 时中止（渲染间与每页开始前都会检查）。
func OCRPdf(ctx context.Context, cfg Config, raw []byte, mode string, maxPages *int, dpi,
	maxTokens, concurrency int, prompt string,
	onRender func(page int, png []byte), onPage func(page int, res PageResult, total int),
	cancelled func() bool) (PDFResult, error) {
	if mode != "page" {
		return PDFResult{}, errf("mode 必须是 page")
	}
	if dpi <= 0 || (maxPages != nil && *maxPages < 1) {
		return PDFResult{}, errf("dpi 和 max_pages 必须为正数")
	}
	if !strings.HasPrefix(string(raw[:min(4, len(raw))]), "%PDF") {
		return PDFResult{}, errf("上传的文件不是 PDF")
	}
	if PdfiumLibPath == "" {
		return PDFResult{}, errf("未找到内置 PDFium（macos|linux|windows/ 分发目录）")
	}
	if err := pdfium.Load(PdfiumLibPath); err != nil {
		return PDFResult{}, err
	}
	doc, err := pdfium.Open(raw)
	if err != nil {
		return PDFResult{}, err
	}
	defer pdfium.Close(doc)
	count, err := pdfium.PageCount(doc)
	if err != nil {
		return PDFResult{}, err
	}
	if maxPages != nil && *maxPages < count {
		count = *maxPages
	}

	scale := float64(dpi) / 72.0
	var pagePNGs [][]byte // 送 OCR 的 ≤2048 PNG；nil 表示空白页
	for i := 0; i < count; i++ {
		if cancelled != nil && cancelled() {
			break
		}
		rgba, w, h, err := pdfium.Render(doc, i, scale)
		if err != nil {
			return PDFResult{}, err
		}
		// 行主序 RGBA 缓冲零拷贝包成 image.RGBA
		img := &image.RGBA{Pix: rgba, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
		var png []byte
		if !imaging.IsBlank(img) {
			// 模型用图：等比 ≤2048（预览用图：等比 ≤2200，见 onRender，与 Python 版一致）。
			modelImg := imaging.FitToEdge(img, imaging.MaxImageEdge)
			if png, err = imaging.EncodePNG(imaging.ToRGBA3(modelImg)); err != nil {
				return PDFResult{}, err
			}
		} // 空白页 png 保持 nil，不浪费一次全幅编码
		pagePNGs = append(pagePNGs, png)
		if onRender != nil {
			var preview image.Image = img
			if w > 2200 {
				preview = imaging.ResizeRGBA(img, 2200, int(float64(h)*2200/float64(w)))
			}
			if data, err := imaging.EncodePNG(imaging.ToRGBA3(preview)); err == nil {
				onRender(i+1, data)
			}
		}
	}

	if concurrency < 1 {
		concurrency = 1
	}
	slots := make(chan struct{}, concurrency)
	outputs := make([]*PageResult, len(pagePNGs))
	live := []int{}
	for i, pagePNG := range pagePNGs {
		if pagePNG == nil {
			empty := &PageResult{OK: true, Usage: map[string]any{}}
			outputs[i] = empty
			if onPage != nil {
				onPage(i+1, *empty, len(pagePNGs))
			}
		} else {
			live = append(live, i)
		}
	}

	var mu sync.Mutex
	var cancelOnce sync.Once
	cancelledErr := false
	var wg sync.WaitGroup
	for _, i := range live {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res := runPage(ctx, cfg, i, pagePNGs[i], prompt, maxTokens, slots, cancelled)
			if res.cancelled {
				cancelOnce.Do(func() { cancelledErr = true })
				return
			}
			mu.Lock()
			outputs[i] = &res.PageResult
			mu.Unlock()
			if onPage != nil {
				onPage(i+1, res.PageResult, len(pagePNGs))
			}
		}(i)
	}
	wg.Wait()
	if cancelledErr {
		return PDFResult{}, &ApiError{Msg: "cancelled"}
	}

	usage := map[string]any{}
	parts := make([]string, 0, len(outputs))
	failed := 0
	for i, out := range outputs {
		if out == nil {
			continue
		}
		usage = MergeUsage(usage, out.Usage)
		parts = append(parts, fmt.Sprintf("<!-- 第 %d 页 -->\n\n%s", i+1, out.Text))
		if !out.OK {
			failed++
		}
	}
	warning := ""
	if failed > 0 {
		warning = "部分页面解析失败，已保留可恢复的输出。"
	}
	blankCount := 0
	for _, p := range pagePNGs {
		if p == nil {
			blankCount++
		}
	}
	return PDFResult{Pages: len(pagePNGs), Mode: mode,
		Markdown: strings.Join(parts, "\n\n---\n\n"), Usage: usage,
		BlankPages: blankCount, FailedPages: failed, Warning: warning}, nil
}

type pageOutcome struct {
	PageResult
	cancelled bool
}

func runPage(ctx context.Context, cfg Config, i int, png []byte, prompt string, maxTokens int,
	slots chan struct{}, cancelled func() bool) pageOutcome {
	started := time.Now()
	if cancelled != nil && cancelled() {
		return pageOutcome{cancelled: true}
	}
	result, err := OCRImagePNG(ctx, cfg, png, prompt, maxTokens, slots)
	ms := time.Since(started).Milliseconds()
	if err != nil {
		return pageOutcome{PageResult: PageResult{OK: false,
			Text:  fmt.Sprintf("<!-- 第 %d 页解析失败: %v -->", i+1, err),
			Usage: map[string]any{}, MS: ms, Err: err.Error()}}
	}
	return pageOutcome{PageResult: PageResult{OK: true,
		Text: result.Markdown, Usage: result.Usage, MS: ms}}
}

// MergeUsage 递归累加 usage：数值相加、字典递归，其它类型保留原值。
func MergeUsage(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if bm, ok := v.(map[string]any); ok {
			prev, _ := out[k].(map[string]any)
			out[k] = MergeUsage(prev, bm)
			continue
		}
		bf, ok := numeric(v)
		if !ok {
			continue // 非数值：保留 a 侧原值
		}
		af, _ := numeric(out[k])
		out[k] = af + bf
	}
	return out
}

// numeric 把 JSON 的 float64 / Go 的 int、int64 统一成 float64；bool 表示是否数值。
func numeric(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}
