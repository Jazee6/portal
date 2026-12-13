package desktop

// 4:4:4 色度辅助码流（见 ADR-0011、protocol.md §7 4:4:4）：画面静止、主码流补完后，另编一路 4:2:0 帧，
// 装下编码尺寸 w×h 的全分辨率 U 与 V 两个平面（共 2·w·h 个采样）。网页用主码流的 Y 与辅助帧的 U、V 拼回 4:4:4。
// 主码流的色度不参与拼合：它由平台转换（D3D11 视频处理器、ScreenCaptureKit）生成，是点采样还是平均因实现而异，
// 拿它反推缺的采样会把误差放大，所以辅助帧比 RDP AVC444 多带四分之一的色度，换来与主码流的色度无关。
//
// 辅助帧是 w × auxHeight(h) 的 NV12，布局（行都是 w 个字节）：
//   - Y 平面第 [0, h) 行：U 平面；
//   - Y 平面第 [h, ah) 行：V 平面的第 [0, ah−h) 行；
//   - UV 平面（ah/2 行）的前 2h−ah 行：V 平面的其余各行；剩下的行填 128。
// ah ≥ 4h/3 时 UV 平面正好放得下。

// auxMaxMBs 是辅助帧最多的宏块数：H.264 Level 5.2 的单帧上限（2560×1600 的辅助帧为 2560×2144，约 21440 个）。
// 4K 原生的辅助帧（3840×2880）超出，不编辅助码流。
const auxMaxMBs = 36864

// auxHeight 返回编码尺寸为 w×h 时辅助帧的高度：至少 4h/3，按 16 对齐。
func auxHeight(h int) int {
	return ((h*4+2)/3 + 15) &^ 15
}

// auxFits 报告编码尺寸 w×h 能否编辅助码流。
func auxFits(w, h int) bool {
	return w > 0 && h > 0 && ((w+15)/16)*((auxHeight(h)+15)/16) <= auxMaxMBs
}

// bgraToAux 把 sw×sh 的 BGRA（行距 stride）缩放到 dw×dh，换算出全分辨率的 U、V，按上面的布局写进 dst（长度 dw*auxHeight(dh)*3/2）。
// 缩放用双线性插值（主码流由视频处理器缩放，色度对不齐半个像素看不出来），尺寸相同时逐像素换算。
func bgraToAux(dst []byte, dw, dh int, src []byte, sw, sh, stride int) {
	ah := auxHeight(dh)
	yp, uv := dst[:dw*ah], dst[dw*ah:dw*ah*3/2]
	split := ah - dh // V 平面的前 split 行放在 Y 平面
	vRow := func(y int) []byte {
		if y < split {
			return yp[(dh+y)*dw : (dh+y+1)*dw]
		}
		return uv[(y-split)*dw : (y-split+1)*dw]
	}
	for i := (dh - split) * dw; i < len(uv); i++ {
		uv[i] = 128
	}
	if sw == dw && sh == dh {
		for y := range dh {
			row := src[y*stride:]
			ur, vr := yp[y*dw:(y+1)*dw], vRow(y)
			for x := range dw {
				p := row[x*4:]
				_, u, v := rgbToYUV(int(p[2]), int(p[1]), int(p[0]))
				ur[x], vr[x] = u, v
			}
		}
		return
	}
	// 双线性：输出像素中心对应的源坐标（8 位定点小数）。
	xs, xf := make([]int, dw), make([]int, dw)
	for x := range dw {
		xs[x], xf[x] = sample(x, dw, sw)
	}
	for y := range dh {
		sy, fy := sample(y, dh, sh)
		r0, r1 := src[sy*stride:], src[min(sy+1, sh-1)*stride:]
		ur, vr := yp[y*dw:(y+1)*dw], vRow(y)
		for x := range dw {
			a, b := xs[x]*4, min(xs[x]+1, sw-1)*4
			fx := xf[x]
			var c [3]int
			for k := range 3 {
				top := int(r0[a+k])*(256-fx) + int(r0[b+k])*fx
				bot := int(r1[a+k])*(256-fx) + int(r1[b+k])*fx
				c[k] = (top*(256-fy) + bot*fy + 1<<15) >> 16
			}
			_, u, v := rgbToYUV(c[2], c[1], c[0])
			ur[x], vr[x] = u, v
		}
	}
}

// sample 返回输出第 i 个像素（共 n 个）的中心在源（共 m 个）上的整数位置与 8 位小数。
func sample(i, n, m int) (pos, frac int) {
	// 源坐标 = (i + 0.5) · m / n − 0.5，以 1/256 为单位。
	p := ((2*i+1)*m*256/n - 256) / 2
	if p < 0 {
		return 0, 0
	}
	return min(p>>8, m-1), p & 255
}

// auxToRGBA 用主码流的 Y 平面（w×h）与辅助帧拼回 4:4:4 并转成 RGBA（诊断与测试用，网页在着色器里做同样的事）。
func auxToRGBA(y, aux []byte, w, h int) []byte {
	u, v := auxPlanes(aux, w, h)
	out := make([]byte, w*h*4)
	clamp := func(x int) byte { return byte(min(max(x, 0), 255)) }
	for i := range w * h {
		c := (int(y[i]) - 16) * 298
		d, e := int(u[i])-128, int(v[i])-128
		p := out[i*4:]
		p[0] = clamp((c + 459*e + 128) >> 8)
		p[1] = clamp((c - 55*d - 136*e + 128) >> 8)
		p[2] = clamp((c + 541*d + 128) >> 8)
		p[3] = 255
	}
	return out
}

// auxPlanes 从辅助帧取回 U、V 两个平面（各 w×h），是 bgraToAux 布局的反向（测试与网页实现的参照）。
func auxPlanes(aux []byte, w, h int) (u, v []byte) {
	ah := auxHeight(h)
	yp, uv := aux[:w*ah], aux[w*ah:]
	split := ah - h
	u = append([]byte(nil), yp[:w*h]...)
	v = make([]byte, 0, w*h)
	v = append(v, yp[w*h:w*ah]...)
	v = append(v, uv[:(h-split)*w]...)
	return u, v
}
