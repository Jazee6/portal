package desktop

import (
	"errors"
	"math"
	"slices"
)

// Quality 是画质档位，所有显示器共用。零值是默认的自动。
// 档位给出分辨率和码率上限，实际码率和帧率跟随 Driver 的带宽估计（见 rate.go）。
type Quality int

const (
	// QualityAuto 按带宽估计在清晰与流畅的分辨率之间切换。
	QualityAuto Quality = iota
	// QualityClear 缩放到 2560×1600 以内，8 Mbps。
	QualityClear
	// QualityNative 不缩放（超出 H.264 Level 5.2 的帧大小时才缩小），码率按像素数从 8 Mbps 增加，最高 20 Mbps。
	QualityNative
	// QualitySmooth 缩放到 1920×1080 以内，4 Mbps，弱网更稳。
	QualitySmooth
)

const (
	// maxFPS 是标准的帧率上限，两个平台共用。
	maxFPS = 60
	// highFPS 是高帧率上限（低延迟模式）；h264MBRate 是 H.264 Level 5.2 的宏块速率上限（每秒宏块数）。
	highFPS    = 120
	h264MBRate = 2_073_600
	// H.264 Level 5.1 / 5.2 的帧大小上限（宏块数）与宽度上限。
	h264MaxMBs   = 36864
	h264MaxWidth = 4096
)

const (
	clearBitRate  = 8_000_000
	smoothBitRate = 4_000_000
	nativeMaxRate = 20_000_000
	// highNativeMax 是码率上限翻倍（StreamSettings.HighBitRate）时原生档的上限。
	highNativeMax = 50_000_000
)

// StartBitRate 和 MaxBitRate 是带宽估计的初始值与上限；上限取所有设置里最高的档位码率，按档位截断在 Hub 里做。
const (
	StartBitRate = clearBitRate
	MaxBitRate   = highNativeMax
)

// encodeSize 返回物理像素 w×h 在画质 q 下的编码尺寸（偶数，保持宽高比）与码率上限。自动档按清晰处理。
// double：码率上限翻倍（清晰 16 Mbps、流畅 8 Mbps，原生从 16 Mbps 按像素数增加、最高 50 Mbps），尺寸不变。
func encodeSize(q Quality, double bool, w, h int) (ow, oh, bitRate int) {
	ow, oh, bitRate = baseEncodeSize(q, w, h)
	if !double || bitRate == 0 {
		return ow, oh, bitRate
	}
	if q == QualityNative {
		rate := float64(2*clearBitRate) * float64(ow*oh) / (2560 * 1600)
		return ow, oh, int(min(max(rate, 2*clearBitRate), highNativeMax))
	}
	return ow, oh, 2 * bitRate
}

func baseEncodeSize(q Quality, w, h int) (ow, oh, bitRate int) {
	if w <= 0 || h <= 0 {
		return 0, 0, 0
	}
	fw, fh := float64(w), float64(h)
	switch q {
	case QualityNative:
		s := min(1, h264MaxWidth/fw, math.Sqrt(h264MaxMBs*256/(fw*fh)))
		for {
			ow, oh = int(fw*s)&^1, int(fh*s)&^1
			if (ow+15)/16*((oh+15)/16) <= h264MaxMBs {
				break
			}
			s *= 0.99
		}
		rate := float64(clearBitRate) * float64(ow*oh) / (2560 * 1600)
		return ow, oh, int(min(max(rate, clearBitRate), nativeMaxRate))
	case QualitySmooth:
		s := min(1, 1920/fw, 1080/fh)
		return int(fw*s) &^ 1, int(fh*s) &^ 1, smoothBitRate
	default:
		s := min(1, 2560/fw, 1600/fh)
		return int(fw*s) &^ 1, int(fh*s) &^ 1, clearBitRate
	}
}

// EncodeBuffer 是编码器码率控制的缓冲（VBV）。零值是编码器的默认值。
type EncodeBuffer int

const (
	BufferDefault EncodeBuffer = iota
	// BufferOneFrame：约一帧（码率 / 当前帧率），低延迟模式；这时不做静止补清（见 newRefiner）。
	BufferOneFrame
	// BufferHalfSecond：约 0.5 秒（码率 / 2），高画质模式。
	BufferHalfSecond
)

// StreamSettings 是编码侧单项（界面上的“模式”是它们的预设），所有显示器共用。零值是均衡模式。
type StreamSettings struct {
	// HighFrameRate：帧率上限按编码尺寸最高到 120（见 fpsCap）。
	HighFrameRate bool
	// Buffer 是编码器码率控制的缓冲。
	Buffer EncodeBuffer
	// HighBitRate：档位的码率上限翻倍（见 encodeSize）。
	HighBitRate bool
	// KeepResolution：带宽不足时不降分辨率（自动档停在清晰），帧率最低降到 5（见 frameRate）。
	KeepResolution bool
	// Chroma444：给走接收路径 B 的观看者编色度辅助码流（见 auxstream.go、Hub.SetAux）。HDR 生效时不编。
	Chroma444 bool
	// HDR（自动）：显示器开着 HDR、所有观看者都能接收时改用 HEVC Main10（见 Hub.wantCodec）。
	HDR bool
}

// fpsCap 返回编码尺寸 w×h 的帧率上限：high 为假时是 maxFPS；为真时按 H.264 Level 5.2 的宏块速率算，
// 够 highFPS 时为 highFPS（2560×1600 及以下），否则仍为 maxFPS（如 4K）。
func fpsCap(high bool, w, h int) int {
	if !high || w <= 0 || h <= 0 {
		return maxFPS
	}
	if mbs := (w + 15) / 16 * ((h + 15) / 16); h264MBRate/mbs >= highFPS {
		return highFPS
	}
	return maxFPS
}

// refreshCap 把帧率上限截到显示器的刷新率 hz（59.94 之类四舍五入；取不到时 hz ≤ 0，不截）：
// 采集不会超过刷新率，编码器的帧率、GOP 与“约一帧”的缓冲都应按实际能出的帧率算。
func refreshCap(limit int, hz float64) int {
	if hz <= 0 {
		return limit
	}
	return max(min(limit, int(math.Round(hz))), 1)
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

// 填充数据 NALU 的类型：H.264 的 filler data（12）与 H.265 的 FD_NUT（38）。
const (
	nalFiller     = 12
	hevcNALFiller = 38
)

// dropFiller 去掉 Annex B 码流里的填充数据 NALU。AMD 等编码器在 CBR 下用它补足码率，画面变化少时能占到码流的大半；
// Pion 打包时本来就丢掉它（不上线），留着会让统计的发送码率（rateState.sent）虚高、误判画面没有静止，
// 补清按输出字节估算的欠债也还不完（见 Windows 的 capture.setup）。
// 没有填充时原样返回 b；有时返回新的切片（剩下的 NALU 都换成 4 字节起始码）。AV1 不处理。
func dropFiller(codec Codec, b []byte) []byte {
	filler := func(n []byte) bool {
		switch codec {
		case CodecH264:
			return len(n) > 0 && n[0]&0x1f == nalFiller
		case CodecHEVC, CodecHEVC10:
			return hevcNALType(n) == hevcNALFiller
		}
		return false
	}
	if codec != CodecH264 && !codec.hevc() {
		return b
	}
	nals := nalUnits(b)
	if !slices.ContainsFunc(nals, filler) {
		return b
	}
	out := make([]byte, 0, len(b))
	for _, n := range nals {
		if !filler(n) {
			out = append(out, 0, 0, 0, 1)
			out = append(out, n...)
		}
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
			if r.se(); r.err {
				return spsInfo{}, errBadSPS
			}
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
	switch chroma {
	case 1:
		cropX, cropY = 2, 2*(2-frameMbsOnly)
	case 2:
		cropX = 2
	}
	info.Width = wMbs*16 - (cl+cr)*cropX
	info.Height = (2-frameMbsOnly)*hUnits*16 - (ct+cb)*cropY
	if info.Width <= 0 || info.Height <= 0 {
		return spsInfo{}, errBadSPS
	}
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
