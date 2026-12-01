//go:build !windows && cgo

// Unix 侧绑定：dlopen + dlsym。所有 PDFium C API 调用都封装在 C 侧
// （cgo 无法直接调用函数指针字段）。
package pdfium

/*
#cgo CFLAGS: -x c -std=c11
#include <dlfcn.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <stdio.h>

typedef void*   FPDF_DOCUMENT;
typedef void*   FPDF_PAGE;
typedef void*   FPDF_BITMAP;
typedef int32_t FPDF_BOOL;

typedef void         (*fn_InitLibrary)(int32_t version);
typedef FPDF_DOCUMENT(*fn_LoadMemDocument)(const void* data, int size, const char* password);
typedef int          (*fn_GetPageCount)(FPDF_DOCUMENT);
typedef FPDF_PAGE    (*fn_LoadPage)(FPDF_DOCUMENT, int page_index);
typedef FPDF_BOOL    (*fn_GetPageSizeByIndex)(FPDF_DOCUMENT, int page_index, double* width, double* height);
typedef void         (*fn_RenderPageBitmap)(FPDF_BITMAP bitmap, FPDF_PAGE page,
                                            int start_x, int start_y, int size_x, int size_y,
                                            int rotate, int flags);
typedef FPDF_BITMAP  (*fn_BitmapCreate)(int width, int height, int alpha);
typedef void         (*fn_BitmapDestroy)(FPDF_BITMAP);
typedef void*        (*fn_BitmapGetBuffer)(FPDF_BITMAP);
typedef int          (*fn_BitmapGetStride)(FPDF_BITMAP);
typedef void         (*fn_ClosePage)(FPDF_PAGE);
typedef void         (*fn_CloseDocument)(FPDF_DOCUMENT);

static struct {
    void*              handle;
    fn_InitLibrary     init_library;
    fn_LoadMemDocument load_mem;
    fn_GetPageCount    page_count;
    fn_LoadPage        load_page;
    fn_GetPageSizeByIndex page_size;
    fn_RenderPageBitmap render;
    fn_BitmapCreate    bitmap_create;
    fn_BitmapDestroy   bitmap_destroy;
    fn_BitmapGetBuffer bitmap_buffer;
    fn_BitmapGetStride bitmap_stride;
    fn_ClosePage       close_page;
    fn_CloseDocument   close_doc;
} L;

static char g_err[512];
static const char* fail(const char* fmt, ...) {
    va_list ap; va_start(ap, fmt);
    vsnprintf(g_err, sizeof(g_err), fmt, ap);
    va_end(ap);
    return g_err;
}

// 加载并解析符号；幂等。返回 NULL 表示成功。
const char* pdf_load_library(const char* path) {
    if (L.handle) return NULL;
    L.handle = dlopen(path, RTLD_LAZY | RTLD_LOCAL);
    if (!L.handle) return fail("dlopen %s 失败: %s", path, dlerror());
    void** slots[] = {
        (void**)&L.init_library, (void**)&L.load_mem, (void**)&L.page_count,
        (void**)&L.load_page, (void**)&L.page_size, (void**)&L.render,
        (void**)&L.bitmap_create, (void**)&L.bitmap_destroy,
        (void**)&L.bitmap_buffer, (void**)&L.bitmap_stride,
        (void**)&L.close_page, (void**)&L.close_doc,
    };
    const char* names[] = {
        "FPDF_InitLibrary", "FPDF_LoadMemDocument", "FPDF_GetPageCount",
        "FPDF_LoadPage", "FPDF_GetPageSizeByIndex", "FPDF_RenderPageBitmap",
        "FPDFBitmap_Create", "FPDFBitmap_Destroy",
        "FPDFBitmap_GetBuffer", "FPDFBitmap_GetStride",
        "FPDF_ClosePage", "FPDF_CloseDocument",
    };
    for (size_t i = 0; i < sizeof(slots)/sizeof(slots[0]); i++) {
        *slots[i] = dlsym(L.handle, names[i]);
        if (!*slots[i]) return fail("libpdfium 缺少符号 %s", names[i]);
    }
    L.init_library(1);
    return NULL;
}

static FPDF_DOCUMENT open_doc(const uint8_t* data, int len) {
    FPDF_DOCUMENT doc = L.load_mem(data, len, NULL);
    if (!doc) fail("无法打开 PDF（FPDF_LoadMemDocument 失败）");
    return doc;
}

// 打开文档句柄。raw 内存在句柄使用期间必须保持有效（PDFium 惰性读取源缓冲）。
// 返回 0 表示失败。
uintptr_t pdf_open(const uint8_t* data, int len) {
    return (uintptr_t)open_doc(data, len);
}

int pdf_page_count(uintptr_t doc) {
    if (!doc) { fail("无效文档句柄"); return -1; }
    return L.page_count((FPDF_DOCUMENT)doc);
}

void pdf_close(uintptr_t doc) {
    if (doc) L.close_doc((FPDF_DOCUMENT)doc);
}

// 渲染第 index（0 起始）页。成功时 *rgba 为 malloc 的行主序 RGBA（alpha=255），
// 调用方负责 free；出错返回 0。flags 固定 FPDF_ANNOT，与 pypdfium2 默认一致。
int pdf_render(uintptr_t doc, int index, double scale,
               uint8_t** rgba, int* width, int* height) {
    *rgba = NULL; *width = *height = 0;
    if (!doc) { fail("无效文档句柄"); return 0; }
    FPDF_DOCUMENT d = (FPDF_DOCUMENT)doc;
    int rc = 0;
    FPDF_PAGE page = NULL;
    FPDF_BITMAP bitmap = NULL;
    if (index < 0 || index >= L.page_count(d)) { fail("页码越界"); goto done; }
    double w = 0, h = 0;
    if (!L.page_size(d, index, &w, &h)) { fail("无法读取页面尺寸"); goto done; }
    int pw = (int)(w * scale + 0.5), ph = (int)(h * scale + 0.5);
    if (pw < 1) pw = 1;
    if (ph < 1) ph = 1;
    page = L.load_page(d, index);
    if (!page) { fail("无法加载页面"); goto done; }
    bitmap = L.bitmap_create(pw, ph, 0);   // BGRA、不透明
    if (!bitmap) { fail("无法创建位图"); goto done; }
    L.render(bitmap, page, 0, 0, pw, ph, 0, 0x02);  // FPDF_ANNOT
    uint8_t* buf = (uint8_t*)L.bitmap_buffer(bitmap);
    int stride = L.bitmap_stride(bitmap);
    uint8_t* out = (uint8_t*)malloc((size_t)pw * ph * 4);
    if (!buf || !out) { free(out); fail("位缓冲不可用"); goto done; }
    for (int y = 0; y < ph; y++) {
        const uint8_t* row = buf + (size_t)y * stride;
        uint8_t* dst = out + (size_t)y * pw * 4;
        for (int x = 0; x < pw; x++) {          // BGRA(B,G,R,A) → RGBA
            dst[x*4+0] = row[x*4+2];
            dst[x*4+1] = row[x*4+1];
            dst[x*4+2] = row[x*4+0];
            dst[x*4+3] = 255;
        }
    }
    *rgba = out; *width = pw; *height = ph;
    rc = 1;
done:
    if (bitmap) L.bitmap_destroy(bitmap);
    if (page) L.close_page(page);
    return rc;
}

const char* pdf_last_error(void) { return g_err; }
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

func loadLib(path string) error {
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))
	if err := C.pdf_load_library(cPath); err != nil {
		return errors.New(C.GoString(err))
	}
	return nil
}

func openDoc(raw []byte) (uintptr, error) {
	doc := C.pdf_open((*C.uint8_t)(unsafe.Pointer(&raw[0])), C.int(len(raw)))
	if doc == 0 {
		return 0, errors.New(C.GoString(C.pdf_last_error()))
	}
	return uintptr(doc), nil
}

func closeDoc(doc uintptr) {
	C.pdf_close(C.uintptr_t(doc))
}

func pageCountDoc(doc uintptr) (int, error) {
	n := C.pdf_page_count(C.uintptr_t(doc))
	if n < 0 {
		return 0, errors.New(C.GoString(C.pdf_last_error()))
	}
	return int(n), nil
}

func renderDoc(doc uintptr, index int, scale float64) ([]byte, int, int, error) {
	var cBuf *C.uint8_t
	var cW, cH C.int
	ok := C.pdf_render(C.uintptr_t(doc), C.int(index), C.double(scale), &cBuf, &cW, &cH)
	if ok == 0 {
		return nil, 0, 0, fmt.Errorf("渲染第 %d 页失败: %s", index+1, C.GoString(C.pdf_last_error()))
	}
	defer C.free(unsafe.Pointer(cBuf))
	n := int(cW) * int(cH) * 4
	return C.GoBytes(unsafe.Pointer(cBuf), C.int(n)), int(cW), int(cH), nil
}
