//go:build !windows && !cgo

// unix 且 CGO_ENABLED=0 的构建没有 dlopen 绑定：提供占位实现，
// PDF 功能在运行时报「当前平台没有 PDFium 绑定」，App 其余功能照常
// （与此前「函数指针表为 nil」的降级行为一致）。
package pdfium

import "errors"

var errNoBackend = errors.New("当前平台没有 PDFium 绑定")

func loadLib(string) error              { return errNoBackend }
func openDoc([]byte) (uintptr, error)   { return 0, errNoBackend }
func closeDoc(uintptr)                  {}
func pageCountDoc(uintptr) (int, error) { return 0, errNoBackend }
func renderDoc(uintptr, int, float64) ([]byte, int, int, error) {
	return nil, 0, 0, errNoBackend
}
