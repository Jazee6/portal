package desktop

// NV12 帧处理：BGRA 转换（CPU 回落路径）、光标叠加、测试用的反向转换。颜色按 BT.709 有限范围（16–235）。

// rgbToYUV 把 RGB 换算为 BT.709 有限范围的 YUV。
func rgbToYUV(r, g, b int) (y, u, v byte) {
	return byte((47*r+157*g+16*b+128)>>8 + 16),
		byte((-26*r-87*g+112*b+128)>>8 + 128),
		byte((112*r-102*g-10*b+128)>>8 + 128)
}

// bgraToNV12 把 sw×sh 的 BGRA（行距 stride）按最近邻缩放并转换为 dw×dh 的 NV12，写入 dst（长度 dw*dh*3/2）。
func bgraToNV12(dst []byte, dw, dh int, src []byte, sw, sh, stride int) {
	yp, uv := dst[:dw*dh], dst[dw*dh:]
	for oy := range dh {
		sy := oy * sh / dh
		row := src[sy*stride:]
		for ox := range dw {
			p := row[(ox*sw/dw)*4:]
			y, u, v := rgbToYUV(int(p[2]), int(p[1]), int(p[0]))
			yp[oy*dw+ox] = y
			if oy%2 == 0 && ox%2 == 0 {
				i := (oy/2)*dw + ox
				uv[i], uv[i+1] = u, v
			}
		}
	}
}

// nv12ToRGBA 是 bgraToNV12 的反向转换（诊断与测试用）。
func nv12ToRGBA(src []byte, w, h int) []byte {
	out := make([]byte, w*h*4)
	clamp := func(v int) byte { return byte(min(max(v, 0), 255)) }
	for y := range h {
		for x := range w {
			i := (y/2)*w + x&^1
			c := (int(src[y*w+x]) - 16) * 298
			d, e := int(src[w*h+i])-128, int(src[w*h+i+1])-128
			p := out[(y*w+x)*4:]
			p[0] = clamp((c + 459*e + 128) >> 8)
			p[1] = clamp((c - 55*d - 136*e + 128) >> 8)
			p[2] = clamp((c + 541*d + 128) >> 8)
			p[3] = 255
		}
	}
	return out
}

// DXGI_OUTDUPL_POINTER_SHAPE_TYPE
const (
	pointerMonochrome  = 1
	pointerColor       = 2
	pointerMaskedColor = 4
)

// cursorImage 是转换好的光标：每像素 R、G、B、A（非预乘），invert 为真的像素反色。
type cursorImage struct {
	w, h   int
	rgba   []byte
	invert []bool
}

// parseCursor 转换 DXGI 的光标形状。单色光标的 buf 上半是 AND 掩码、下半是 XOR 掩码（每像素 1 位）；
// 彩色光标是 32 位 BGRA；带掩码的彩色光标中 alpha 为 0xFF 的像素与屏幕异或（近似为反色）。
func parseCursor(typ, w, h, pitch int, buf []byte) *cursorImage {
	if typ == pointerMonochrome {
		h /= 2
	}
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil
	}
	need := pitch * h
	if typ == pointerMonochrome {
		need *= 2
	}
	if len(buf) < need {
		return nil
	}
	c := &cursorImage{w: w, h: h, rgba: make([]byte, w*h*4), invert: make([]bool, w*h)}
	for y := range h {
		for x := range w {
			i := y*w + x
			p := c.rgba[i*4:]
			switch typ {
			case pointerMonochrome:
				bit := byte(0x80) >> (x % 8)
				and := buf[y*pitch+x/8]&bit != 0
				xor := buf[(y+h)*pitch+x/8]&bit != 0
				switch {
				case !and:
					v := byte(0)
					if xor {
						v = 255
					}
					p[0], p[1], p[2], p[3] = v, v, v, 255
				case xor:
					c.invert[i] = true
				}
			case pointerColor:
				s := buf[y*pitch+x*4:]
				p[0], p[1], p[2], p[3] = s[2], s[1], s[0], s[3]
			case pointerMaskedColor:
				s := buf[y*pitch+x*4:]
				switch {
				case s[3] == 0:
					p[0], p[1], p[2], p[3] = s[2], s[1], s[0], 255
				case s[0]|s[1]|s[2] != 0:
					c.invert[i] = true
				}
			default:
				return nil
			}
		}
	}
	return c
}

// drawCursor 把光标画进 fw×fh 的 NV12 帧。(px, py) 是光标左上角在源画面中的位置，scale 是输出与源画面的比例。
func drawCursor(f []byte, fw, fh int, c *cursorImage, px, py int, scale float64) {
	if c == nil || scale <= 0 {
		return
	}
	yp, uv := f[:fw*fh], f[fw*fh:]
	x0, y0 := int(float64(px)*scale), int(float64(py)*scale)
	x1, y1 := int(float64(px+c.w)*scale+0.5), int(float64(py+c.h)*scale+0.5)
	for oy := max(y0, 0); oy < min(y1, fh); oy++ {
		cy := min(int(float64(oy-y0)/scale), c.h-1)
		for ox := max(x0, 0); ox < min(x1, fw); ox++ {
			cx := min(int(float64(ox-x0)/scale), c.w-1)
			i := cy*c.w + cx
			chroma := oy%2 == 0 && ox%2 == 0
			ci := (oy/2)*fw + ox&^1
			if c.invert[i] {
				yp[oy*fw+ox] = byte(min(max(251-int(yp[oy*fw+ox]), 16), 235))
				if chroma {
					uv[ci], uv[ci+1] = byte(min(256-int(uv[ci]), 255)), byte(min(256-int(uv[ci+1]), 255))
				}
				continue
			}
			p := c.rgba[i*4:]
			a := int(p[3])
			if a == 0 {
				continue
			}
			y, u, v := rgbToYUV(int(p[0]), int(p[1]), int(p[2]))
			blend := func(dst *byte, src byte) { *dst = byte((int(src)*a + int(*dst)*(255-a) + 127) / 255) }
			blend(&yp[oy*fw+ox], y)
			if chroma {
				blend(&uv[ci], u)
				blend(&uv[ci+1], v)
			}
		}
	}
}
