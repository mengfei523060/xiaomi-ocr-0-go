// 自研可分离 Catmull-Rom 重采样（三次卷积，B=0/C=0.5 的 BC-spline）。
//
// 取代原先 vendor 的 golang.org/x/image/draw.CatmullRom，使 core 只剩 Go 标准库。
// 约定与常见实现一致：以目标像素为中心取窗，核宽按缩小倍率自动展宽做抗锯齿，
// 每个目标像素的权重归一化；累加在预乘 16bit 空间进行，避免半透明边缘变暗。
// 两趟 separable：先纵后横，中间态为 16bit 预乘缓冲（无二次量化损失），峰值内存 = 源宽×目标高×8B。
package imaging

import (
	"image"
	"image/draw"
	"math"
	"runtime"
	"sync"
)

// catmullRom 三次 Catmull-Rom 核，支撑域 [0,2)。
func catmullRom(t float64) float64 {
	if t < 1 {
		return ((1.5*t - 2.5) * t * t) + 1
	}
	return ((-0.5*t+2.5)*t-4)*t + 2
}

// taps 是一个目标像素（列或行）对应的源索引区间与归一化权重。
type taps struct {
	start int32
	w     []float64
}

// buildTaps 计算一维重采样表。srcLen/dstLen 为源与目标的该维长度。
func buildTaps(srcLen, dstLen int) []taps {
	if srcLen < 1 || dstLen < 1 {
		return make([]taps, dstLen)
	}
	scale := float64(srcLen) / float64(dstLen)
	support, argScale := 2.0, 1.0
	if scale > 1 { // 缩小：展宽核，保证每个源像素都被采到
		support *= scale
		argScale = 1 / scale
	}
	out := make([]taps, dstLen)
	for x := 0; x < dstLen; x++ {
		center := (float64(x)+0.5)*scale - 0.5
		lo := int(math.Floor(center - support))
		if lo < 0 {
			lo = 0
		}
		hi := int(math.Ceil(center + support))
		if hi > srcLen-1 {
			hi = srcLen - 1
		}
		w := make([]float64, hi-lo+1)
		sum := 0.0
		for k := lo; k <= hi; k++ {
			t := math.Abs(float64(k)-center) * argScale
			if t >= 2 {
				continue
			}
			v := catmullRom(t)
			w[k-lo] = v
			sum += v
		}
		if sum != 0 {
			for i := range w {
				w[i] /= sum
			}
		}
		out[x] = taps{start: int32(lo), w: w}
	}
	return out
}

// resize 等重采样到 w×h。输入非 RGBA 时先经标准库快速通路转 RGBA。
func resize(img image.Image, w, h int) image.Image {
	src := asRGBA(img)
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	tx, ty := buildTaps(sw, w), buildTaps(sh, h)

	// 纵趟：sw × sh → sw × h（16bit 预乘中间态，避免二次量化）
	tmp := make([]uint16, sw*h*4)
	// 横趟：sw × h → w × h
	dst := image.NewRGBA(image.Rect(0, 0, w, h))

	bands := runtime.GOMAXPROCS(0)
	if bands > 8 {
		bands = 8
	}
	if h < 256 || w < 64 {
		bands = 1
	}
	per := (h + bands - 1) / bands
	var wg sync.WaitGroup
	for b := 0; b < bands; b++ {
		y0, y1 := b*per, min((b+1)*per, h)
		if y0 >= y1 {
			continue
		}
		wg.Add(1)
		go func(y0, y1 int) {
			defer wg.Done()
			resampleY(src, tmp, sw, ty, y0, y1)
			resampleX(tmp, sw, dst, tx, y0, y1)
		}(y0, y1)
	}
	wg.Wait()
	return dst
}

// resampleY 纵向重采样 [y0,y1) 段目标行（横向尺寸不变），写入 16bit 中间态。
func resampleY(src *image.RGBA, tmp []uint16, sw int, ty []taps, y0, y1 int) {
	sh := src.Bounds().Dy()
	if sw == 0 || sh == 0 {
		return
	}
	sp, sStr := src.Pix, src.Stride // asRGBA 保证 Min 为 (0,0)，可直接线性寻址
	var acc [4]float64
	for dy := y0; dy < y1; dy++ {
		tp := &ty[dy]
		for x := 0; x < sw; x++ {
			acc = [4]float64{}
			for i, wgt := range tp.w {
				if wgt == 0 {
					continue
				}
				sy := int(tp.start) + i
				if sy < 0 {
					sy = 0
				} else if sy >= sh {
					sy = sh - 1
				}
				o := sy*sStr + x*4
				acc[0] += wgt * float64(sp[o])
				acc[1] += wgt * float64(sp[o+1])
				acc[2] += wgt * float64(sp[o+2])
				acc[3] += wgt * float64(sp[o+3])
			}
			p := (dy*sw + x) * 4
			for c := 0; c < 4; c++ {
				// 8bit 源 → 16bit 中间态：×257 精确升位
				tmp[p+c] = clamp16(acc[c]) * 257
			}
		}
	}
}

// resampleX 横向重采样 [y0,y1) 段目标行，源为纵趟的 16bit 中间态。
func resampleX(tmp []uint16, tmpW int, dst *image.RGBA, tx []taps, y0, y1 int) {
	dp, dStr := dst.Pix, dst.Stride
	dw := dst.Bounds().Dx()
	for dy := y0; dy < y1; dy++ {
		for dx := 0; dx < dw; dx++ {
			tp := &tx[dx]
			var acc [4]float64
			for i, wgt := range tp.w {
				if wgt == 0 {
					continue
				}
				sx := int(tp.start) + i
				if sx < 0 {
					sx = 0
				} else if sx >= tmpW {
					sx = tmpW - 1
				}
				o := (dy*tmpW + sx) * 4
				acc[0] += wgt * float64(tmp[o])
				acc[1] += wgt * float64(tmp[o+1])
				acc[2] += wgt * float64(tmp[o+2])
				acc[3] += wgt * float64(tmp[o+3])
			}
			p := dy*dStr + dx*4
			dp[p] = clamp8(acc[0])
			dp[p+1] = clamp8(acc[1])
			dp[p+2] = clamp8(acc[2])
			dp[p+3] = clamp8(acc[3])
		}
	}
}

// clamp16：纵趟加权和（8bit 域）钳位后写入 16bit 中间态。
func clamp16(v float64) uint16 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint16(v + 0.5)
}

// clamp8：横趟加权和（16bit 域）四舍五入回 8bit，必须先钳位——
// Catmull-Rom 负叶（t∈(1.83,2) 权重为负）可让归一化加权和越过 [0,65535]，
// 直接转 uint8 会回绕（白像素翻黑）。原 x/image/draw 内部饱和，行为一致。
func clamp8(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 65535 {
		return 255
	}
	return uint8((v + 128) / 257)
}

// asRGBA 借标准库 image/draw 的生成快速通路（RGB/Gray/Paletted/NRGBA/YCbCr…）
// 把任意源转成连续存储的 *image.RGBA，重采样即可直接按 Pix 寻址。
func asRGBA(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok && rgba.Bounds().Min == (image.Point{}) {
		return rgba
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}
