package desktop

// NV12 帧处理：BGRA 转换（CPU 回落路径）、测试用的反向转换。颜色按 BT.709 有限范围（16–235）。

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
