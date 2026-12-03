package desktop

import "testing"

func TestBGRAToNV12RoundTrip(t *testing.T) {
	// 4×2 的源画面缩小到 2×2：左红右蓝。
	const sw, sh = 4, 2
	src := make([]byte, sw*sh*4)
	for y := range sh {
		for x := range sw {
			p := src[(y*sw+x)*4:]
			if x < 2 {
				p[2] = 255 // R
			} else {
				p[0] = 255 // B
			}
			p[3] = 255
		}
	}
	dst := make([]byte, 2*2*3/2)
	bgraToNV12(dst, 2, 2, src, sw, sh, sw*4)
	rgba := nv12ToRGBA(dst, 2, 2)
	// 色度按 2×2 共享，取左上像素（红）；亮度各自保留。
	if r := rgba[0]; r < 240 {
		t.Errorf("红色像素 R = %d", r)
	}
	y, _, _ := rgbToYUV(255, 255, 255)
	if y != 235 {
		t.Errorf("白色 Y = %d，应为 235", y)
	}
	y, u, v := rgbToYUV(0, 0, 0)
	if y != 16 || u != 128 || v != 128 {
		t.Errorf("黑色 YUV = %d,%d,%d", y, u, v)
	}
}
