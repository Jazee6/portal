//go:build windows

package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"runtime"
	"time"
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

// globalBytes 复制一个 HGLOBAL 的内容；超过 limit 字节时返回 nil（不复制）。
func globalBytes(h uintptr, limit int) []byte {
	if h == 0 {
		return nil
	}
	n, _, _ := procGlobalSize.Call(h)
	if n == 0 || n > uintptr(limit) {
		return nil
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return nil
	}
	defer procGlobalUnlock.Call(h) //nolint:errcheck
	return bytes.Clone(unsafe.Slice((*byte)(cPtr(p)), n))
}

func getData(f uintptr, limit int) []byte {
	if !available(f) {
		return nil
	}
	h, _, _ := procGetClipboardData.Call(f)
	return globalBytes(h, limit)
}

// 各格式读取的上限：UTF-16 文本最多是 UTF-8 的两倍；DIB 是未压缩的位图。
const (
	maxClipText = 2*MaxClip + 2
	maxClipDIB  = 4*maxClipPixels + 4096
)

func (c *winClipboard) Read() (Clip, int64, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := open(); err != nil {
		return Clip{}, 0, err
	}
	defer procCloseClipboard.Call() //nolint:errcheck
	var clip Clip
	if b := getData(cfUnicodeText, maxClipText); len(b) >= 2 {
		clip.Text = utf16Text(b)
	}
	if c.png != 0 {
		if b := getData(c.png, MaxClip); len(b) > 8 && bytes.HasPrefix(b, []byte("\x89PNG")) {
			clip.PNG = b
		}
	}
	if clip.PNG == nil {
		for _, f := range []uintptr{cfDIBV5, cfDIB} {
			if b := getData(f, maxClipDIB); b != nil {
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
func setData(f uintptr, b []byte) error {
	if len(b) == 0 {
		return nil
	}
	h, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(len(b)))
	if h == 0 {
		return fmt.Errorf("desktop: GlobalAlloc: %w", err)
	}
	p, _, err := procGlobalLock.Call(h)
	if p == 0 {
		_, _, _ = procGlobalFree.Call(h)
		return fmt.Errorf("desktop: GlobalLock: %w", err)
	}
	copy(unsafe.Slice((*byte)(cPtr(p)), len(b)), b)
	_, _, _ = procGlobalUnlock.Call(h)
	if r, _, err := procSetClipboardData.Call(f, h); r == 0 {
		_, _, _ = procGlobalFree.Call(h)
		return fmt.Errorf("desktop: SetClipboardData: %w", err)
	}
	return nil
}

func (c *winClipboard) Write(clip Clip) (int64, error) {
	// 先在锁外解码图片，缩短占用剪贴板的时间。解码前先看声明的尺寸：解压炸弹会解出几 GB 的位图。
	var dib []byte
	if len(clip.PNG) > 0 {
		if cfg, err := png.DecodeConfig(bytes.NewReader(clip.PNG)); err == nil && cfg.Width*cfg.Height <= maxClipPixels {
			if img, err := png.Decode(bytes.NewReader(clip.PNG)); err == nil {
				dib = imageToDIB(img)
			}
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := open(); err != nil {
		return 0, err
	}
	defer procCloseClipboard.Call() //nolint:errcheck
	if r, _, err := procEmptyClipboard.Call(); r == 0 {
		return 0, fmt.Errorf("desktop: EmptyClipboard: %w", err)
	}
	var errs []error
	if clip.Text != "" {
		errs = append(errs, setData(cfUnicodeText, clipboardText(clip.Text)))
	}
	if c.png != 0 {
		errs = append(errs, setData(c.png, clip.PNG))
	}
	errs = append(errs, setData(cfDIB, dib))
	// 关闭之前读序列号：关闭之后读到的可能已经是其他程序写入之后的。
	return c.ChangeCount(), errors.Join(errs...)
}
