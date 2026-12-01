package imaging

import (
	"image"
	"image/color"
	"testing"
)

// 回归：横趟写入必须先钳位。Catmull-Rom 负叶可让归一化加权和越过 [0,65535]，
// 修复前 uint8 直写会回绕——实测 50→51 的黑白条纹图中 acc=65851.6 的
// 白像素被写成 0。本测试用条纹源图走真实 ResizeRGBA 链路，
// 与独立的「加权和 + 钳位」期望逐像素比对（同包可直接复用 buildTaps）。
func TestResizeClampsOvershoot(t *testing.T) {
	cases := []struct{ srcW, dstW int }{{50, 51}, {51, 50}, {101, 100}, {200, 199}, {337, 338}}
	for _, c := range cases {
		for phase := 0; phase < 2; phase++ {
			v := func(x int) uint8 {
				if (x+phase)%2 == 0 {
					return 255
				}
				return 0
			}
			src := image.NewRGBA(image.Rect(0, 0, c.srcW, 1))
			for x := 0; x < c.srcW; x++ {
				src.SetRGBA(x, 0, color.RGBA{v(x), v(x), v(x), 255})
			}
			dst, ok := ResizeRGBA(src, c.dstW, 1).(*image.RGBA)
			if !ok {
				t.Fatalf("ResizeRGBA(%d→%d) 未返回 *image.RGBA", c.srcW, c.dstW)
			}
			tx := buildTaps(c.srcW, c.dstW)
			for dx := 0; dx < c.dstW; dx++ {
				tp := &tx[dx]
				var acc float64
				for i, wgt := range tp.w {
					if wgt == 0 {
						continue
					}
					sx := int(tp.start) + i
					if sx < 0 {
						sx = 0
					} else if sx >= c.srcW {
						sx = c.srcW - 1
					}
					acc += wgt * float64(v(sx)) * 257 // 纵趟对单行图恒等，中间态 = v×257
				}
				if got, want := dst.RGBAAt(dx, 0).R, clamp8(acc); got != want {
					t.Errorf("srcW=%d dstW=%d phase=%d dx=%d: got %d want %d (acc=%.1f)",
						c.srcW, c.dstW, phase, dx, got, want, acc)
				}
			}
		}
	}
}
