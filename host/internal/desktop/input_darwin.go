//go:build darwin

package desktop

import (
	"fmt"
	"math"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// macOS：CGEvent 注入键鼠，需要终端有辅助功能权限（没有权限时 CGEventPost 静默失败）。
// CGEvent 的坐标是全局坐标空间中的点（point），不是物理像素：用 CGDisplayBounds 换算，HiDPI 与多显示器排布由系统处理。

type cgPoint struct{ X, Y float64 }

type cgRect struct {
	Origin cgPoint
	Size   struct{ W, H float64 }
}

const (
	cgEventLeftMouseDown     = 1
	cgEventLeftMouseUp       = 2
	cgEventRightMouseDown    = 3
	cgEventRightMouseUp      = 4
	cgEventMouseMoved        = 5
	cgEventLeftMouseDragged  = 6
	cgEventRightMouseDragged = 7
	cgEventFlagsChanged      = 12
	cgEventOtherMouseDown    = 25
	cgEventOtherMouseUp      = 26
	cgEventOtherMouseDragged = 27

	cgHIDEventTap                       = 0
	cgEventSourceStateHIDSystem         = 1
	cgScrollEventUnitPixel              = 0
	cgMouseEventClickState              = 1
	cgMouseEventDeltaX                  = 4
	cgMouseEventDeltaY                  = 5
	cgKeyboardEventAutorepeat           = 8
	cgEventFlagMaskAlphaShift           = 0x00010000
	cgEventFlagMaskShift                = 0x00020000
	cgEventFlagMaskControl              = 0x00040000
	cgEventFlagMaskAlternate            = 0x00080000
	cgEventFlagMaskCommand              = 0x00100000
	cgEventFlagMaskNumericPad           = 0x00200000
	cgEventFlagMaskSecondaryFn          = 0x00800000
	maxUnicodePerEvent                  = 20
	doubleClickInterval                 = 500 * time.Millisecond
	doubleClickDistance         float64 = 4
)

var (
	inputOnce sync.Once
	inputErr  error

	cgEventSourceCreate                            func(state int32) uintptr
	cgEventSourceSetLocalEventsSuppressionInterval func(src uintptr, seconds float64)
	cgEventCreateMouseEvent                        func(src uintptr, typ uint32, pt cgPoint, button uint32) uintptr
	cgEventCreateKeyboardEvent                     func(src uintptr, key uint16, down bool) uintptr
	cgEventCreateScrollWheelEvent2                 func(src uintptr, units uint32, count uint32, w1, w2, w3 int32) uintptr
	cgEventSetIntegerValueField                    func(ev uintptr, field uint32, v int64)
	cgEventSetFlags                                func(ev uintptr, flags uint64)
	cgEventSetType                                 func(ev uintptr, typ uint32)
	cgEventSetLocation                             func(ev uintptr, pt cgPoint)
	cgEventKeyboardSetUnicodeString                func(ev uintptr, n uintptr, s *uint16)
	cgEventPost                                    func(tap uint32, ev uintptr)
	cgDisplayBounds                                func(id uint32) cgRect
	cgGetDisplaysWithPoint                         func(pt cgPoint, maxDisplays uint32, displays *uint32, count *uint32) int32
	cgEventCreate                                  func(src uintptr) uintptr
	cgEventGetLocation                             func(ev uintptr) cgPoint
	axIsProcessTrusted                             func() bool
	axIsProcessTrustedWithOptions                  func(opts uintptr) bool
	kAXTrustedCheckOptionPrompt                    uintptr
)

func loadInput() error {
	inputOnce.Do(func() { inputErr = doLoadInput() })
	return inputErr
}

func doLoadInput() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("desktop: %v", r)
		}
	}()
	if err := loadMac(); err != nil {
		return err
	}
	cg, err := framework("CoreGraphics")
	if err != nil {
		return err
	}
	as, err := framework("ApplicationServices")
	if err != nil {
		return err
	}
	reg := func(fptr any, lib uintptr, name string) { purego.RegisterLibFunc(fptr, lib, name) }
	reg(&cgEventSourceCreate, cg, "CGEventSourceCreate")
	reg(&cgEventSourceSetLocalEventsSuppressionInterval, cg, "CGEventSourceSetLocalEventsSuppressionInterval")
	reg(&cgEventCreateMouseEvent, cg, "CGEventCreateMouseEvent")
	reg(&cgEventCreateKeyboardEvent, cg, "CGEventCreateKeyboardEvent")
	// CGEventCreateScrollWheelEvent 是变参函数，purego 在 arm64 上不能调用；用固定参数的版本 2（macOS 10.13+）。
	reg(&cgEventCreateScrollWheelEvent2, cg, "CGEventCreateScrollWheelEvent2")
	reg(&cgEventSetIntegerValueField, cg, "CGEventSetIntegerValueField")
	reg(&cgEventSetFlags, cg, "CGEventSetFlags")
	reg(&cgEventSetType, cg, "CGEventSetType")
	reg(&cgEventSetLocation, cg, "CGEventSetLocation")
	reg(&cgEventKeyboardSetUnicodeString, cg, "CGEventKeyboardSetUnicodeString")
	reg(&cgEventPost, cg, "CGEventPost")
	reg(&cgDisplayBounds, cg, "CGDisplayBounds")
	reg(&cgGetDisplaysWithPoint, cg, "CGGetDisplaysWithPoint")
	reg(&cgEventCreate, cg, "CGEventCreate")
	reg(&cgEventGetLocation, cg, "CGEventGetLocation")
	reg(&axIsProcessTrusted, as, "AXIsProcessTrusted")
	reg(&axIsProcessTrustedWithOptions, as, "AXIsProcessTrustedWithOptions")
	kAXTrustedCheckOptionPrompt, err = symbolValue(as, "kAXTrustedCheckOptionPrompt")
	return err
}

type macInput struct {
	src     uintptr
	keys    map[uint16]bool
	buttons map[Button]bool
	flags   uint64
	// caps 是 CapsLock 的开关状态，像实体键盘一样在松开所有键后保留。
	caps bool
	pos  cgPoint
	// 滚动的小数部分累积到下一次。
	restX, restY float64
	click        struct {
		b   Button
		at  time.Time
		pos cgPoint
		n   int64
	}
}

// NewInput 返回本机的输入注入实现。没有辅助功能权限时触发系统授权提示，仍返回实现：授权后无需重启即生效，见 Ready。
func NewInput() (Input, error) {
	if err := loadInput(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if !axIsProcessTrusted() {
		withPool(func() {
			opts := class("NSDictionary").Send(sel("dictionaryWithObject:forKey:"), objc.ID(kCFBooleanTrue), objc.ID(kAXTrustedCheckOptionPrompt))
			axIsProcessTrustedWithOptions(uintptr(opts))
		})
	}
	src := cgEventSourceCreate(cgEventSourceStateHIDSystem)
	if src == 0 {
		return nil, fmt.Errorf("%w: CGEventSourceCreate failed", ErrUnsupported)
	}
	// 默认注入后 0.25 秒内屏蔽本机的键鼠，Host 自己的操作会被吞掉。
	cgEventSourceSetLocalEventsSuppressionInterval(src, 0)
	return &macInput{src: src, keys: map[uint16]bool{}, buttons: map[Button]bool{}}, nil
}

func (m *macInput) Ready() bool { return axIsProcessTrusted() }

// point 把归一化坐标换算为全局坐标中的点。
func (m *macInput) point(display string, x, y float64) (cgPoint, bool) {
	var id uint32
	if _, err := fmt.Sscan(display, &id); err != nil {
		return cgPoint{}, false
	}
	r := cgDisplayBounds(id)
	return displayPoint(r, x, y)
}

// displayPoint 落在显示器内：右边缘和下边缘取最后一个点，避免落到相邻显示器上。
func displayPoint(r cgRect, x, y float64) (cgPoint, bool) {
	if r.Size.W <= 0 || r.Size.H <= 0 {
		return cgPoint{}, false
	}
	return cgPoint{
		X: r.Origin.X + min(clamp01(x)*r.Size.W, r.Size.W-1),
		Y: r.Origin.Y + min(clamp01(y)*r.Size.H, r.Size.H-1),
	}, true
}

func (m *macInput) post(ev uintptr, flags uint64) {
	if ev == 0 {
		return
	}
	cgEventSetFlags(ev, flags)
	cgEventPost(cgHIDEventTap, ev)
	cfRelease(ev)
}

func (m *macInput) mouse(typ uint32, btn uint32, pt cgPoint, clicks int64) {
	m.mouseDelta(typ, btn, pt, clicks, 0, 0)
}

// mouseDelta 与 mouse 相同，另外写上相对位移：切断了光标与鼠标关联的游戏只读这两个字段。
func (m *macInput) mouseDelta(typ uint32, btn uint32, pt cgPoint, clicks int64, dx, dy int) {
	ev := cgEventCreateMouseEvent(m.src, typ, pt, btn)
	if ev != 0 && clicks > 0 {
		cgEventSetIntegerValueField(ev, cgMouseEventClickState, clicks)
	}
	if ev != 0 && (dx != 0 || dy != 0) {
		cgEventSetIntegerValueField(ev, cgMouseEventDeltaX, int64(dx))
		cgEventSetIntegerValueField(ev, cgMouseEventDeltaY, int64(dy))
	}
	m.post(ev, m.flags)
	m.pos = pt
}

func (m *macInput) Move(display string, x, y float64) {
	pt, ok := m.point(display, x, y)
	if !ok {
		return
	}
	m.moveTo(pt)
}

// moveTo 移动指针；按住按键时是拖动，否则 App 收不到拖拽。
func (m *macInput) moveTo(pt cgPoint) { m.moveDelta(pt, 0, 0) }

func (m *macInput) moveDelta(pt cgPoint, dx, dy int) {
	switch {
	case m.buttons[ButtonLeft]:
		m.mouseDelta(cgEventLeftMouseDragged, 0, pt, 0, dx, dy)
	case m.buttons[ButtonRight]:
		m.mouseDelta(cgEventRightMouseDragged, 1, pt, 0, dx, dy)
	case m.buttons[ButtonMiddle]:
		m.mouseDelta(cgEventOtherMouseDragged, 2, pt, 0, dx, dy)
	case m.buttons[ButtonBack]:
		m.mouseDelta(cgEventOtherMouseDragged, 3, pt, 0, dx, dy)
	case m.buttons[ButtonForward]:
		m.mouseDelta(cgEventOtherMouseDragged, 4, pt, 0, dx, dy)
	default:
		m.mouseDelta(cgEventMouseMoved, 0, pt, 0, dx, dy)
	}
}

// here 返回光标当前的位置（读不到时用最近一次注入的位置）。
func (m *macInput) here() cgPoint {
	if pt, ok := mouseLocation(); ok {
		return pt
	}
	return m.pos
}

// onScreen 报告点是否落在某个显示器上。
func onScreen(pt cgPoint) bool {
	var id, n uint32
	return cgGetDisplaysWithPoint(pt, 1, &id, &n) == 0 && n > 0
}

// MoveBy 光标位置按位移移动（不能移出所有显示器：落在显示器之外时限制在原来所在的显示器内），事件带上相对位移。
func (m *macInput) MoveBy(dx, dy int) {
	if dx == 0 && dy == 0 {
		return
	}
	from := m.here()
	pt := cgPoint{X: from.X + float64(dx), Y: from.Y + float64(dy)}
	if !onScreen(pt) {
		var id, n uint32
		if cgGetDisplaysWithPoint(from, 1, &id, &n) == 0 && n > 0 {
			r := cgDisplayBounds(id)
			pt.X = min(max(pt.X, r.Origin.X), r.Origin.X+r.Size.W-1)
			pt.Y = min(max(pt.Y, r.Origin.Y), r.Origin.Y+r.Size.H-1)
		} else {
			pt = from
		}
	}
	m.moveDelta(pt, dx, dy)
}

func buttonEvent(b Button, down bool) (typ uint32, btn uint32, ok bool) {
	pick := func(d, u uint32) uint32 {
		if down {
			return d
		}
		return u
	}
	switch b {
	case ButtonLeft:
		return pick(cgEventLeftMouseDown, cgEventLeftMouseUp), 0, true
	case ButtonRight:
		return pick(cgEventRightMouseDown, cgEventRightMouseUp), 1, true
	case ButtonMiddle:
		return pick(cgEventOtherMouseDown, cgEventOtherMouseUp), 2, true
	case ButtonBack:
		return pick(cgEventOtherMouseDown, cgEventOtherMouseUp), 3, true
	case ButtonForward:
		return pick(cgEventOtherMouseDown, cgEventOtherMouseUp), 4, true
	}
	return 0, 0, false
}

func (m *macInput) Button(display string, x, y float64, b Button, down bool) {
	pt, ok := m.point(display, x, y)
	switch {
	case ok:
		m.buttonAt(pt, b, down)
	case !down:
		// 按住时显示器断开了：就地松开，否则一直是按下的。
		m.ButtonHere(b, false)
	}
}

func (m *macInput) ButtonHere(b Button, down bool) { m.buttonAt(m.here(), b, down) }

func (m *macInput) buttonAt(pt cgPoint, b Button, down bool) {
	typ, btn, valid := buttonEvent(b, down)
	if !valid {
		return
	}
	if !down && !m.buttons[b] {
		return
	}
	if down {
		// 双击：App 按 clickState 识别，需要由我们计数。
		c := &m.click
		if c.b == b && time.Since(c.at) < doubleClickInterval && math.Hypot(pt.X-c.pos.X, pt.Y-c.pos.Y) <= doubleClickDistance {
			c.n++
		} else {
			c.n = 1
		}
		c.b, c.at, c.pos = b, time.Now(), pt
		m.buttons[b] = true
	} else {
		delete(m.buttons, b)
	}
	m.mouse(typ, btn, pt, max(m.click.n, 1))
}

func (m *macInput) Wheel(display string, x, y, dx, dy float64) {
	pt, ok := m.point(display, x, y)
	if !ok {
		return
	}
	if pt != m.pos {
		m.moveTo(pt)
	}
	m.wheelAt(pt, dx, dy)
}

func (m *macInput) WheelHere(dx, dy float64) { m.wheelAt(m.here(), dx, dy) }

func (m *macInput) wheelAt(pt cgPoint, dx, dy float64) {
	m.restX += dx
	m.restY += dy
	if math.IsNaN(m.restX+m.restY) || math.IsInf(m.restX+m.restY, 0) {
		m.restX, m.restY = 0, 0 // 不让一个非法值让之后的滚轮全部失效（调用方已过滤，这里兜底）
		return
	}
	wx, wy := math.Trunc(m.restX), math.Trunc(m.restY)
	m.restX -= wx
	m.restY -= wy
	if wx == 0 && wy == 0 {
		return
	}
	// CGEvent 的滚轮方向与 DOM 相反：正值向上、向左。
	ev := cgEventCreateScrollWheelEvent2(m.src, cgScrollEventUnitPixel, 2, int32(-wy), int32(-wx), 0)
	if ev != 0 {
		cgEventSetLocation(ev, pt)
	}
	m.post(ev, m.flags)
}

// modifierFlags 是修饰键对应的 CGEventFlags。
var modifierFlags = map[uint16]uint64{
	0x38: cgEventFlagMaskShift, 0x3C: cgEventFlagMaskShift,
	0x3B: cgEventFlagMaskControl, 0x3E: cgEventFlagMaskControl,
	0x3A: cgEventFlagMaskAlternate, 0x3D: cgEventFlagMaskAlternate,
	0x37: cgEventFlagMaskCommand, 0x36: cgEventFlagMaskCommand,
	0x3F:        cgEventFlagMaskSecondaryFn,
	keyCapsLock: 0, // 按下一次切换一次，状态在 macInput.caps
}

// keyCapsLock 是 CapsLock 的键码。
const keyCapsLock = 0x39

// keyFlags 是实体键盘上这些键自带的标志（方向键等），部分 App 依赖它们。
func keyFlags(kc uint16) uint64 {
	switch {
	case kc >= 0x7B && kc <= 0x7E: // 方向键
		return cgEventFlagMaskNumericPad | cgEventFlagMaskSecondaryFn
	case kc == 0x72 || kc == 0x73 || kc == 0x74 || kc == 0x75 || kc == 0x77 || kc == 0x79: // Help/Home/PageUp/Delete/End/PageDown
		return cgEventFlagMaskSecondaryFn
	case kc == 0x41 || kc == 0x43 || kc == 0x45 || kc == 0x47 || kc == 0x4B || kc == 0x4C || kc == 0x4E || (kc >= 0x51 && kc <= 0x5C): // 小键盘
		return cgEventFlagMaskNumericPad
	}
	return 0
}

func (m *macInput) Key(code string, down, repeat bool) {
	kc, ok := keyCodes[code]
	if !ok {
		return
	}
	if !down && !m.keys[kc] {
		return
	}
	if down {
		m.keys[kc] = true
	} else {
		delete(m.keys, kc)
	}
	ev := cgEventCreateKeyboardEvent(m.src, kc, down)
	if ev == 0 {
		return
	}
	if _, mod := modifierFlags[kc]; mod {
		if kc == keyCapsLock && down && !repeat {
			m.caps = !m.caps
		}
		m.flags = m.modifierState()
		cgEventSetType(ev, cgEventFlagsChanged)
		m.post(ev, m.flags)
		return
	}
	if repeat {
		cgEventSetIntegerValueField(ev, cgKeyboardEventAutorepeat, 1)
	}
	m.post(ev, m.flags|keyFlags(kc))
}

func (m *macInput) modifierState() uint64 {
	var f uint64
	if m.caps {
		f = cgEventFlagMaskAlphaShift
	}
	for kc := range m.keys {
		f |= modifierFlags[kc]
	}
	return f
}

func (m *macInput) Text(s string) {
	u := utf16.Encode([]rune(s))
	for len(u) > 0 {
		n := min(len(u), maxUnicodePerEvent)
		// 不要拆开代理对。
		if n < len(u) && utf16.IsSurrogate(rune(u[n-1])) && u[n-1] < 0xDC00 {
			n--
		}
		chunk := u[:n]
		u = u[n:]
		for _, down := range []bool{true, false} {
			ev := cgEventCreateKeyboardEvent(m.src, 0, down)
			if ev == 0 {
				continue
			}
			cgEventKeyboardSetUnicodeString(ev, uintptr(len(chunk)), &chunk[0])
			m.post(ev, 0)
		}
	}
}

func (m *macInput) ReleaseAll() {
	for b := range m.buttons {
		if typ, btn, ok := buttonEvent(b, false); ok {
			delete(m.buttons, b)
			m.mouse(typ, btn, m.here(), 1)
		}
	}
	// 先松开普通键，再松开修饰键。
	for kc := range m.keys {
		if _, mod := modifierFlags[kc]; !mod {
			delete(m.keys, kc)
			m.post(cgEventCreateKeyboardEvent(m.src, kc, false), m.flags|keyFlags(kc))
		}
	}
	for kc := range m.keys {
		delete(m.keys, kc)
		m.flags = m.modifierState()
		ev := cgEventCreateKeyboardEvent(m.src, kc, false)
		if ev != 0 {
			cgEventSetType(ev, cgEventFlagsChanged)
		}
		m.post(ev, m.flags)
	}
	m.flags = m.modifierState()
	m.restX, m.restY = 0, 0
}

// keyCodes 把 KeyboardEvent.code 映射到 macOS 虚拟键码（kVK_*，与键盘布局无关的物理位置）。
var keyCodes = map[string]uint16{
	"KeyA": 0x00, "KeyS": 0x01, "KeyD": 0x02, "KeyF": 0x03, "KeyH": 0x04, "KeyG": 0x05, "KeyZ": 0x06, "KeyX": 0x07,
	"KeyC": 0x08, "KeyV": 0x09, "IntlBackslash": 0x0A, "KeyB": 0x0B, "KeyQ": 0x0C, "KeyW": 0x0D, "KeyE": 0x0E, "KeyR": 0x0F,
	"KeyY": 0x10, "KeyT": 0x11, "Digit1": 0x12, "Digit2": 0x13, "Digit3": 0x14, "Digit4": 0x15, "Digit6": 0x16, "Digit5": 0x17,
	"Equal": 0x18, "Digit9": 0x19, "Digit7": 0x1A, "Minus": 0x1B, "Digit8": 0x1C, "Digit0": 0x1D, "BracketRight": 0x1E, "KeyO": 0x1F,
	"KeyU": 0x20, "BracketLeft": 0x21, "KeyI": 0x22, "KeyP": 0x23, "Enter": 0x24, "KeyL": 0x25, "KeyJ": 0x26, "Quote": 0x27,
	"KeyK": 0x28, "Semicolon": 0x29, "Backslash": 0x2A, "Comma": 0x2B, "Slash": 0x2C, "KeyN": 0x2D, "KeyM": 0x2E, "Period": 0x2F,
	"Tab": 0x30, "Space": 0x31, "Backquote": 0x32, "Backspace": 0x33, "Escape": 0x35,
	"MetaRight": 0x36, "MetaLeft": 0x37, "OSRight": 0x36, "OSLeft": 0x37,
	"ShiftLeft": 0x38, "CapsLock": 0x39, "AltLeft": 0x3A, "ControlLeft": 0x3B, "ShiftRight": 0x3C, "AltRight": 0x3D,
	"ControlRight": 0x3E, "Fn": 0x3F, "F17": 0x40, "NumpadDecimal": 0x41, "NumpadMultiply": 0x43, "NumpadAdd": 0x45,
	"NumLock": 0x47, "NumpadDivide": 0x4B, "NumpadEnter": 0x4C, "NumpadSubtract": 0x4E, "F18": 0x4F, "F19": 0x50,
	"NumpadEqual": 0x51, "Numpad0": 0x52, "Numpad1": 0x53, "Numpad2": 0x54, "Numpad3": 0x55, "Numpad4": 0x56, "Numpad5": 0x57,
	"Numpad6": 0x58, "Numpad7": 0x59, "F20": 0x5A, "Numpad8": 0x5B, "Numpad9": 0x5C, "IntlYen": 0x5D, "IntlRo": 0x5E,
	"NumpadComma": 0x5F, "F5": 0x60, "F6": 0x61, "F7": 0x62, "F3": 0x63, "F8": 0x64, "F9": 0x65, "Lang2": 0x66, "F11": 0x67,
	"Lang1": 0x68, "F13": 0x69, "F16": 0x6A, "F14": 0x6B, "F10": 0x6D, "ContextMenu": 0x6E, "F12": 0x6F, "F15": 0x71,
	"Help": 0x72, "Insert": 0x72, "Home": 0x73, "PageUp": 0x74, "Delete": 0x75, "F4": 0x76, "End": 0x77, "F2": 0x78,
	"PageDown": 0x79, "F1": 0x7A, "ArrowLeft": 0x7B, "ArrowRight": 0x7C, "ArrowDown": 0x7D, "ArrowUp": 0x7E,
}
