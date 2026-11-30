//go:build darwin

package desktop

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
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

func (macClipboard) Read() (Clip, int64, error) {
	var c Clip
	var n int64
	withPool(func() {
		pb := pasteboard()
		n = objc.Send[int64](pb, sel("changeCount"))
		c.Text = nsStringBytes(pb.Send(sel("stringForType:"), nsString(utiText)))
		data := pb.Send(sel("dataForType:"), nsString(utiPNG))
		if data == 0 {
			// 很多来源（预览、部分截图）只放 TIFF。
			if tiff := pb.Send(sel("dataForType:"), nsString(utiTIFF)); tiff != 0 {
				if rep := class("NSBitmapImageRep").Send(sel("imageRepWithData:"), tiff); rep != 0 {
					data = rep.Send(sel("representationUsingType:properties:"), uintptr(nsBitmapImageFileTypePNG), class("NSDictionary").Send(sel("dictionary")))
				}
			}
		}
		c.PNG = nsDataBytes(data)
	})
	return c, n, nil
}

func (macClipboard) Write(c Clip) (int64, error) {
	var n int64
	var err error
	withPool(func() {
		pb := pasteboard()
		objc.Send[int64](pb, sel("clearContents"))
		if c.Text != "" && !objc.Send[bool](pb, sel("setString:forType:"), nsString(c.Text), nsString(utiText)) {
			err = errors.New("desktop: write text to pasteboard failed")
		}
		if len(c.PNG) > 0 {
			data := nsData(c.PNG)
			if !objc.Send[bool](pb, sel("setData:forType:"), data, nsString(utiPNG)) {
				err = errors.New("desktop: write image to pasteboard failed")
			}
			// 同时放一份 TIFF，兼容只认 TIFF 的应用。
			if rep := class("NSBitmapImageRep").Send(sel("imageRepWithData:"), data); rep != 0 {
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

func nsStringBytes(ns objc.ID) string {
	if ns == 0 {
		return ""
	}
	n := objc.Send[uintptr](ns, sel("lengthOfBytesUsingEncoding:"), uintptr(nsUTF8StringEncoding))
	p := ns.Send(sel("UTF8String"))
	if n == 0 || p == 0 {
		return ""
	}
	return string(unsafe.Slice((*byte)(cPtr(uintptr(p))), n))
}

func nsDataBytes(d objc.ID) []byte {
	if d == 0 {
		return nil
	}
	n := objc.Send[uintptr](d, sel("length"))
	p := objc.Send[uintptr](d, sel("bytes"))
	if n == 0 || p == 0 {
		return nil
	}
	return append([]byte(nil), unsafe.Slice((*byte)(cPtr(p)), n)...)
}
