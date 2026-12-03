package portal

import (
	"bytes"
	"image/png"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// emitCursor 像平台实现一样推送一次显示器的光标（等采集打开之后）。
func (f *fakeSource) emitCursor(t *testing.T, display string, c desktop.Cursor) {
	t.Helper()
	var out func(desktop.Cursor)
	waitFor(t, "采集打开", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		out = f.cursors[display]
		return out != nil
	})
	out(c)
}

// openCursor 打开 cursor 通道，收到的 CursorUpdate 依次放进返回的 channel。
func (s *sim) openCursor() <-chan *portalv1.CursorUpdate {
	s.t.Helper()
	ordered, retransmits := false, uint16(0)
	dc, err := s.pc.CreateDataChannel("cursor", &webrtc.DataChannelInit{Ordered: &ordered, MaxRetransmits: &retransmits})
	if err != nil {
		s.t.Fatal(err)
	}
	out := make(chan *portalv1.CursorUpdate, 256)
	opened := make(chan struct{})
	dc.OnOpen(func() { close(opened) })
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		u := &portalv1.CursorUpdate{}
		if proto.Unmarshal(m.Data, u) == nil {
			out <- u
		}
	})
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		s.t.Fatal("cursor 通道打开超时")
	}
	return out
}

func nextCursor(t *testing.T, ch <-chan *portalv1.CursorUpdate, what string, match func(*portalv1.CursorUpdate) bool) *portalv1.CursorUpdate {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case u := <-ch:
			if match(u) {
				return u
			}
		case <-deadline:
			t.Fatal("等待 CursorUpdate 超时：" + what)
			return nil
		}
	}
}

func cursorShapeEvent(s *sim) *portalv1.CursorShape {
	s.t.Helper()
	return s.event("CursorShape", func(e *portalv1.ControlEvent) bool { return e.GetCursorShape() != nil }).GetCursorShape()
}

func testShape() *desktop.CursorShape {
	return &desktop.CursorShape{W: 2, H: 2, HotX: 1, HotY: 0, RGBA: []byte{
		255, 0, 0, 255, 0, 255, 0, 255,
		0, 0, 255, 255, 0, 0, 0, 0,
	}}
}

func TestDesktopCursor(t *testing.T) {
	h, src := startDesktop(t, nil)
	a := h.connected("Alice")
	ac := a.openCursor()
	watch(t, a, "1")
	src.emitCursor(t, "1", desktop.Cursor{Visible: true, X: 0.25, Y: 0.5, Shape: testShape()})

	// 形状先经 control 推送，再发位置。
	shape := cursorShapeEvent(a)
	img, err := png.Decode(bytes.NewReader(shape.GetPng()))
	if err != nil || shape.GetId() == 0 || shape.GetWidth() != 2 || shape.GetHotX() != 1 || img.Bounds().Dx() != 2 {
		t.Fatalf("CursorShape = %v（%v）", shape, err)
	}
	if r, g, b, _ := img.At(0, 0).RGBA(); r>>8 != 255 || g != 0 || b != 0 {
		t.Errorf("像素 (0,0) 应为红色：%d %d %d", r>>8, g>>8, b>>8)
	}
	u := nextCursor(t, ac, "第一次位置", func(u *portalv1.CursorUpdate) bool { return true })
	if u.GetDisplayId() != "1" || u.GetX() != 0.25 || u.GetY() != 0.5 || !u.GetVisible() || u.GetShapeId() != shape.GetId() {
		t.Fatalf("CursorUpdate = %v", u)
	}

	// 内容相同的新形状沿用同一 id，不再推送。
	src.emitCursor(t, "1", desktop.Cursor{Visible: true, X: 0.75, Y: 0.5, Shape: testShape()})
	u2 := nextCursor(t, ac, "移动", func(u *portalv1.CursorUpdate) bool { return u.GetX() == 0.75 })
	if u2.GetShapeId() != shape.GetId() || u2.GetSeq() <= u.GetSeq() {
		t.Fatalf("移动后 = %v", u2)
	}
	// 停下之后补发最后的状态。
	u3 := nextCursor(t, ac, "补发", func(u *portalv1.CursorUpdate) bool { return u.GetSeq() > u2.GetSeq() })
	if u3.GetX() != 0.75 {
		t.Fatalf("补发 = %v", u3)
	}
	a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ListDisplays{ListDisplays: &portalv1.ListDisplays{}}})
	for _, e := range a.events {
		if e.GetCursorShape() != nil {
			t.Fatalf("同一形状推送了两次：%v", e)
		}
	}

	// View 也能收光标：开始观看时立即收到当前形状与位置。
	h.p.cfg.Access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW
	b := h.connected("Bob")
	bc := b.openCursor()
	watch(t, b, "1")
	if s := cursorShapeEvent(b); s.GetId() != shape.GetId() {
		t.Fatalf("Bob 的形状 = %v", s)
	}
	nextCursor(t, bc, "Bob 的位置", func(u *portalv1.CursorUpdate) bool { return u.GetX() == 0.75 && u.GetShapeId() == shape.GetId() })

	// 隐藏光标。
	src.emitCursor(t, "1", desktop.Cursor{Visible: false, X: 0.75, Y: 0.5, Shape: testShape()})
	nextCursor(t, bc, "隐藏", func(u *portalv1.CursorUpdate) bool { return !u.GetVisible() })
}

// 看别的显示器的 Controller 收不到这个显示器的光标。
func TestDesktopCursorOtherDisplay(t *testing.T) {
	h, src := startDesktop(t, nil)
	a := h.connected("Alice")
	ac := a.openCursor()
	watch(t, a, "2")
	b := h.connected("Bob")
	bc := b.openCursor()
	watch(t, b, "1")
	src.emitCursor(t, "1", desktop.Cursor{Visible: true, X: 0.5, Y: 0.5, Shape: testShape()})
	nextCursor(t, bc, "Bob 的位置", func(u *portalv1.CursorUpdate) bool { return u.GetDisplayId() == "1" })
	select {
	case u := <-ac:
		t.Fatalf("Alice 收到了别的显示器的光标：%v", u)
	case <-time.After(300 * time.Millisecond):
	}
}
