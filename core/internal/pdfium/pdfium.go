// Package pdfium 动态加载随包分发的平台 PDFium 库（Linux: libpdfium.so、
// macOS: libpdfium.dylib、Windows: pdfium.dll），提供渲染 PDF 页面为 PNG
// 所需的最小 C API 绑定。库路径在运行时按可执行文件位置解析，避免
// install_name/rpath 打包问题。
//
// 平台绑定按 build tag 三选一直接提供 loadLib/openDoc/closeDoc/pageCountDoc/renderDoc：
//   - pdfium_unix.go    (cgo + dlopen，!windows && cgo)
//   - pdfium_windows.go (纯 syscall LoadLibrary/GetProcAddress，windows）
//     因此 CGO_ENABLED=0 的 Windows 构建同样支持 PDF，可直接交叉编译。
//   - pdfium_stub.go    (unix 且无 cgo 的兜底：报「无绑定」，App 其余功能照常)
package pdfium

import (
	"errors"
	"sync"
)

// 渲染串行化：PDFium 非线程安全，统一走全局锁（渲染在 OCR 之前单线程完成，
// 与 Python 版行为一致）。
var mu sync.Mutex

// docs 按句柄 pin 住源字节：FPDF_LoadMemDocument 不拷贝数据，
// 后续惰性解析仍会读这块 Go 内存；若 Go 侧不再引用，GC 会把它回收，
// 导致“无法读取页面尺寸”之类的诡异失败。Close 时解除。
var docs = map[uintptr][]byte{}

// Load 加载平台库（幂等）。
func Load(libPath string) error {
	mu.Lock()
	defer mu.Unlock()
	return loadLib(libPath)
}

// Open 打开文档句柄；raw 内存在 Close 之前必须保持有效。
func Open(raw []byte) (uintptr, error) {
	if len(raw) == 0 {
		return 0, errors.New("PDF 为空")
	}
	mu.Lock()
	defer mu.Unlock()
	doc, err := openDoc(raw)
	if err != nil {
		return 0, err
	}
	docs[doc] = raw // GC pin：句柄存续期间源字节不得被回收
	return doc, nil
}

// Close 释放文档句柄。
func Close(doc uintptr) {
	mu.Lock()
	defer mu.Unlock()
	delete(docs, doc)
	closeDoc(doc)
}

// PageCount 返回文档页数。
func PageCount(doc uintptr) (int, error) {
	mu.Lock()
	defer mu.Unlock()
	return pageCountDoc(doc)
}

// Render 渲染第 index（0 起始）页，返回行主序 RGBA 与宽高。scale = dpi/72。
// 调用方持有 doc 与 raw 的所有权；渲染串行化由内部锁保证。
func Render(doc uintptr, index int, scale float64) (rgba []byte, width, height int, err error) {
	mu.Lock()
	defer mu.Unlock()
	return renderDoc(doc, index, scale)
}
