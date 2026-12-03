//go:build darwin

package desktop

import (
	"testing"
	"time"
)

// TestMacCursor 读取一次系统光标（不需要屏幕录制权限，但需要图形会话）。
func TestMacCursor(t *testing.T) {
	if err := loadCursor(); err != nil {
		t.Skip(err)
	}
	var got []Cursor
	w := watchCursor(cgMainDisplayID(), func(c Cursor) { got = append(got, c) })
	w.run()
	time.Sleep(100 * time.Millisecond)
	w.Close()
	if len(got) == 0 {
		t.Fatal("没有推送")
	}
	c := got[0]
	t.Logf("visible=%v x=%.3f y=%.3f pushes=%d", c.Visible, c.X, c.Y, len(got))
	if c.Shape == nil {
		t.Skip("没有取到光标形状（没有图形会话，或光标不在主显示器上）")
	}
	s := c.Shape
	t.Logf("shape %dx%d hot=(%d,%d)", s.W, s.H, s.HotX, s.HotY)
	if len(s.RGBA) != s.W*s.H*4 {
		t.Fatalf("RGBA 长度 %d", len(s.RGBA))
	}
	opaque := 0
	for i := 3; i < len(s.RGBA); i += 4 {
		if s.RGBA[i] > 0 {
			opaque++
		}
	}
	if opaque == 0 {
		t.Fatal("光标图像全透明")
	}
}

func TestRawCursorShape(t *testing.T) {
	r := &rawCursor{w: 2, h: 1, pix: []byte{128, 64, 0, 128, 0, 0, 0, 0}}
	s := r.shape()
	if s.RGBA[0] != 255 || s.RGBA[1] != 128 || s.RGBA[3] != 128 || s.RGBA[7] != 0 {
		t.Fatalf("反预乘 %v", s.RGBA)
	}
	if !r.same(&rawCursor{w: 2, h: 1, pix: []byte{128, 64, 0, 128, 0, 0, 0, 0}}) || r.same(&rawCursor{w: 2, h: 1, pix: make([]byte, 8)}) {
		t.Fatal("same")
	}
}
