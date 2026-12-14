package desktop

import (
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"math/bits"
)

// Windows 剪贴板的 CF_DIB / CF_DIBV5 与图片互转。只支持常见的 24、32 位非压缩格式。

var errDIB = errors.New("desktop: unsupported DIB")

const (
	biRGB       = 0
	biBitfields = 3
)

// dibToImage 解码 BITMAPINFOHEADER（或 V4 / V5）开头的 DIB。
func dibToImage(b []byte) (*image.NRGBA, error) {
	if len(b) < 40 {
		return nil, errDIB
	}
	le := binary.LittleEndian
	hdr := int(le.Uint32(b))
	w, h := int(int32(le.Uint32(b[4:]))), int(int32(le.Uint32(b[8:])))
	bpp := int(le.Uint16(b[14:]))
	comp := le.Uint32(b[16:])
	clrUsed := int(le.Uint32(b[32:]))
	topDown := h < 0
	if topDown {
		h = -h
	}
	if hdr < 40 || hdr > len(b) || w <= 0 || h <= 0 || w > 1<<14 || h > 1<<14 || w*h > maxClipPixels || (bpp != 24 && bpp != 32) {
		return nil, errDIB
	}
	masks := [4]uint32{0xff0000, 0xff00, 0xff, 0}
	off := hdr + clrUsed*4
	switch comp {
	case biRGB:
		if bpp == 32 {
			masks[3] = 0xff000000
		}
	case biBitfields:
		if bpp != 32 {
			return nil, errDIB
		}
		src := b[hdr:]
		if hdr >= 56 { // V4 / V5 头里带掩码
			src = b[40:]
		} else {
			off += 12
		}
		if len(src) < 12 {
			return nil, errDIB
		}
		masks[0], masks[1], masks[2] = le.Uint32(src), le.Uint32(src[4:]), le.Uint32(src[8:])
		masks[3] = 0
		if hdr >= 56 {
			masks[3] = le.Uint32(b[52:])
		}
	default:
		return nil, errDIB
	}
	stride := (w*bpp/8 + 3) &^ 3
	size := stride * h
	// 有的程序生成的 V5 头后面仍多带 12 字节掩码。
	if comp == biBitfields && hdr >= 56 && len(b) == off+12+size {
		off += 12
	}
	if off+size > len(b) {
		return nil, errDIB
	}
	px := b[off:]
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	opaque := true
	for y := range h {
		sy := h - 1 - y
		if topDown {
			sy = y
		}
		row := px[sy*stride:]
		for x := range w {
			var v uint32
			if bpp == 32 {
				v = le.Uint32(row[x*4:])
			} else {
				v = uint32(row[x*3]) | uint32(row[x*3+1])<<8 | uint32(row[x*3+2])<<16
			}
			p := img.Pix[y*img.Stride+x*4:]
			p[0], p[1], p[2] = channel(v, masks[0]), channel(v, masks[1]), channel(v, masks[2])
			p[3] = 255
			if masks[3] != 0 {
				p[3] = channel(v, masks[3])
				if p[3] != 0 {
					opaque = false
				}
			}
		}
	}
	// 32 位 BI_RGB 的 alpha 通常没有意义（全为 0），此时当作不透明。
	if masks[3] != 0 && opaque {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	return img, nil
}

// channel 按掩码取出一个通道并缩放到 8 位。
func channel(v, mask uint32) byte {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	width := bits.OnesCount32(mask)
	c := (v & mask) >> shift
	if width >= 8 {
		return byte(c >> (width - 8))
	}
	return byte(c * 255 / (1<<width - 1))
}

// imageToDIB 编码为 32 位、自下而上的 BI_RGB DIB（CF_DIB）。alpha 写进第 4 字节，大多数程序会忽略它。
func imageToDIB(img image.Image) []byte {
	r := img.Bounds()
	w, h := r.Dx(), r.Dy()
	b := make([]byte, 40+w*h*4)
	le := binary.LittleEndian
	le.PutUint32(b, 40)
	le.PutUint32(b[4:], uint32(w))
	le.PutUint32(b[8:], uint32(h))
	le.PutUint16(b[12:], 1)
	le.PutUint16(b[14:], 32)
	le.PutUint32(b[20:], uint32(w*h*4))
	px := b[40:]
	for y := range h {
		row := px[(h-1-y)*w*4:]
		for x := range w {
			c := color.NRGBAModel.Convert(img.At(r.Min.X+x, r.Min.Y+y)).(color.NRGBA)
			p := row[x*4:]
			p[0], p[1], p[2], p[3] = c.B, c.G, c.R, c.A
		}
	}
	return b
}
