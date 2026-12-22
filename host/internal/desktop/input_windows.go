//go:build windows

package desktop

import (
	"math"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows：SendInput 注入键鼠。键盘按扫描码发送，与 Host 的键盘布局无关。
// 已知限制：系统不允许普通权限的进程向管理员权限的窗口注入（UIPI），UAC 和锁屏的安全桌面也无法操作。

var (
	procSendInput           = modUser32.NewProc("SendInput")
	procGetSystemMetrics    = modUser32.NewProc("GetSystemMetrics")
	procEnumDisplayMonitors = modUser32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = modUser32.NewProc("GetMonitorInfoW")
	procGetCursorInfo       = modUser32.NewProc("GetCursorInfo")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseeventfMove        = 0x0001
	mouseeventfLeftDown    = 0x0002
	mouseeventfLeftUp      = 0x0004
	mouseeventfRightDown   = 0x0008
	mouseeventfRightUp     = 0x0010
	mouseeventfMiddleDown  = 0x0020
	mouseeventfMiddleUp    = 0x0040
	mouseeventfXDown       = 0x0080
	mouseeventfXUp         = 0x0100
	mouseeventfWheel       = 0x0800
	mouseeventfHWheel      = 0x1000
	mouseeventfVirtualDesk = 0x4000
	mouseeventfAbsolute    = 0x8000

	keyeventfExtendedKey = 0x0001
	keyeventfKeyUp       = 0x0002
	keyeventfUnicode     = 0x0004
	keyeventfScanCode    = 0x0008

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	wheelDelta = 120
	// wheelPixels 是一格滚轮对应的网页像素数（Chromium 在 Windows 上约为 100）。
	wheelPixels = 100.0
)

// mouseInput 是 type 为 INPUT_MOUSE 的 INPUT。
type mouseInput struct {
	Type      uint32
	_         uint32
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	_         uint32
	Extra     uintptr
}

// keyInput 是 type 为 INPUT_KEYBOARD 的 INPUT（联合体按 MOUSEINPUT 的大小补齐）。
type keyInput struct {
	Type  uint32
	_     uint32
	Vk    uint16
	Scan  uint16
	Flags uint32
	Time  uint32
	_     uint32
	Extra uintptr
	_     [8]byte
}

type rect struct{ Left, Top, Right, Bottom int32 }

type monitorInfoEx struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
	Device  [32]uint16
}

var (
	monitorsMu   sync.Mutex
	monitorsAt   time.Time
	monitors     map[string]rect
	monitorsScan map[string]rect
	monitorEnum  = windows.NewCallback(func(hmon, _, _, _ uintptr) uintptr {
		mi := monitorInfoEx{Size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
		if r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			monitorsScan[windows.UTF16ToString(mi.Device[:])] = mi.Monitor
		}
		return 1
	})
)

// monitorRects 返回各显示器在虚拟桌面中的矩形（物理像素），键为 \\.\DISPLAYn，与 Source 的显示器 ID 一致。缓存 1 秒。
func monitorRects() map[string]rect {
	monitorsMu.Lock()
	defer monitorsMu.Unlock()
	if monitors != nil && time.Since(monitorsAt) < time.Second {
		return monitors
	}
	monitorsScan = map[string]rect{}
	_, _, _ = procEnumDisplayMonitors.Call(0, 0, monitorEnum, 0)
	monitors, monitorsAt = monitorsScan, time.Now()
	return monitors
}

// cursorInfo 是 CURSORINFO。
type cursorInfo struct {
	Size, Flags uint32
	Cursor      uintptr
	X, Y        int32
}

const cursorShowing = 0x1

// cursorHiddenOn 报告系统光标是否在显示器 display 上、而且被隐藏（如游戏捕获了鼠标）。
// DXGI 的 PointerVisible 为 0 时分不清是隐藏了还是在别的显示器上。隐藏有两种做法：ShowCursor(FALSE)
// 清掉 CURSOR_SHOWING；SetCursor(NULL) 保留 CURSOR_SHOWING，但 hCursor 为空。
func cursorHiddenOn(display string) bool {
	ci := cursorInfo{Size: uint32(unsafe.Sizeof(cursorInfo{}))}
	if r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || (ci.Flags&cursorShowing != 0 && ci.Cursor != 0) {
		return false
	}
	r, ok := monitorRects()[display]
	return ok && ci.X >= r.Left && ci.X < r.Right && ci.Y >= r.Top && ci.Y < r.Bottom
}

func systemMetric(i uintptr) int32 {
	r, _, _ := procGetSystemMetrics.Call(i)
	return int32(r)
}

type winInput struct {
	keys    map[string]bool
	buttons map[Button]bool
	x, y    int32 // 最近一次的绝对坐标（0–65535）
	restX   float64
	restY   float64
}

// NewInput 返回本机的输入注入实现。
func NewInput() (Input, error) {
	if err := modUser32.Load(); err != nil {
		return nil, ErrUnsupported
	}
	dpiAware()
	return &winInput{keys: map[string]bool{}, buttons: map[Button]bool{}}, nil
}

func (w *winInput) Ready() bool { return true }

// point 把显示器上的归一化坐标换算为 SendInput 的虚拟桌面绝对坐标（0–65535）。
func (w *winInput) point(display string, x, y float64) (int32, int32, bool) {
	r, ok := monitorRects()[display]
	if !ok || r.Right <= r.Left || r.Bottom <= r.Top {
		return 0, 0, false
	}
	px := float64(r.Left) + min(clamp01(x)*float64(r.Right-r.Left), float64(r.Right-r.Left-1))
	py := float64(r.Top) + min(clamp01(y)*float64(r.Bottom-r.Top), float64(r.Bottom-r.Top-1))
	return absCoord(px, systemMetric(smXVirtualScreen), systemMetric(smCXVirtualScreen)),
		absCoord(py, systemMetric(smYVirtualScreen), systemMetric(smCYVirtualScreen)), true
}

// absCoord 把虚拟桌面上的像素坐标归一化到 0–65535（系统换算回像素时取整，像素中心不会落到相邻像素）。
func absCoord(p float64, origin, size int32) int32 {
	if size <= 1 {
		return 0
	}
	return int32(math.Round((p - float64(origin) + 0.5) * 65535 / float64(size)))
}

func sendMouse(in ...mouseInput) {
	if len(in) == 0 {
		return
	}
	_, _, _ = procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
}

func sendKeys(in ...keyInput) {
	if len(in) == 0 {
		return
	}
	_, _, _ = procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
}

func (w *winInput) mouse(flags, data uint32) {
	sendMouse(mouseInput{Type: inputMouse, Dx: w.x, Dy: w.y, MouseData: data, Flags: flags | mouseeventfMove | mouseeventfAbsolute | mouseeventfVirtualDesk})
}

func (w *winInput) Move(display string, x, y float64) {
	if ax, ay, ok := w.point(display, x, y); ok {
		w.x, w.y = ax, ay
		w.mouse(0, 0)
	}
}

func buttonFlags(b Button, down bool) (flags, data uint32, ok bool) {
	pick := func(d, u uint32) uint32 {
		if down {
			return d
		}
		return u
	}
	switch b {
	case ButtonLeft:
		return pick(mouseeventfLeftDown, mouseeventfLeftUp), 0, true
	case ButtonRight:
		return pick(mouseeventfRightDown, mouseeventfRightUp), 0, true
	case ButtonMiddle:
		return pick(mouseeventfMiddleDown, mouseeventfMiddleUp), 0, true
	case ButtonBack:
		return pick(mouseeventfXDown, mouseeventfXUp), 1, true
	case ButtonForward:
		return pick(mouseeventfXDown, mouseeventfXUp), 2, true
	}
	return 0, 0, false
}

func (w *winInput) Button(display string, x, y float64, b Button, down bool) {
	ax, ay, ok := w.point(display, x, y)
	if !ok && !down {
		// 按住时显示器断开了：就地松开，否则一直是按下的。
		w.ButtonHere(b, false)
		return
	}
	flags, data, valid := buttonFlags(b, down)
	if !ok || !valid || (!down && !w.buttons[b]) {
		return
	}
	if down {
		w.buttons[b] = true
	} else {
		delete(w.buttons, b)
	}
	// 双击由系统按时间和距离识别，不需要计数。
	w.x, w.y = ax, ay
	w.mouse(flags, data)
}

func (w *winInput) Wheel(display string, x, y, dx, dy float64) {
	ax, ay, ok := w.point(display, x, y)
	if !ok {
		return
	}
	if ax != w.x || ay != w.y {
		w.x, w.y = ax, ay
		w.mouse(0, 0)
	}
	w.WheelHere(dx, dy)
}

// MoveBy 不带 MOUSEEVENTF_ABSOLUTE：系统按鼠标速度与“提高指针精确度”换算光标位移，Raw Input 收到原始位移。
func (w *winInput) MoveBy(dx, dy int) {
	if dx != 0 || dy != 0 {
		sendMouse(mouseInput{Type: inputMouse, Dx: int32(dx), Dy: int32(dy), Flags: mouseeventfMove})
	}
}

func (w *winInput) ButtonHere(b Button, down bool) {
	flags, data, ok := buttonFlags(b, down)
	if !ok || (!down && !w.buttons[b]) {
		return
	}
	if down {
		w.buttons[b] = true
	} else {
		delete(w.buttons, b)
	}
	sendMouse(mouseInput{Type: inputMouse, MouseData: data, Flags: flags})
}

func (w *winInput) WheelHere(dx, dy float64) {
	// 网页向下为正，Windows 的 WHEEL 向上为正；HWHEEL 向右为正。
	w.restX += dx * wheelDelta / wheelPixels
	w.restY -= dy * wheelDelta / wheelPixels
	if math.IsNaN(w.restX+w.restY) || math.IsInf(w.restX+w.restY, 0) {
		w.restX, w.restY = 0, 0 // 不让一个非法值让之后的滚轮全部失效（调用方已过滤，这里兜底）
		return
	}
	wx, wy := math.Trunc(w.restX), math.Trunc(w.restY)
	w.restX -= wx
	w.restY -= wy
	var in []mouseInput
	if wy != 0 {
		in = append(in, mouseInput{Type: inputMouse, MouseData: uint32(int32(wy)), Flags: mouseeventfWheel})
	}
	if wx != 0 {
		in = append(in, mouseInput{Type: inputMouse, MouseData: uint32(int32(wx)), Flags: mouseeventfHWheel})
	}
	sendMouse(in...)
}

// keyEvent 构造按键事件：有扫描码时按扫描码发送，否则按虚拟键码。
func keyEvent(code string, down bool) (keyInput, bool) {
	in := keyInput{Type: inputKeyboard}
	if !down {
		in.Flags |= keyeventfKeyUp
	}
	if sc, ok := scanCodes[code]; ok {
		in.Scan = sc & 0xff
		in.Flags |= keyeventfScanCode
		if sc>>8 == 0xe0 {
			in.Flags |= keyeventfExtendedKey
		}
		return in, true
	}
	if vk, ok := virtualKeys[code]; ok {
		in.Vk = vk
		return in, true
	}
	return in, false
}

func (w *winInput) Key(code string, down, _ bool) {
	if code == "OSLeft" || code == "OSRight" {
		code = "Meta" + code[2:]
	}
	in, ok := keyEvent(code, down)
	if !ok || (!down && !w.keys[code]) {
		return
	}
	if down {
		w.keys[code] = true
	} else {
		delete(w.keys, code)
	}
	// 自动重复就是再发一次按下。
	sendKeys(in)
}

func (w *winInput) Text(s string) {
	var in []keyInput
	for _, u := range utf16.Encode([]rune(s)) {
		in = append(in,
			keyInput{Type: inputKeyboard, Scan: u, Flags: keyeventfUnicode},
			keyInput{Type: inputKeyboard, Scan: u, Flags: keyeventfUnicode | keyeventfKeyUp})
	}
	sendKeys(in...)
}

func (w *winInput) ReleaseAll() {
	// 在光标当前位置松开：相对移动之后 w.x、w.y 已经过时。
	for b := range w.buttons {
		if flags, data, ok := buttonFlags(b, false); ok {
			sendMouse(mouseInput{Type: inputMouse, MouseData: data, Flags: flags})
		}
		delete(w.buttons, b)
	}
	var mods []keyInput
	for code := range w.keys {
		in, _ := keyEvent(code, false)
		if _, mod := modifierCodes[code]; mod {
			mods = append(mods, in)
		} else {
			sendKeys(in)
		}
		delete(w.keys, code)
	}
	// 先松开普通键，再松开修饰键。
	sendKeys(mods...)
	w.restX, w.restY = 0, 0
}

var modifierCodes = map[string]bool{
	"ShiftLeft": true, "ShiftRight": true, "ControlLeft": true, "ControlRight": true,
	"AltLeft": true, "AltRight": true, "MetaLeft": true, "MetaRight": true,
}

// scanCodes 把 KeyboardEvent.code 映射到 Set 1 扫描码，0xE0xx 为扩展键（与 Chromium 的 dom_code_data 一致）。
var scanCodes = map[string]uint16{
	"Escape": 0x01, "Digit1": 0x02, "Digit2": 0x03, "Digit3": 0x04, "Digit4": 0x05, "Digit5": 0x06, "Digit6": 0x07,
	"Digit7": 0x08, "Digit8": 0x09, "Digit9": 0x0a, "Digit0": 0x0b, "Minus": 0x0c, "Equal": 0x0d, "Backspace": 0x0e,
	"Tab": 0x0f, "KeyQ": 0x10, "KeyW": 0x11, "KeyE": 0x12, "KeyR": 0x13, "KeyT": 0x14, "KeyY": 0x15, "KeyU": 0x16,
	"KeyI": 0x17, "KeyO": 0x18, "KeyP": 0x19, "BracketLeft": 0x1a, "BracketRight": 0x1b, "Enter": 0x1c,
	"ControlLeft": 0x1d, "KeyA": 0x1e, "KeyS": 0x1f, "KeyD": 0x20, "KeyF": 0x21, "KeyG": 0x22, "KeyH": 0x23,
	"KeyJ": 0x24, "KeyK": 0x25, "KeyL": 0x26, "Semicolon": 0x27, "Quote": 0x28, "Backquote": 0x29,
	"ShiftLeft": 0x2a, "Backslash": 0x2b, "KeyZ": 0x2c, "KeyX": 0x2d, "KeyC": 0x2e, "KeyV": 0x2f, "KeyB": 0x30,
	"KeyN": 0x31, "KeyM": 0x32, "Comma": 0x33, "Period": 0x34, "Slash": 0x35, "ShiftRight": 0x36,
	"NumpadMultiply": 0x37, "AltLeft": 0x38, "Space": 0x39, "CapsLock": 0x3a,
	"F1": 0x3b, "F2": 0x3c, "F3": 0x3d, "F4": 0x3e, "F5": 0x3f, "F6": 0x40, "F7": 0x41, "F8": 0x42, "F9": 0x43, "F10": 0x44,
	"ScrollLock": 0x46, "Numpad7": 0x47, "Numpad8": 0x48, "Numpad9": 0x49, "NumpadSubtract": 0x4a,
	"Numpad4": 0x4b, "Numpad5": 0x4c, "Numpad6": 0x4d, "NumpadAdd": 0x4e, "Numpad1": 0x4f, "Numpad2": 0x50,
	"Numpad3": 0x51, "Numpad0": 0x52, "NumpadDecimal": 0x53, "IntlBackslash": 0x56, "F11": 0x57, "F12": 0x58,
	"NumpadEqual": 0x59, "F13": 0x64, "F14": 0x65, "F15": 0x66, "F16": 0x67, "F17": 0x68, "F18": 0x69,
	"F19": 0x6a, "F20": 0x6b, "F21": 0x6c, "F22": 0x6d, "F23": 0x6e, "KanaMode": 0x70, "Lang2": 0x71,
	"Lang1": 0x72, "IntlRo": 0x73, "F24": 0x76, "Convert": 0x79, "NonConvert": 0x7b, "IntlYen": 0x7d,
	"NumpadComma": 0x7e,
	"NumpadEnter": 0xe01c, "ControlRight": 0xe01d, "NumpadDivide": 0xe035, "PrintScreen": 0xe037,
	"AltRight": 0xe038, "NumLock": 0xe045, "Home": 0xe047, "ArrowUp": 0xe048, "PageUp": 0xe049,
	"ArrowLeft": 0xe04b, "ArrowRight": 0xe04d, "End": 0xe04f, "ArrowDown": 0xe050, "PageDown": 0xe051,
	"Insert": 0xe052, "Delete": 0xe053, "MetaLeft": 0xe05b, "MetaRight": 0xe05c, "ContextMenu": 0xe05d,
}

// virtualKeys 是没有可靠扫描码的键，按虚拟键码发送（Pause 的扫描码是 E1 序列）。
var virtualKeys = map[string]uint16{
	"Pause": 0x13, "AudioVolumeMute": 0xad, "AudioVolumeDown": 0xae, "AudioVolumeUp": 0xaf,
	"MediaTrackNext": 0xb0, "MediaTrackPrevious": 0xb1, "MediaStop": 0xb2, "MediaPlayPause": 0xb3,
}
