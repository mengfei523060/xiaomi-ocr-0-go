// xiaomi-ocr-app —— Xiaomi-OCR-0 App 的 Go 跨平台实现（Linux / macOS / Windows）。
//
// 结构与 app/（Python 版）一一对应：模型自动对接（Ollama 中的 xiaomi-ocr-0，
// 用户前置安装）、本机 HTTP/SSE 服务、Web 前端。无原生窗口：
// 三平台统一在启动后用系统默认浏览器打开界面（--no-browser 只起服务）。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"xiaomi-ocr-app/internal/model"
	"xiaomi-ocr-app/internal/pipeline"
	"xiaomi-ocr-app/internal/server"
)

func main() {
	var (
		port      int
		host      string
		noBrowser bool
		rootFlag  string
	)
	defPort := 8790
	if v, err := strconv.Atoi(os.Getenv("PORT")); err == nil && v > 0 {
		defPort = v
	}
	flag.IntVar(&port, "port", defPort, "监听端口（被占用时提示换端口）")
	flag.StringVar(&host, "host", "127.0.0.1", "监听地址")
	flag.BoolVar(&noBrowser, "no-browser", false, "只起服务，不自动打开系统浏览器（脚本/服务器用）")
	flag.StringVar(&rootFlag, "root", "", "运行根目录（默认按可执行文件位置解析）")
	flag.Parse()

	root, err := resolveRoot(rootFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[app] "+err.Error())
		os.Exit(1)
	}

	// 随包 PDFium：优先可执行文件同目录（<macos|linux|windows>/ 分发目录，
	// 复制平台目录 + web/ + out/ 即可运行），其次根目录同名平台目录（开发树）。
	pdfiumName := "libpdfium.so"
	switch runtime.GOOS {
	case "darwin":
		pdfiumName = "libpdfium.dylib"
	case "windows":
		pdfiumName = "pdfium.dll"
	}
	for _, cand := range pdfiumCandidates(root, pdfiumName) {
		if fileExists(cand) {
			pipeline.PdfiumLibPath = cand
			break
		}
	}
	if pipeline.PdfiumLibPath == "" {
		fmt.Fprintln(os.Stderr, "[app] 警告：未找到内置 PDFium（应与可执行文件同在 macos/|linux/|windows/ 目录），PDF 解析将不可用")
	}

	mgr := model.New(resolveOutDir(root))
	srv := server.New(root, mgr.OutDir, mgr)
	urlStr := fmt.Sprintf("http://%s:%d/", host, port)

	httpSrv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", host, port),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ln, err := net.Listen("tcp", httpSrv.Addr)
	if err != nil {
		if detectExisting(host, port) {
			fmt.Printf("App 已在运行：%s\n直接打开该地址即可，无需重复启动；要再起一个实例请用 --port %d\n",
				urlStr, port+1)
			if !noBrowser {
				openInBrowser(urlStr) // 已有实例在跑：直接用浏览器打开它
			}
		} else {
			fmt.Printf("端口 %d 已被其他程序占用：%v\n换一个端口启动：%s --port %d\n",
				port, err, os.Args[0], port+1)
		}
		os.Exit(1)
	}

	fmt.Printf("Xiaomi-OCR-0 App  →  %s\n", urlStr)

	// PID 文件：供 run.sh --stop 优雅关停；只在自己的端口绑定成功后写入。
	// 按端口命名（app-<port>.pid），不同端口的多实例互不覆盖；旧版共享的
	// app.pid 若已陈旧也一并清掉。
	pidFile := filepath.Join(mgr.OutDir, fmt.Sprintf("app-%d.pid", port))
	for _, pf := range []string{pidFile, filepath.Join(mgr.OutDir, "app.pid")} {
		if b, err := os.ReadFile(pf); err == nil && !pidAlive(string(b)) {
			_ = os.Remove(pf) // 陈旧 pid 文件
		}
	}
	if err := os.WriteFile(pidFile, []byte(fmt.Sprint(os.Getpid())), 0o644); err == nil {
		defer func() {
			// 仅当内容仍是本进程 PID 时删除，避免误删新实例的文件。
			if b, e := os.ReadFile(pidFile); e == nil && string(b) == fmt.Sprint(os.Getpid()) {
				_ = os.Remove(pidFile)
			}
		}()
	}

	fmt.Println("打开即用：界面固定使用 Ollama 中的 xiaomi-ocr-0 模型，模型调用只发往本机。Ctrl+C 退出（浏览器页面直接关闭即可）。")

	// 模型运行时检查：Ollama 与 xiaomi-ocr-0 均为用户侧前置（App 不拉起、不下载）。
	// 后台探测一次，缺失时在启动日志给出安装指引。
	go func() {
		out := mgr.ServeStart()
		if ok, _ := out["ok"].(bool); !ok {
			fmt.Fprintf(os.Stderr, "[app] 模型不可用: %v\n", out["error"])
		}
	}()
	fmt.Println("模型运行时：Ollama（推理由 Ollama 按需加载）；若未装模型请先执行: ollama pull longwayxu/xiaomi-ocr-0")

	go httpSrv.Serve(ln)

	// 默认在启动约 400ms 后用系统默认浏览器打开页面（无桌面环境静默失败，
	// 手动开浏览器即可）；Ctrl+C / SIGTERM 退出。
	if !noBrowser {
		time.Sleep(400 * time.Millisecond)
		openInBrowser(urlStr)
	}
	intCh := make(chan os.Signal, 1)
	signal.Notify(intCh, syscall.SIGINT, syscall.SIGTERM)
	<-intCh

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	fmt.Println("\nbye")
}

// resolveRoot 依次尝试：--root/XOC_ROOT、可执行文件所在目录、
// 其上级与上上级（目录版二进制在 core/bin/，根可能高两级）、
// 当前工作目录（取第一个含 web/ 的）。
func resolveRoot(flagVal string) (string, error) {
	var candidates []string
	if flagVal != "" {
		candidates = append(candidates, flagVal)
	}
	if env := os.Getenv("XOC_ROOT"); env != "" {
		candidates = append(candidates, env)
	}
	if exe, err := os.Executable(); err == nil {
		if abs, err := filepath.EvalSymlinks(exe); err == nil {
			exe = abs
		}
		exeDir := filepath.Dir(exe)
		// 目录版二进制在 core/bin/——根目录可能高两级
		candidates = append(candidates, exeDir, filepath.Dir(exeDir), filepath.Dir(filepath.Dir(exeDir)))
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, cwd)
	}
	for _, c := range candidates {
		if st, err := os.Stat(filepath.Join(c, "web", "index.html")); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("找不到运行资源（web/ 目录）；请用 --root 指定包含 web/ model/ 的目录")
}

// resolveOutDir 选择可写运行目录 root/out。可用 XOC_OUT 覆盖。
func resolveOutDir(root string) string {
	if v := os.Getenv("XOC_OUT"); v != "" {
		_ = os.MkdirAll(v, 0o755)
		return v
	}
	dir := filepath.Join(root, "out")
	_ = os.MkdirAll(dir, 0o755) // books/ 子目录由 server.New 建立（启动时清空重建）
	return dir
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// pdfiumCandidates PDFium 库查找顺序：可执行文件同目录（分发拷贝布局）
// → 根目录下的平台目录（开发树 go/macos/ 等）。
func pdfiumCandidates(root, name string) []string {
	var out []string
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), name))
	}
	return append(out, filepath.Join(root, model.PlatformDir(), name))
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// pidAlive 判断 pid 文件里的进程是否仍存活。
func pidAlive(pidStr string) bool {
	pid, err := strconv.Atoi(strings.TrimSpace(pidStr))
	if err != nil || pid <= 0 {
		return false
	}
	if runtime.GOOS == "windows" {
		// Windows 上 Signal(0) 恒返回错误、无法廉价探测；pid 文件只被 unix 的
		// run.sh --stop 消费，这里保守视为存活（新实例绑定端口后会自行覆写）。
		return true
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// detectExisting 判断该端口上的监听者是否就是本 App（GET /api/env 标记）。
func detectExisting(host string, port int) bool {
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(host, fmt.Sprint(port)), Path: "/api/env"}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(u.String())
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var data map[string]any
	if json.NewDecoder(resp.Body).Decode(&data) != nil {
		return false
	}
	return data["app"] == "xiaomi-ocr-app"
}

func openInBrowser(u string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("open", u).Start()
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	default:
		_ = exec.Command("xdg-open", u).Start()
	}
}
