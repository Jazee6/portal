//go:build windows

package desktop

import (
	"bytes"
	"errors"
	"image/png"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 剪贴板：文本用 CF_UNICODETEXT；图片读取时优先 "PNG" 格式，其次 CF_DIBV5 / CF_DIB，写入时同时提供 PNG 和 CF_DIB。

var (
	procOpenClipboard              = modUser32.NewProc("OpenClipboard")
	procCloseClipboard             = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard             = modUser32.NewProc("EmptyClipboard")
	procGetClipboardData           = modUser32.NewProc("GetClipboardData")
	procSetClipboardData           = modUser32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = modUser32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormatW   = modUser32.NewProc("RegisterClipboardFormatW")
	procGetClipboardSequenceNumber = modUser32.NewProc("GetClipboardSequenceNumber")
	procGlobalAlloc                = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree                 = modKernel32.NewProc("GlobalFree")
	procGlobalLock                 = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock               = modKernel32.NewProc("GlobalUnlock")
	procGlobalSize                 = modKernel32.NewProc("GlobalSize")
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	cfDIBV5       = 17
	gmemMoveable  = 0x0002
)

var errClipboardBusy = errors.New("desktop: clipboard is busy")

type winClipboard struct {
	png uintptr // 注册的 "PNG" 格式
}

// NewClipboard 返回本机的系统剪贴板。
func NewClipboard() (Clipboard, error) {
	if err := modUser32.Load(); err != nil {
		return nil, ErrUnsupported
	}
	name, _ := windows.UTF16PtrFromString("PNG")
	f, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(name)))
	return &winClipboard{png: f}, nil
}

func (c *winClipboard) ChangeCount() int64 {
	n, _, _ := procGetClipboardSequenceNumber.Call()
	return int64(uint32(n))
}

// open 打开剪贴板：剪贴板的打开状态属于线程，调用方必须已锁定系统线程。其他程序占用时短暂重试。
func open() error {
	for range 10 {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errClipboardBusy
}

func available(f uintptr) bool {
	r, _, _ := procIsClipboardFormatAvailable.Call(f)
	return r != 0
}

// globalBytes 复制一个 HGLOBAL 的内容。
func globalBytes(h uintptr) []byte {
	if h == 0 {
		return nil
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return nil
	}
	defer procGlobalUnlock.Call(h) //nolint:errcheck
	n, _, _ := procGlobalSize.Call(h)
	return bytes.Clone(unsafe.Slice((*byte)(cPtr(p)), n))
}

func getData(f uintptr) []byte {
	if !available(f) {
		return nil
	}
	h, _, _ := procGetClipboardData.Call(f)
	return globalBytes(h)
}

func (c *winClipboard) Read() (Clip, int64, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := open(); err != nil {
		return Clip{}, 0, err
	}
	defer procCloseClipboard.Call() //nolint:errcheck
	var clip Clip
	if b := getData(cfUnicodeText); len(b) >= 2 {
		u := unsafe.Slice((*uint16)(unsafe.Pointer(&b[0])), len(b)/2)
		clip.Text = strings.ReplaceAll(windows.UTF16ToString(u), "\r\n", "\n")
	}
	if c.png != 0 {
		if b := getData(c.png); len(b) > 8 && bytes.HasPrefix(b, []byte("\x89PNG")) {
			clip.PNG = b
		}
	}
	if clip.PNG == nil {
		for _, f := range []uintptr{cfDIBV5, cfDIB} {
			if b := getData(f); b != nil {
				if img, err := dibToImage(b); err == nil {
					var buf bytes.Buffer
					if png.Encode(&buf, img) == nil {
						clip.PNG = buf.Bytes()
						break
					}
				}
			}
		}
	}
	return clip, c.ChangeCount(), nil
}

// setData 把 b 复制到新分配的 HGLOBAL 并交给剪贴板；成功后内存归系统所有，不能释放。
func setData(f uintptr, b []byte) {
	if len(b) == 0 {
		return
	}
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(b)))
	if h == 0 {
		return
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		_, _, _ = procGlobalFree.Call(h)
		return
	}
	copy(unsafe.Slice((*byte)(cPtr(p)), len(b)), b)
	_, _, _ = procGlobalUnlock.Call(h)
	if r, _, _ := procSetClipboardData.Call(f, h); r == 0 {
		_, _, _ = procGlobalFree.Call(h)
	}
}

func (c *winClipboard) Write(clip Clip) (int64, error) {
	// 先在锁外解码图片，缩短占用剪贴板的时间。
	var dib []byte
	if len(clip.PNG) > 0 {
		if img, err := png.Decode(bytes.NewReader(clip.PNG)); err == nil {
			dib = imageToDIB(img)
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := open(); err != nil {
		return 0, err
	}
	_, _, _ = procEmptyClipboard.Call()
	if clip.Text != "" {
		u := utf16.Encode([]rune(strings.ReplaceAll(clip.Text, "\n", "\r\n")))
		u = append(u, 0)
		setData(cfUnicodeText, unsafe.Slice((*byte)(unsafe.Pointer(&u[0])), len(u)*2))
	}
	if c.png != 0 {
		setData(c.png, clip.PNG)
	}
	setData(cfDIB, dib)
	_, _, _ = procCloseClipboard.Call()
	return c.ChangeCount(), nil
}
