//go:build darwin

package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"math"
	"runtime"
	"sync"
	"unicode/utf8"
	"unsafe"

	"github.com/ebitengine/purego/objc"
)

// macOS：NSPasteboard（AppKit）。轮询 changeCount 不读取内容，只在变化后才读。

const (
	utiText = "public.utf8-plain-text"
	utiPNG  = "public.png"
	utiTIFF = "public.tiff"

	nsUTF8StringEncoding     = 4
	nsBitmapImageFileTypePNG = 4
)

var (
	clipOnce sync.Once
	clipErr  error
)

func loadClipboard() error {
	clipOnce.Do(func() {
		if clipErr = loadMac(); clipErr != nil {
			return
		}
		if _, err := framework("AppKit"); err != nil {
			clipErr = fmt.Errorf("desktop: load AppKit: %w", err)
			return
		}
		if objc.GetClass("NSPasteboard") == 0 {
			clipErr = errors.New("desktop: NSPasteboard not found")
		}
	})
	return clipErr
}

type macClipboard struct{}

// NewClipboard 返回本机的系统剪贴板。
func NewClipboard() (Clipboard, error) {
	if err := loadClipboard(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	return macClipboard{}, nil
}

func pasteboard() objc.ID { return class("NSPasteboard").Send(sel("generalPasteboard")) }

func (macClipboard) ChangeCount() int64 {
	var n int64
	withPool(func() { n = objc.Send[int64](pasteboard(), sel("changeCount")) })
	return n
}

// maxClipPixels 是剪贴板图片在 TIFF / PNG 之间转换时允许的最大像素数：转换要解出未压缩的位图（每像素 4 字节以上），
// 几 KB 的 PNG 也可能声明出几十亿像素。
const maxClipPixels = 32 << 20

func (macClipboard) Read() (Clip, int64, error) {
	var c Clip
	var n int64
	// 读的过程中剪贴板又变了时重读：文本与图片要来自同一次复制，计数要与内容对应。
	for range 3 {
		withPool(func() {
			pb := pasteboard()
			n = objc.Send[int64](pb, sel("changeCount"))
			c = readPasteboard(pb)
		})
		if after := (macClipboard{}).ChangeCount(); after == n {
			break
		}
	}
	return c, n, nil
}

// readPasteboard 读取文本与图片，超过 MaxClip 的部分不复制（Fit 也会丢掉）。
func readPasteboard(pb objc.ID) Clip {
	var c Clip
	c.Text = nsStringBytes(pb.Send(sel("stringForType:"), nsString(utiText)), MaxClip)
	data := pb.Send(sel("dataForType:"), nsString(utiPNG))
	if data == 0 {
		// 很多来源（预览、部分截图）只放 TIFF。
		if tiff := pb.Send(sel("dataForType:"), nsString(utiTIFF)); tiff != 0 {
			if rep := class("NSBitmapImageRep").Send(sel("imageRepWithData:"), tiff); rep != 0 && repPixels(rep) <= maxClipPixels {
				data = rep.Send(sel("representationUsingType:properties:"), uintptr(nsBitmapImageFileTypePNG), class("NSDictionary").Send(sel("dictionary")))
			}
		}
	}
	c.PNG = nsDataBytes(data, MaxClip)
	return c
}

func repPixels(rep objc.ID) int64 {
	w, h := objc.Send[int64](rep, sel("pixelsWide")), objc.Send[int64](rep, sel("pixelsHigh"))
	if w <= 0 || h <= 0 {
		return math.MaxInt64
	}
	return w * h
}

func (macClipboard) Write(c Clip) (int64, error) {
	var n int64
	var err error
	// 先检查、构造好内容再清空剪贴板：非法 UTF-8 时 NSString 是 nil，先清空就会把本机剪贴板清掉。
	if !utf8.ValidString(c.Text) {
		return 0, errors.New("desktop: clipboard text is not valid UTF-8")
	}
	// PNG 解码成 TIFF 前先看声明的尺寸：解压炸弹会解出几 GB 的位图。
	tiffOK := false
	if len(c.PNG) > 0 {
		cfg, perr := png.DecodeConfig(bytes.NewReader(c.PNG))
		if perr != nil {
			return 0, fmt.Errorf("desktop: clipboard image: %w", perr)
		}
		tiffOK = int64(cfg.Width)*int64(cfg.Height) <= maxClipPixels
	}
	withPool(func() {
		var text, data objc.ID
		if c.Text != "" {
			if text = nsString(c.Text); text == 0 {
				err = errors.New("desktop: write text to pasteboard failed")
				return
			}
		}
		if len(c.PNG) > 0 {
			data = nsData(c.PNG)
		}
		pb := pasteboard()
		objc.Send[int64](pb, sel("clearContents"))
		if text != 0 && !objc.Send[bool](pb, sel("setString:forType:"), text, nsString(utiText)) {
			err = errors.New("desktop: write text to pasteboard failed")
		}
		if data != 0 {
			if !objc.Send[bool](pb, sel("setData:forType:"), data, nsString(utiPNG)) {
				err = errors.New("desktop: write image to pasteboard failed")
			}
			// 同时放一份 TIFF，兼容只认 TIFF 的应用。
			if rep := class("NSBitmapImageRep").Send(sel("imageRepWithData:"), data); tiffOK && rep != 0 {
				if tiff := rep.Send(sel("TIFFRepresentation")); tiff != 0 {
					objc.Send[bool](pb, sel("setData:forType:"), tiff, nsString(utiTIFF))
				}
			}
		}
		n = objc.Send[int64](pb, sel("changeCount"))
	})
	return n, err
}

// nsString 创建一个 autorelease 的 NSString。
func nsString(s string) objc.ID {
	b := []byte(s)
	var p unsafe.Pointer
	if len(b) > 0 {
		p = unsafe.Pointer(&b[0])
	}
	ns := class("NSString").Send(sel("alloc")).Send(sel("initWithBytes:length:encoding:"), p, uintptr(len(b)), uintptr(nsUTF8StringEncoding))
	runtime.KeepAlive(b)
	return ns.Send(sel("autorelease"))
}

// nsData 创建一个 autorelease 的 NSData（复制 b）。
func nsData(b []byte) objc.ID {
	var p unsafe.Pointer
	if len(b) > 0 {
		p = unsafe.Pointer(&b[0])
	}
	d := class("NSData").Send(sel("dataWithBytes:length:"), p, uintptr(len(b)))
	runtime.KeepAlive(b)
	return d
}

// nsStringBytes 返回 NSString 的 UTF-8 字节；超过 limit 字节时返回空（不复制）。
func nsStringBytes(ns objc.ID, limit int) string {
	if ns == 0 {
		return ""
	}
	n := objc.Send[uintptr](ns, sel("lengthOfBytesUsingEncoding:"), uintptr(nsUTF8StringEncoding))
	if n == 0 || n > uintptr(limit) {
		return ""
	}
	p := ns.Send(sel("UTF8String"))
	if p == 0 {
		return ""
	}
	return string(unsafe.Slice((*byte)(cPtr(uintptr(p))), n))
}

// nsDataBytes 复制 NSData 的内容；超过 limit 字节时返回 nil。
func nsDataBytes(d objc.ID, limit int) []byte {
	if d == 0 {
		return nil
	}
	n := objc.Send[uintptr](d, sel("length"))
	if n > uintptr(limit) {
		return nil
	}
	p := objc.Send[uintptr](d, sel("bytes"))
	if n == 0 || p == 0 {
		return nil
	}
	return append([]byte(nil), unsafe.Slice((*byte)(cPtr(p)), n)...)
}
