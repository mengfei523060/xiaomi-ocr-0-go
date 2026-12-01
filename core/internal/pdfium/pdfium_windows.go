//go:build windows && amd64

// Windows 侧绑定：纯 syscall（LoadLibrary + GetProcAddress），不依赖 cgo，
// 因此 CGO_ENABLED=0 也能构建（可在任意平台交叉编译）。调用的导出符号与
// Unix 侧基本一致，仅位图改用 FPDFBitmap_CreateEx 由 Go 侧提供缓冲；x64 cdecl
// 下 syscall 的 Proc.Call（SyscallN）直接调用函数地址。随包的 pdfium.dll（v160）
// 为静态 CRT，无额外运行库依赖（实测无 VCRUNTIME/api-ms 导入）。
package pdfium

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

type winProcs struct {
	dll         *syscall.DLL
	initLibrary *syscall.Proc
	loadMem     *syscall.Proc
	getCount    *syscall.Proc
	loadPage    *syscall.Proc
	pageSize    *syscall.Proc
	renderPage  *syscall.Proc
	bmCreateEx  *syscall.Proc
	bmDestroy   *syscall.Proc
	closePage   *syscall.Proc
	closeDocP   *syscall.Proc
}

var procs *winProcs // 加载成功后非 nil；Load 幂等靠它判断

func loadLib(path string) error {
	if procs != nil {
		return nil
	}
	d, err := syscall.LoadDLL(path)
	if err != nil {
		return fmt.Errorf("LoadLibrary %s 失败: %w", path, err)
	}
	p := &winProcs{dll: d}
	syms := []struct {
		name string
		dst  **syscall.Proc
	}{
		{"FPDF_InitLibrary", &p.initLibrary},
		{"FPDF_LoadMemDocument", &p.loadMem},
		{"FPDF_GetPageCount", &p.getCount},
		{"FPDF_LoadPage", &p.loadPage},
		{"FPDF_GetPageSizeByIndex", &p.pageSize},
		{"FPDF_RenderPageBitmap", &p.renderPage},
		{"FPDFBitmap_CreateEx", &p.bmCreateEx},
		{"FPDFBitmap_Destroy", &p.bmDestroy},
		{"FPDF_ClosePage", &p.closePage},
		{"FPDF_CloseDocument", &p.closeDocP},
	}
	for _, s := range syms {
		proc, e := d.FindProc(s.name)
		if e != nil {
			return fmt.Errorf("pdfium.dll 缺少符号 %s: %w", s.name, e)
		}
		*s.dst = proc
	}
	// 与 Unix 侧一致：FPDF_InitLibrary 传旧版本号 1（多余参数按 cdecl 忽略）。
	p.initLibrary.Call(1)
	procs = p
	return nil
}

func openDoc(raw []byte) (uintptr, error) {
	// 调用期间 &raw[0] 由 syscall 保持存活；此后 PDFium 惰性读该缓冲，
	// 生命周期由共享层的 docs map 钉住（与 Unix 侧同一约定）。
	doc, _, _ := procs.loadMem.Call(uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), 0)
	if doc == 0 {
		return 0, errors.New("无法打开 PDF（FPDF_LoadMemDocument 失败）")
	}
	return doc, nil
}

func closeDoc(doc uintptr) {
	if doc != 0 {
		procs.closeDocP.Call(doc)
	}
}

func pageCountDoc(doc uintptr) (int, error) {
	if doc == 0 {
		return 0, errors.New("无效文档句柄")
	}
	r, _, _ := procs.getCount.Call(doc)
	return int(int32(r)), nil // C 返回 int32：只看低 32 位
}

func renderDoc(doc uintptr, index int, scale float64) ([]byte, int, int, error) {
	if doc == 0 {
		return nil, 0, 0, errors.New("无效文档句柄")
	}
	n, err := pageCountDoc(doc)
	if err != nil {
		return nil, 0, 0, err
	}
	if index < 0 || index >= n {
		return nil, 0, 0, errors.New("页码越界")
	}
	var w, h float64
	ok, _, _ := procs.pageSize.Call(doc, uintptr(index),
		uintptr(unsafe.Pointer(&w)), uintptr(unsafe.Pointer(&h)))
	if int32(ok) == 0 {
		return nil, 0, 0, errors.New("无法读取页面尺寸")
	}
	pw, ph := int(w*scale+0.5), int(h*scale+0.5)
	if pw < 1 {
		pw = 1
	}
	if ph < 1 {
		ph = 1
	}
	page, _, _ := procs.loadPage.Call(doc, uintptr(index))
	if page == 0 {
		return nil, 0, 0, errors.New("无法加载页面")
	}
	defer procs.closePage.Call(page)
	// 用 Go 侧位缓冲（FPDFBitmap_BGRA=4，stride=pw*4）：避免把 C 堆指针转回
	// unsafe.Pointer（vet 告警），渲染期间 &buf[0] 由 syscall 钉住。
	buf := make([]byte, pw*4*ph)
	bitmap, _, _ := procs.bmCreateEx.Call(uintptr(pw), uintptr(ph), 4,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(pw*4))
	if bitmap == 0 {
		return nil, 0, 0, errors.New("无法创建位图")
	}
	defer procs.bmDestroy.Call(bitmap)
	procs.renderPage.Call(bitmap, page, 0, 0, uintptr(pw), uintptr(ph), 0, 0x02) // FPDF_ANNOT
	for y := 0; y < ph; y++ {                                                    // BGRA(B,G,R,A) → RGBA：原位换序，省一帧整页分配
		row := buf[y*pw*4:]
		for x := 0; x < pw*4; x += 4 {
			row[x], row[x+2] = row[x+2], row[x]
			row[x+3] = 255
		}
	}
	return buf, pw, ph, nil
}
