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

func TestParseCursorMonochrome(t *testing.T) {
	// 8×2 的单色光标：像素 0 黑、1 白、2 透明、3 反色。
	const pitch = 1
	buf := []byte{
		0b0011_1111, 0b1111_1111, // AND
		0b0101_0000, 0b0000_0000, // XOR
	}
	c := parseCursor(pointerMonochrome, 8, 4, pitch, buf)
	if c == nil || c.w != 8 || c.h != 2 {
		t.Fatalf("parseCursor = %+v", c)
	}
	if c.rgba[3] != 255 || c.rgba[0] != 0 {
		t.Error("像素 0 应为不透明黑色")
	}
	if c.rgba[4] != 255 || c.rgba[7] != 255 {
		t.Error("像素 1 应为不透明白色")
	}
	if c.rgba[11] != 0 || c.invert[2] {
		t.Error("像素 2 应透明")
	}
	if !c.invert[3] {
		t.Error("像素 3 应反色")
	}
}

func TestDrawCursor(t *testing.T) {
	const fw, fh = 8, 8
	f := make([]byte, fw*fh*3/2)
	for i := range fw * fh {
		f[i] = 16
	}
	for i := fw * fh; i < len(f); i++ {
		f[i] = 128
	}
	// 2×2 的白色光标，源画面是输出的 2 倍大，画在源 (4,4)：输出 (2,2) 的 1×1。
	c := &cursorImage{w: 2, h: 2, rgba: make([]byte, 16), invert: make([]bool, 4)}
	for i := range 4 {
		copy(c.rgba[i*4:], []byte{255, 255, 255, 255})
	}
	drawCursor(f, fw, fh, c, 4, 4, 0.5)
	if f[2*fw+2] != 235 {
		t.Errorf("光标处 Y = %d", f[2*fw+2])
	}
	if f[2*fw+3] != 16 || f[3*fw+2] != 16 {
		t.Error("光标画出了范围")
	}
	// 越界的位置不崩溃。
	drawCursor(f, fw, fh, c, -10, 100, 1)
}
