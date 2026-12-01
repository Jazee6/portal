package desktop

// AV1 码流（低开销格式，见 AV1 规范 5.3）的最少解析：Windows 的 AV1 MFT 输出要用来判断关键帧、补 sequence header。

// AV1 OBU 类型。
const (
	obuSequenceHeader    = 1
	obuTemporalDelimiter = 2
	obuFrameHeader       = 3
	obuFrame             = 6
)

// av1OBU 是一个 OBU：header 为 OBU 头（含扩展字节，不含 obu_size），payload 为负载。
type av1OBU struct {
	typ     byte
	header  []byte
	payload []byte
}

// av1OBUs 拆分 OBU 序列。没有 obu_size 的 OBU 取到末尾。格式错误时返回已解析的部分与 false。
func av1OBUs(b []byte) ([]av1OBU, bool) {
	var out []av1OBU
	for len(b) > 0 {
		h := b[0]
		if h&0x80 != 0 { // obu_forbidden_bit
			return out, false
		}
		n := 1
		if h&0x04 != 0 { // obu_extension_flag
			n = 2
		}
		if len(b) < n {
			return out, false
		}
		o := av1OBU{typ: h >> 3 & 0x0f, header: b[:n]}
		b = b[n:]
		size := len(b)
		if h&0x02 != 0 { // obu_has_size_field
			v, m, ok := leb128(b)
			if !ok || v > uint64(len(b)-m) {
				return out, false
			}
			b = b[m:]
			size = int(v)
		}
		o.payload, b = b[:size], b[size:]
		out = append(out, o)
	}
	return out, true
}

// leb128 读取无符号 LEB128（最多 8 字节），返回值与所占字节数。
func leb128(b []byte) (uint64, int, bool) {
	var v uint64
	for i := 0; i < 8 && i < len(b); i++ {
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i]&0x80 == 0 {
			return v, i + 1, true
		}
	}
	return 0, 0, false
}

func appendLEB128(b []byte, v uint64) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

// av1HasOBU 报告码流中是否有某种 OBU。
func av1HasOBU(b []byte, typ byte) bool {
	obus, _ := av1OBUs(b)
	for _, o := range obus {
		if o.typ == typ {
			return true
		}
	}
	return false
}

// av1Keyframe 报告时间单元的第一个帧头是否为关键帧：show_existing_frame = 0 且 frame_type = KEY_FRAME。
// 假定 reduced_still_picture_header = 0（屏幕内容编码不会用静态图片模式）。
func av1Keyframe(b []byte) bool {
	obus, _ := av1OBUs(b)
	for _, o := range obus {
		if o.typ == obuFrame || o.typ == obuFrameHeader {
			return len(o.payload) > 0 && o.payload[0]&0x80 == 0 && o.payload[0]>>5&0x03 == 0
		}
	}
	return false
}

// av1SequenceHeader 从编码器给出的序列头（MF_MT_MPEG_SEQUENCE_HEADER）中取出 sequence header OBU，改写成带 obu_size 的形式，
// 这样可以直接拼在帧的前面。序列头可能是 av1C 记录（首字节 0x81，configOBUs 从第 4 字节开始），也可能直接是 OBU。找不到时返回 nil。
func av1SequenceHeader(blob []byte) []byte {
	if len(blob) >= 4 && blob[0] == 0x81 {
		blob = blob[4:]
	}
	obus, _ := av1OBUs(blob)
	for _, o := range obus {
		if o.typ != obuSequenceHeader {
			continue
		}
		out := append([]byte{o.header[0] | 0x02}, o.header[1:]...)
		out = appendLEB128(out, uint64(len(o.payload)))
		return append(out, o.payload...)
	}
	return nil
}
