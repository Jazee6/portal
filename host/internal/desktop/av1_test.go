package desktop

import (
	"bytes"
	"testing"
)

// 关键帧：frame OBU 的第一个字节 show_existing_frame = 0、frame_type = 0；帧间：frame_type = 1。
var (
	av1SeqOBU   = []byte{0x0a, 0x03, 0x00, 0x00, 0x00}
	av1TD       = []byte{0x12, 0x00}
	av1KeyFrame = []byte{0x32, 0x02, 0x10, 0xaa}
	av1Inter    = []byte{0x32, 0x02, 0x30, 0xaa}
)

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func TestAV1Keyframe(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{"关键帧", cat(av1TD, av1SeqOBU, av1KeyFrame), true},
		{"没有 sequence header 的关键帧", cat(av1TD, av1KeyFrame), true},
		{"帧间", cat(av1TD, av1Inter), false},
		{"show_existing_frame", cat(av1TD, []byte{0x32, 0x01, 0x80}), false},
		{"只有 frame header", cat(av1TD, []byte{0x1a, 0x01, 0x00}), true},
		{"空", nil, false},
		{"截断", []byte{0x32, 0x05, 0x10}, false},
	} {
		if got := av1Keyframe(tc.data); got != tc.want {
			t.Errorf("%s：得到 %v，应为 %v", tc.name, got, tc.want)
		}
	}
	if !av1HasOBU(cat(av1TD, av1SeqOBU, av1KeyFrame), obuSequenceHeader) || av1HasOBU(cat(av1TD, av1KeyFrame), obuSequenceHeader) {
		t.Error("av1HasOBU 判断错误")
	}
}

func TestAV1SequenceHeader(t *testing.T) {
	for _, tc := range []struct {
		name string
		blob []byte
	}{
		{"带 obu_size 的 OBU", av1SeqOBU},
		{"没有 obu_size 的 OBU", []byte{0x08, 0x00, 0x00, 0x00}},
		{"av1C 记录", cat([]byte{0x81, 0x00, 0x0c, 0x00}, av1SeqOBU)},
		{"前面有 temporal delimiter", cat(av1TD, av1SeqOBU)},
	} {
		if got := av1SequenceHeader(tc.blob); !bytes.Equal(got, av1SeqOBU) {
			t.Errorf("%s：得到 % x，应为 % x", tc.name, got, av1SeqOBU)
		}
	}
	if got := av1SequenceHeader(av1KeyFrame); got != nil {
		t.Errorf("没有 sequence header 时应返回 nil，得到 % x", got)
	}
	// 长度超过 127 字节时 obu_size 占两个字节。
	long := append([]byte{0x08}, make([]byte, 200)...)
	got := av1SequenceHeader(long)
	if len(got) != 1+2+200 || got[0] != 0x0a || got[1] != 0xc8 || got[2] != 0x01 {
		t.Errorf("长序列头：% x", got[:3])
	}
}
