//go:build windows || cgo

// 只在存在真实后端绑定的构建里跑（CGO_ENABLED=0 的 unix 走 stub，dlopen 无从谈起）。
// 验证随包 PDFium 库在根目录 <macos|linux|windows>/ 分发目录内可 dlopen；
// 库文件缺失（如精简检出）时跳过。
package pdfium

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoadBundledLibrary(t *testing.T) {
	dir, name := runtime.GOOS, "libpdfium.so"
	switch runtime.GOOS {
	case "darwin":
		dir, name = "macos", "libpdfium.dylib"
	case "windows":
		name = "pdfium.dll"
	}
	p, err := filepath.Abs(filepath.Join("..", "..", "..", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Skipf("随包库不存在：%s", p)
	}
	if err := Load(p); err != nil {
		t.Fatalf("Load(%s): %v", p, err)
	}
}
