package desktop

import (
	"bytes"
	"testing"
)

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

func TestCursorShapeInvert(t *testing.T) {
	// 3×3：中心反色，四周透明；右下角原本就是不透明红色。
	c := &cursorImage{w: 3, h: 3, rgba: make([]byte, 9*4), invert: make([]bool, 9)}
	c.invert[4] = true
	copy(c.rgba[8*4:], []byte{255, 0, 0, 255})
	s := c.shape(1, 2)
	if s.W != 3 || s.H != 3 || s.HotX != 1 || s.HotY != 2 {
		t.Fatalf("尺寸或热点不对：%+v", s)
	}
	px := func(i int) []byte { return s.RGBA[i*4 : i*4+4] }
	if !bytes.Equal(px(4), []byte{0, 0, 0, 255}) {
		t.Errorf("反色像素应为黑色：%v", px(4))
	}
	for _, i := range []int{0, 1, 2, 3, 5, 6, 7} {
		if !bytes.Equal(px(i), []byte{255, 255, 255, 255}) {
			t.Errorf("像素 %d 应为白色描边：%v", i, px(i))
		}
	}
	if !bytes.Equal(px(8), []byte{255, 0, 0, 255}) {
		t.Errorf("不透明像素不应被描边覆盖：%v", px(8))
	}
	if c.rgba[4*4+3] != 0 {
		t.Error("shape 不应修改原图")
	}
}

// 行距小于一行的数据（或负数）不能越界读取。
func TestParseCursorShortPitch(t *testing.T) {
	buf := make([]byte, 4096)
	for _, typ := range []int{pointerMonochrome, pointerColor, pointerMaskedColor} {
		for _, pitch := range []int{0, 1, -128} {
			if c := parseCursor(typ, 32, 32, pitch, buf); c != nil {
				t.Errorf("类型 %d 行距 %d 应拒绝", typ, pitch)
			}
		}
	}
}
