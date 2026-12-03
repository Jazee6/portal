//go:build darwin

package desktop

import (
	"bytes"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// macOS 光标（ADR-0009）：采集时关掉 showsCursor，另外轮询系统光标——位置用 CGEvent，形状用 NSCursor.currentSystemCursor，
// 是否隐藏用 CGCursorIsVisible。做法与 WebRTC 的 MouseCursorMonitorMac 相同，不需要屏幕录制或辅助功能权限。

const (
	// cursorPoll 是轮询光标的间隔。
	cursorPoll = time.Second / 60
	// cgImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big：内存中依次为 R、G、B、A（预乘）。
	cgBitmapRGBA = 1 | 4<<12
	// maxCursorSide 是光标图像的边长上限（物理像素）。
	maxCursorSide = 256
)

type cgSize struct{ W, H float64 }

var (
	curOnce sync.Once
	curErr  error

	cgEventCreate               func(src uintptr) uintptr
	cgEventGetLocation          func(ev uintptr) cgPoint
	cgCursorIsVisible           func() bool
	cgColorSpaceCreateDeviceRGB func() uintptr
	cgColorSpaceRelease         func(cs uintptr)
	cgBitmapContextCreate       func(data unsafe.Pointer, w, h, bitsPerComponent, bytesPerRow, cs uintptr, info uint32) uintptr
	cgContextDrawImage          func(ctx uintptr, r cgRect, img uintptr)
	cgContextRelease            func(ctx uintptr)
)

func loadCursor() error {
	curOnce.Do(func() { curErr = doLoadCursor() })
	return curErr
}

func doLoadCursor() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("desktop: %v", r)
		}
	}()
	if err := loadInput(); err != nil {
		return err
	}
	if _, err := framework("AppKit"); err != nil {
		return fmt.Errorf("desktop: load AppKit: %w", err)
	}
	if objc.GetClass("NSCursor") == 0 {
		return fmt.Errorf("desktop: NSCursor not found")
	}
	cg, err := framework("CoreGraphics")
	if err != nil {
		return err
	}
	reg := func(fptr any, name string) { purego.RegisterLibFunc(fptr, cg, name) }
	reg(&cgEventCreate, "CGEventCreate")
	reg(&cgEventGetLocation, "CGEventGetLocation")
	reg(&cgCursorIsVisible, "CGCursorIsVisible")
	reg(&cgColorSpaceCreateDeviceRGB, "CGColorSpaceCreateDeviceRGB")
	reg(&cgColorSpaceRelease, "CGColorSpaceRelease")
	reg(&cgBitmapContextCreate, "CGBitmapContextCreate")
	reg(&cgContextDrawImage, "CGContextDrawImage")
	reg(&cgContextRelease, "CGContextRelease")
	return nil
}

// mouseLocation 返回光标在全局坐标空间中的位置（点，左上角为原点）。
func mouseLocation() (cgPoint, bool) {
	ev := cgEventCreate(0)
	if ev == 0 {
		return cgPoint{}, false
	}
	defer cfRelease(ev)
	return cgEventGetLocation(ev), true
}

// rawCursor 是读到的系统光标：预乘的 RGBA，用来判断形状是否变化。
type rawCursor struct {
	w, h, hotX, hotY int
	pix              []byte
}

func (a *rawCursor) same(b *rawCursor) bool {
	return a != nil && b != nil && a.w == b.w && a.h == b.h && a.hotX == b.hotX && a.hotY == b.hotY && bytes.Equal(a.pix, b.pix)
}

// shape 转成非预乘的 CursorShape。
func (a *rawCursor) shape() *CursorShape {
	rgba := make([]byte, len(a.pix))
	for i := 0; i+3 < len(a.pix); i += 4 {
		al := a.pix[i+3]
		rgba[i+3] = al
		if al == 0 {
			continue
		}
		for k := range 3 {
			rgba[i+k] = byte(min(255, (int(a.pix[i+k])*255+int(al)/2)/int(al)))
		}
	}
	return &CursorShape{W: a.w, H: a.h, HotX: a.hotX, HotY: a.hotY, RGBA: rgba}
}

// readCursor 读取系统光标的图像，按 scale（显示器每点的物理像素数）缩放。
func readCursor(scale float64) *rawCursor {
	var out *rawCursor
	withPool(func() {
		cur := class("NSCursor").Send(sel("currentSystemCursor"))
		if cur == 0 {
			return
		}
		img := cur.Send(sel("image"))
		if img == 0 {
			return
		}
		size := objc.Send[cgSize](img, sel("size"))
		hot := objc.Send[cgPoint](cur, sel("hotSpot"))
		w, h := int(math.Round(size.W*scale)), int(math.Round(size.H*scale))
		if w <= 0 || h <= 0 || w > maxCursorSide || h > maxCursorSide {
			return
		}
		// context 为 nil 时按 1 倍计算：建议的矩形就是要的像素尺寸，NSImage 据此挑选最合适的表示。
		rect := cgRect{Size: struct{ W, H float64 }{float64(w), float64(h)}}
		cgImg := img.Send(sel("CGImageForProposedRect:context:hints:"), unsafe.Pointer(&rect), objc.ID(0), objc.ID(0))
		if cgImg == 0 {
			return
		}
		pix := make([]byte, w*h*4)
		cs := cgColorSpaceCreateDeviceRGB()
		ctx := cgBitmapContextCreate(unsafe.Pointer(&pix[0]), uintptr(w), uintptr(h), 8, uintptr(w*4), cs, cgBitmapRGBA)
		cgColorSpaceRelease(cs)
		if ctx == 0 {
			return
		}
		cgContextDrawImage(ctx, cgRect{Size: struct{ W, H float64 }{float64(w), float64(h)}}, uintptr(cgImg))
		cgContextRelease(ctx)
		runtime.KeepAlive(pix)
		out = &rawCursor{
			w: w, h: h, pix: pix,
			hotX: min(max(int(hot.X*scale), 0), w-1),
			hotY: min(max(int(hot.Y*scale), 0), h-1),
		}
	})
	return out
}

// cursorWatch 轮询一个显示器上的光标，变化时调用 push。
type cursorWatch struct {
	display uint32
	push    func(Cursor)
	stop    chan struct{}
	done    chan struct{}

	cur Cursor
	raw *rawCursor
}

// watchCursor 开始轮询；不能用时（加载失败）返回 nil，调用方改为让 showsCursor 把光标画进画面。
func watchCursor(display uint32, push func(Cursor)) *cursorWatch {
	if push == nil || loadCursor() != nil {
		return nil
	}
	return &cursorWatch{display: display, push: push, stop: make(chan struct{}), done: make(chan struct{})}
}

// run 在 Open 返回之前调用，第一次推送在新的 goroutine 上。
func (w *cursorWatch) run() {
	go func() {
		defer close(w.done)
		t := time.NewTicker(cursorPoll)
		defer t.Stop()
		first := true
		for {
			if c, ok := w.poll(); ok || first {
				first = false
				w.push(c)
			}
			select {
			case <-w.stop:
				return
			case <-t.C:
			}
		}
	}()
}

// Close 停止轮询，返回后不再推送。
func (w *cursorWatch) Close() {
	close(w.stop)
	<-w.done
}

// poll 读取一次光标，返回最新状态与是否有变化。
func (w *cursorWatch) poll() (Cursor, bool) {
	c := w.cur
	b := cgDisplayBounds(w.display)
	pt, ok := mouseLocation()
	if b.Size.W <= 0 || b.Size.H <= 0 || !ok {
		return c, false
	}
	c.X = (pt.X - b.Origin.X) / b.Size.W
	c.Y = (pt.Y - b.Origin.Y) / b.Size.H
	// 光标在别的显示器上时，这个显示器上不显示。
	c.Visible = cgCursorIsVisible() && c.X >= 0 && c.X < 1 && c.Y >= 0 && c.Y < 1
	if c.Visible {
		scale := 1.0
		if pw, _ := pixelSize(w.display); pw > 0 {
			scale = float64(pw) / b.Size.W
		}
		if raw := readCursor(scale); raw != nil && !raw.same(w.raw) {
			w.raw = raw
			c.Shape = raw.shape()
		}
	}
	changed := c.Visible != w.cur.Visible || c.Shape != w.cur.Shape || (c.Visible && (c.X != w.cur.X || c.Y != w.cur.Y))
	w.cur = c
	return c, changed
}
