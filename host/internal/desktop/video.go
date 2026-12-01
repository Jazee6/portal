package desktop

import (
	"errors"
	"slices"
)

// 两个平台共用的编码参数。
const (
	maxWidth  = 2560
	maxHeight = 1600
	bitRate   = 8_000_000
	maxFPS    = 60
)

// outputSize 把物理像素缩放到 maxWidth×maxHeight 以内，保持宽高比，取偶数。
func outputSize(w, h int) (int, int) {
	s := min(1, float64(maxWidth)/float64(w), float64(maxHeight)/float64(h))
	return int(float64(w)*s) &^ 1, int(float64(h)*s) &^ 1
}

// H.264 NALU 类型。
const (
	nalIDR = 5
	nalSPS = 7
	nalPPS = 8
)

// nalUnits 按起始码（00 00 01 或 00 00 00 01）拆分 Annex B 码流，返回不含起始码的 NALU。
func nalUnits(b []byte) [][]byte {
	var out [][]byte
	start := -1
	for i := 0; i+2 < len(b); {
		if b[i] != 0 || b[i+1] != 0 || b[i+2] != 1 {
			i++
			continue
		}
		if start >= 0 {
			end := i
			// 4 字节起始码的第一个 0 不属于上一个 NALU。
			for end > start && b[end-1] == 0 {
				end--
			}
			out = append(out, b[start:end])
		}
		i += 3
		start = i
	}
	if start >= 0 && start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

// nalTypes 返回码流中出现的 NALU 类型。
func nalTypes(b []byte) []byte {
	var t []byte
	for _, n := range nalUnits(b) {
		if len(n) > 0 {
			t = append(t, n[0]&0x1f)
		}
	}
	return t
}

// isKeyframe 报告码流是否包含 IDR。
func isKeyframe(b []byte) bool { return slices.Contains(nalTypes(b), nalIDR) }

// spsInfo 是 SPS 中与兼容性相关的字段。
type spsInfo struct {
	Profile, Constraints, Level byte
	Width, Height               int
}

var errBadSPS = errors.New("desktop: bad SPS")

// parseSPS 解析 SPS NALU（含 NALU 头）。
func parseSPS(nal []byte) (spsInfo, error) {
	if len(nal) < 4 || nal[0]&0x1f != nalSPS {
		return spsInfo{}, errBadSPS
	}
	// 去掉防竞争字节 00 00 03。
	rbsp := make([]byte, 0, len(nal))
	zeros := 0
	for _, c := range nal[1:] {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		rbsp = append(rbsp, c)
	}
	r := bitReader{b: rbsp}
	info := spsInfo{Profile: byte(r.bits(8)), Constraints: byte(r.bits(8)), Level: byte(r.bits(8))}
	r.ue() // seq_parameter_set_id
	chroma := uint(1)
	switch info.Profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma = r.ue()
		if chroma == 3 {
			r.bits(1)
		}
		r.ue() // bit_depth_luma_minus8
		r.ue() // bit_depth_chroma_minus8
		r.bits(1)
		if r.bits(1) == 1 { // seq_scaling_matrix_present_flag
			n := 8
			if chroma == 3 {
				n = 12
			}
			for i := range n {
				if r.bits(1) == 1 {
					size := 16
					if i >= 6 {
						size = 64
					}
					last, next := 8, 8
					for range size {
						if next != 0 {
							next = (last + r.se() + 256) % 256
						}
						if next != 0 {
							last = next
						}
					}
				}
			}
		}
	}
	r.ue()          // log2_max_frame_num_minus4
	switch r.ue() { // pic_order_cnt_type
	case 0:
		r.ue()
	case 1:
		r.bits(1)
		r.se()
		r.se()
		for range r.ue() {
			r.se()
		}
	}
	r.ue()    // max_num_ref_frames
	r.bits(1) // gaps_in_frame_num_value_allowed_flag
	wMbs := int(r.ue()) + 1
	hUnits := int(r.ue()) + 1
	frameMbsOnly := int(r.bits(1))
	if frameMbsOnly == 0 {
		r.bits(1)
	}
	r.bits(1) // direct_8x8_inference_flag
	var cl, cr, ct, cb int
	if r.bits(1) == 1 {
		cl, cr, ct, cb = int(r.ue()), int(r.ue()), int(r.ue()), int(r.ue())
	}
	if r.err {
		return spsInfo{}, errBadSPS
	}
	cropX, cropY := 1, 2-frameMbsOnly
	if chroma == 1 {
		cropX, cropY = 2, 2*(2-frameMbsOnly)
	}
	info.Width = wMbs*16 - (cl+cr)*cropX
	info.Height = (2-frameMbsOnly)*hUnits*16 - (ct+cb)*cropY
	return info, nil
}

type bitReader struct {
	b   []byte
	pos int
	err bool
}

func (r *bitReader) bits(n int) uint {
	var v uint
	for range n {
		if r.pos >= len(r.b)*8 {
			r.err = true
			return 0
		}
		v = v<<1 | uint(r.b[r.pos/8]>>(7-r.pos%8)&1)
		r.pos++
	}
	return v
}

// ue 读取无符号指数哥伦布码。
func (r *bitReader) ue() uint {
	n := 0
	for r.bits(1) == 0 {
		if r.err || n > 31 {
			r.err = true
			return 0
		}
		n++
	}
	return 1<<n - 1 + r.bits(n)
}

// se 读取有符号指数哥伦布码。
func (r *bitReader) se() int {
	v := int(r.ue())
	if v%2 == 1 {
		return (v + 1) / 2
	}
	return -v / 2
}
