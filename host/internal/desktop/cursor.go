package desktop

// 光标由浏览器本地绘制，不画进画面（见 ADR-0009）：平台实现取得光标的形状、位置与是否隐藏，经 StreamConfig.Cursor 推送。

// Cursor 是一个显示器上的光标状态。
type Cursor struct {
	Visible bool
	// Hidden：光标在这个显示器上，但被隐藏（如游戏捕获了鼠标）。Visible 与 Hidden 都为假表示光标在别的显示器上。
	Hidden bool
	// X、Y 是热点位置，相对显示器归一化到 [0,1]。
	X, Y float64
	// Shape 是当前形状，nil 表示还没有。形状变化时换成新的值，同一个值的内容不会再改。
	Shape *CursorShape
}

// CursorShape 是光标图像：RGBA（非预乘），尺寸为显示器的物理像素；HotX、HotY 是热点相对左上角的像素位置。
type CursorShape struct {
	W, H, HotX, HotY int
	RGBA             []byte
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
	need, row := pitch*h, w*4
	if typ == pointerMonochrome {
		need, row = need*2, (w+7)/8
	}
	if pitch < row {
		return nil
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

// shape 转换为浏览器能画的形状：浏览器做不了反色，反色像素画成黑色，周围透明的像素加一圈白色描边，在深浅背景上都看得见。
func (c *cursorImage) shape(hotX, hotY int) *CursorShape {
	s := &CursorShape{W: c.w, H: c.h, HotX: hotX, HotY: hotY, RGBA: make([]byte, len(c.rgba))}
	copy(s.RGBA, c.rgba)
	for i, inv := range c.invert {
		if inv {
			copy(s.RGBA[i*4:], []byte{0, 0, 0, 255})
		}
	}
	for y := range c.h {
		for x := range c.w {
			i := y*c.w + x
			if c.invert[i] || s.RGBA[i*4+3] != 0 || !c.nearInvert(x, y) {
				continue
			}
			copy(s.RGBA[i*4:], []byte{255, 255, 255, 255})
		}
	}
	return s
}

// nearInvert 报告 (x, y) 周围 8 个像素中是否有反色像素。
func (c *cursorImage) nearInvert(x, y int) bool {
	for dy := -1; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			nx, ny := x+dx, y+dy
			if (dx != 0 || dy != 0) && nx >= 0 && ny >= 0 && nx < c.w && ny < c.h && c.invert[ny*c.w+nx] {
				return true
			}
		}
	}
	return false
}
