package desktop

import "testing"

func TestAuxHeight(t *testing.T) {
	for _, c := range []struct{ h, want int }{{1600, 2144}, {1440, 1920}, {1080, 1440}, {900, 1200}, {2160, 2880}, {2, 16}} {
		if got := auxHeight(c.h); got != c.want {
			t.Errorf("auxHeight(%d) = %d，应为 %d", c.h, got, c.want)
		}
		// UV 平面放得下 V 平面的其余各行。
		if ah := auxHeight(c.h); 2*c.h-ah > ah/2 {
			t.Errorf("h=%d：V 的 %d 行放不进 %d 行的 UV 平面", c.h, 2*c.h-ah, ah/2)
		}
	}
	for _, c := range []struct {
		w, h int
		ok   bool
	}{{2560, 1600, true}, {2560, 1440, true}, {3440, 1440, true}, {3840, 2160, false}, {1920, 1080, true}, {0, 0, false}} {
		if got := auxFits(c.w, c.h); got != c.ok {
			t.Errorf("auxFits(%d, %d) = %v", c.w, c.h, got)
		}
	}
}

// testBGRA 生成 w×h 的彩色图案：每个像素颜色都不同，相邻像素的色度差别很大（像彩色文字的边缘）。
func testBGRA(w, h int) []byte {
	src := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			p := src[(y*w+x)*4:]
			p[0], p[1], p[2], p[3] = byte(x*37+y*11), byte((x^y)*53), byte(x*7+y*91), 255
		}
	}
	return src
}

func TestBGRAToAuxRoundTrip(t *testing.T) {
	const w, h = 40, 30
	src := testBGRA(w, h)
	ah := auxHeight(h)
	dst := make([]byte, w*ah*3/2)
	bgraToAux(dst, w, h, src, w, h, w*4)
	u, v := auxPlanes(dst, w, h)
	for y := range h {
		for x := range w {
			p := src[(y*w+x)*4:]
			_, wu, wv := rgbToYUV(int(p[2]), int(p[1]), int(p[0]))
			if u[y*w+x] != wu || v[y*w+x] != wv {
				t.Fatalf("(%d,%d)：U/V = %d/%d，应为 %d/%d", x, y, u[y*w+x], v[y*w+x], wu, wv)
			}
		}
	}
	// 没用到的 UV 行是 128（中性色度，编码几乎不占码率）。
	used := (2*h - ah) * w
	for i, b := range dst[w*ah+used:] {
		if b != 128 {
			t.Fatalf("UV 平面第 %d 个空余字节为 %d", used+i, b)
		}
	}
}

// 拼回 4:4:4 后每个像素的颜色都接近原图；只用 4:2:0 时相邻像素颜色差别大的地方会偏很多。
func TestAuxToRGBA(t *testing.T) {
	const w, h = 40, 30
	src := testBGRA(w, h)
	nv12 := make([]byte, w*h*3/2)
	bgraToNV12(nv12, w, h, src, w, h, w*4)
	aux := make([]byte, w*auxHeight(h)*3/2)
	bgraToAux(aux, w, h, src, w, h, w*4)
	full, sub := auxToRGBA(nv12[:w*h], aux, w, h), nv12ToRGBA(nv12, w, h)
	worst := func(rgba []byte) int {
		m := 0
		for i := range w * h {
			for k, c := range []int{2, 1, 0} { // RGBA 的 R、G、B 对应 BGRA 的第 2、1、0 个字节
				d := int(rgba[i*4+k]) - int(src[i*4+c])
				m = max(m, d, -d)
			}
		}
		return m
	}
	if e := worst(full); e > 6 {
		t.Errorf("4:4:4 最大误差 %d", e)
	}
	if e := worst(sub); e < 40 {
		t.Errorf("测试图案的 4:2:0 最大误差只有 %d，起不到对比作用", e)
	}
}

func TestBGRAToAuxScaled(t *testing.T) {
	// 纯色画面缩放后色度不变；左右两半不同颜色时，远离分界处各自保持原色。
	const sw, sh, dw, dh = 60, 45, 40, 30
	src := make([]byte, sw*sh*4)
	for y := range sh {
		for x := range sw {
			p := src[(y*sw+x)*4:]
			if x < sw/2 {
				p[0], p[1], p[2] = 0, 0, 255 // 红
			} else {
				p[0], p[1], p[2] = 255, 0, 0 // 蓝
			}
		}
	}
	dst := make([]byte, dw*auxHeight(dh)*3/2)
	bgraToAux(dst, dw, dh, src, sw, sh, sw*4)
	u, v := auxPlanes(dst, dw, dh)
	_, ru, rv := rgbToYUV(255, 0, 0)
	_, bu, bv := rgbToYUV(0, 0, 255)
	for y := range dh {
		if u[y*dw] != ru || v[y*dw] != rv || u[y*dw+dw-1] != bu || v[y*dw+dw-1] != bv {
			t.Fatalf("第 %d 行两端的色度 %d/%d、%d/%d", y, u[y*dw], v[y*dw], u[y*dw+dw-1], v[y*dw+dw-1])
		}
	}
	for _, c := range []struct{ i, n, m, pos, frac int }{{0, 2, 3, 0, 64}, {1, 2, 3, 1, 192}, {0, 4, 4, 0, 0}, {3, 4, 4, 3, 0}, {0, 3, 2, 0, 0}} {
		if p, f := sample(c.i, c.n, c.m); p != c.pos || f != c.frac {
			t.Errorf("sample(%d, %d, %d) = %d, %d，应为 %d, %d", c.i, c.n, c.m, p, f, c.pos, c.frac)
		}
	}
}

func BenchmarkBGRAToAux(b *testing.B) {
	const sw, sh, dw, dh = 3840, 2160, 2560, 1440
	src := testBGRA(sw, sh)
	dst := make([]byte, dw*auxHeight(dh)*3/2)
	b.Run("scaled", func(b *testing.B) {
		for range b.N {
			bgraToAux(dst, dw, dh, src, sw, sh, sw*4)
		}
	})
	src2 := testBGRA(dw, dh)
	b.Run("same", func(b *testing.B) {
		for range b.N {
			bgraToAux(dst, dw, dh, src2, dw, dh, dw*4)
		}
	})
}
