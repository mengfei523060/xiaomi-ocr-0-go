// Package imaging 移植 Python 版图像预处理，只用 Go 标准库：
//   - 解码（png/jpeg/gif）+ EXIF 方向矫正（ImageOps.exif_transpose）
//     其余格式（webp/bmp/tiff…）由网页端统一转成 PNG 后再上传，见 web/app.js
//   - fit_image：等比缩到最长边 ≤2048（对应 core/vendor/cropping.py）
//   - PrepareImage：Ollama 原生通道使用的 16px patch / 2x merge 动态网格
//     （对应 core/vendor/ollama_backend.py 的 prepare_image）
//   - PNG 编码
package imaging

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"

	_ "image/gif"
	_ "image/jpeg"
)

const MaxImageEdge = 2048

// Decode 解码受支持格式并做 EXIF 方向矫正，返回 RGBA 图像。
func Decode(raw []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("无法解码图像（内置解码器支持 PNG / JPEG / GIF；"+
			"WebP、BMP 等请在网页里选择文件，浏览器会自动转为 PNG）: %w", err)
	}
	return applyOrientation(img, jpegOrientation(raw)), nil
}

// FitToEdge 等比缩小到最长边不超过 maxEdge（不放大），对齐 PIL thumbnail(LANCZOS)。
func FitToEdge(img image.Image, maxEdge int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxEdge && h <= maxEdge {
		return img
	}
	scale := math.Min(float64(maxEdge)/float64(w), float64(maxEdge)/float64(h))
	nw, nh := int(float64(w)*scale), int(float64(h)*scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	return resize(img, nw, nh)
}

// ResizeRGBA 按指定尺寸缩放（PIL 的 resize，非 thumbnail：允许任意目标尺寸）。
func ResizeRGBA(img image.Image, w, h int) image.Image {
	b := img.Bounds()
	if b.Dx() == w && b.Dy() == h {
		return img
	}
	return resize(img, w, h)
}

// ToRGBA3 转为无 alpha 通道的 RGBA 像素图（对应 PIL 的 convert("RGB")）。
func ToRGBA3(img image.Image) *image.RGBA {
	return asRGBA(img)
}

// EncodePNG 把图像编成 PNG 字节。
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// IsBlank 判断是否整幅近白（所有像素完全相同且各通道 ≥240），
// 对齐 PIL 的 all(low == high and low >= 240 for low, high in getextrema())。
func IsBlank(img image.Image) bool {
	b := img.Bounds()
	first := true
	var r0, g0, b0 uint8
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			r8, g8, b8 := uint8(r>>8), uint8(g>>8), uint8(bl>>8)
			if first {
				r0, g0, b0, first = r8, g8, b8, false
				continue
			}
			if r8 != r0 || g8 != g0 || b8 != b0 {
				return false
			}
		}
	}
	if first { // 空图按空白处理
		return true
	}
	return r0 >= 240 && g0 >= 240 && b0 >= 240
}

// ── Ollama 原生通道的动态网格预缩放（ollama_backend.prepare_image 的移植） ──

// PrepareImageForOllama 对齐 32px 网格并限制总像素，返回 PNG 与视觉 token 数。
func PrepareImageForOllama(img image.Image) (pngBytes []byte, visualTokens int, err error) {
	b := img.Bounds()
	h, w := float64(b.Dy()), float64(b.Dx())
	if w <= 0 || h <= 0 {
		return nil, 0, errors.New("图像尺寸无效")
	}
	if math.Max(h, w)/math.Min(h, w) > 200 {
		return nil, 0, errors.New("图像宽高比超过 Qwen3.5 的 200 倍上限")
	}
	const factor, minPixels, maxPixels = 32.0, 65536.0, 16777216.0
	rh := math.Round(h/factor) * factor
	rw := math.Round(w/factor) * factor
	if rh*rw > maxPixels {
		beta := math.Sqrt(h * w / maxPixels)
		rh = math.Max(factor, math.Floor(h/beta/factor)*factor)
		rw = math.Max(factor, math.Floor(w/beta/factor)*factor)
	} else if rh*rw < minPixels {
		beta := math.Sqrt(minPixels / (h * w))
		rh = math.Ceil(h*beta/factor) * factor
		rw = math.Ceil(w*beta/factor) * factor
	}
	if int(rw) != b.Dx() || int(rh) != b.Dy() {
		img = ResizeRGBA(img, int(rw), int(rh))
	}
	pngBytes, err = EncodePNG(ToRGBA3(img))
	if err != nil {
		return nil, 0, err
	}
	return pngBytes, int(rh*rw) / int(factor*factor), nil
}

// ── EXIF 方向（最小实现：JPEG APP1/TIFF orientation 标签） ────────────────

// jpegOrientation 从 JPEG 的 APP1 Exif 头读取 orientation，缺省返回 1。
func jpegOrientation(raw []byte) int {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(raw) {
		if raw[i] != 0xFF {
			return 1
		}
		marker := raw[i+1]
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD9) { // 无长度段
			i += 2
			continue
		}
		segLen := int(binary.BigEndian.Uint16(raw[i+2 : i+4]))
		if segLen < 2 || i+2+segLen > len(raw) {
			return 1
		}
		seg := raw[i+4 : i+2+segLen]
		if marker == 0xE1 && len(seg) > 6 && string(seg[:4]) == "Exif" {
			return orientationFromTIFF(seg[6:])
		}
		i += 2 + segLen
	}
	return 1
}

func orientationFromTIFF(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(t[:4]) {
	case "II\x2a\x00":
		order = binary.LittleEndian
	case "MM\x00\x2a":
		order = binary.BigEndian
	default:
		return 1
	}
	ifdOff := int(order.Uint32(t[4:8]))
	if ifdOff < 8 || ifdOff+2 > len(t) {
		return 1
	}
	count := int(order.Uint16(t[ifdOff : ifdOff+2]))
	for e := 0; e < count; e++ {
		off := ifdOff + 2 + e*12
		if off+12 > len(t) {
			return 1
		}
		if order.Uint16(t[off:off+2]) == 0x0112 { // orientation
			return int(order.Uint16(t[off+8 : off+10]))
		}
	}
	return 1
}

// applyOrientation 按 EXIF orientation(1~8) 旋转/翻转。
func applyOrientation(img image.Image, orient int) image.Image {
	if orient <= 1 || orient > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	src := ToRGBA3(img)
	rot90 := orient >= 5
	dstW, dstH := w, h
	if rot90 {
		dstW, dstH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		for x := 0; x < dstW; x++ {
			var sx, sy int
			switch orient {
			case 2: // 水平翻转
				sx, sy = w-1-x, y
			case 3: // 旋转 180°
				sx, sy = w-1-x, h-1-y
			case 4: // 垂直翻转
				sx, sy = x, h-1-y
			case 5: // 沿左上-右下对角线镜像
				sx, sy = y, x
			case 6: // 顺时针 90°
				sx, sy = y, h-1-x
			case 7: // 沿右上-左下对角线镜像
				sx, sy = w-1-y, h-1-x
			case 8: // 逆时针 90°
				sx, sy = w-1-y, x
			}
			dst.SetRGBA(x, y, src.RGBAAt(sx+b.Min.X, sy+b.Min.Y))
		}
	}
	return dst
}
