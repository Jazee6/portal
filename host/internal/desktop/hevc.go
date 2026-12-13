package desktop

// HEVC（H.265）NAL 类型（ITU-T H.265 表 7-1）：头两个字节里类型占第一个字节的第 1–6 位。
const (
	hevcNALIRAPFirst = 16 // BLA_W_LP
	hevcNALIRAPLast  = 21 // CRA_NUT
	hevcNALVPS       = 32
)

// hevcNALType 返回 NALU（不含起始码）的类型；太短时为 -1。
func hevcNALType(nal []byte) int {
	if len(nal) < 2 {
		return -1
	}
	return int(nal[0]>>1) & 0x3f
}

// hevcKeyframe 报告 Annex B 码流里是否有 IRAP 图像（IDR、CRA、BLA），也就是能从这里开始解码。
func hevcKeyframe(b []byte) bool {
	for _, n := range nalUnits(b) {
		if t := hevcNALType(n); t >= hevcNALIRAPFirst && t <= hevcNALIRAPLast {
			return true
		}
	}
	return false
}

// hevcHasVPS 报告 Annex B 码流里是否带了 VPS（参数集在关键帧前面）。
func hevcHasVPS(b []byte) bool {
	for _, n := range nalUnits(b) {
		if hevcNALType(n) == hevcNALVPS {
			return true
		}
	}
	return false
}
