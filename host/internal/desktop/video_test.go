package desktop

import (
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNalUnits(t *testing.T) {
	b := []byte{0, 0, 0, 1, 0x67, 1, 2, 0, 0, 1, 0x68, 3, 0, 0, 0, 1, 0x65, 4, 5}
	got := nalUnits(b)
	if len(got) != 3 || !slices.Equal(got[0], []byte{0x67, 1, 2}) || !slices.Equal(got[1], []byte{0x68, 3}) || !slices.Equal(got[2], []byte{0x65, 4, 5}) {
		t.Fatalf("nalUnits = %x", got)
	}
	if !slices.Equal(nalTypes(b), []byte{nalSPS, nalPPS, nalIDR}) || !isKeyframe(b) {
		t.Fatalf("nalTypes = %v", nalTypes(b))
	}
	if isKeyframe([]byte{0, 0, 1, 0x41, 9}) {
		t.Fatal("P 帧被当作关键帧")
	}
}

func TestParseSPS(t *testing.T) {
	// 由 ffmpeg（libx264）生成。
	cases := []struct {
		hex  string
		want spsInfo
	}{
		{"6742c028d900780227e5c044000003000400000300083c60c920", spsInfo{Profile: 66, Constraints: 0xc0, Level: 40, Width: 1920, Height: 1080}},
		{"67640032acd9402800b5b011000003000100000300020f183196", spsInfo{Profile: 100, Constraints: 0, Level: 50, Width: 2560, Height: 1440}},
	}
	for _, c := range cases {
		b, _ := hex.DecodeString(c.hex)
		got, err := parseSPS(b)
		if err != nil || got != c.want {
			t.Errorf("parseSPS(%s) = %+v, %v; want %+v", c.hex, got, err, c.want)
		}
	}
	if _, err := parseSPS([]byte{0x67, 0x42}); err == nil {
		t.Error("截断的 SPS 应当报错")
	}
	// pic_order_cnt_type 1，循环次数声明为 2^32-2，后面没有数据：不能空转。
	bits := "1" + "1" + "010" + "0" + "1" + "1" + strings.Repeat("0", 31) + "1" + strings.Repeat("1", 31)
	b := []byte{0x67, 66, 0, 40}
	for len(bits)%8 != 0 {
		bits += "1"
	}
	for i := 0; i < len(bits); i += 8 {
		v, _ := strconv.ParseUint(bits[i:i+8], 2, 8)
		b = append(b, byte(v))
	}
	start := time.Now()
	if _, err := parseSPS(b); err == nil || time.Since(start) > time.Second {
		t.Errorf("畸形 SPS：%v，用时 %v", err, time.Since(start))
	}
}

func TestEncodeSize(t *testing.T) {
	for _, c := range []struct {
		q            Quality
		double       bool
		w, h, ow, oh int
		rate         int
	}{
		{QualityClear, false, 1920, 1080, 1920, 1080, 8_000_000},
		{QualityClear, false, 3024, 1964, 2462, 1600, 8_000_000},
		{QualityClear, false, 5120, 2880, 2560, 1440, 8_000_000},
		{QualityClear, false, 1366, 768, 1366, 768, 8_000_000},
		{QualitySmooth, false, 3840, 2160, 1920, 1080, 4_000_000},
		{QualitySmooth, false, 2560, 1600, 1728, 1080, 4_000_000},
		{QualityNative, false, 1920, 1080, 1920, 1080, 8_000_000},
		{QualityNative, false, 3840, 2160, 3840, 2160, 16_200_000},
		{QualityNative, false, 5120, 2880, 4096, 2304, 18_432_000},
		{QualityNative, false, 6016, 3384, 4096, 2304, 18_432_000},
		// 码率上限翻倍：尺寸不变；原生从 16 Mbps 按像素数增加，最高 50 Mbps。
		{QualityClear, true, 3024, 1964, 2462, 1600, 16_000_000},
		{QualitySmooth, true, 3840, 2160, 1920, 1080, 8_000_000},
		{QualityNative, true, 1920, 1080, 1920, 1080, 16_000_000},
		{QualityNative, true, 3840, 2160, 3840, 2160, 32_400_000},
		{QualityNative, true, 5120, 2880, 4096, 2304, 36_864_000},
	} {
		w, h, rate := encodeSize(c.q, c.double, c.w, c.h)
		if w != c.ow || h != c.oh || rate != c.rate {
			t.Errorf("encodeSize(%d, %v, %d,%d) = %d,%d,%d; want %d,%d,%d", c.q, c.double, c.w, c.h, w, h, rate, c.ow, c.oh, c.rate)
		}
		if (w+15)/16*((h+15)/16) > h264MaxMBs || w > h264MaxWidth {
			t.Errorf("encodeSize(%d, %d,%d) 超出 H.264 帧大小上限", c.q, c.w, c.h)
		}
	}
}

func TestClamp01(t *testing.T) {
	nan := 0.0
	nan /= nan
	for _, c := range [][2]float64{{-1, 0}, {0.25, 0.25}, {2, 1}, {nan, 0}} {
		if got := clamp01(c[0]); got != c[1] {
			t.Errorf("clamp01(%v) = %v", c[0], got)
		}
	}
}

// 填充数据 NALU 被去掉，其余 NALU 原样保留；没有填充时返回原切片。
func TestDropFiller(t *testing.T) {
	sc := []byte{0, 0, 0, 1}
	join := func(nals ...[]byte) []byte {
		var b []byte
		for _, n := range nals {
			b = append(append(b, sc...), n...)
		}
		return b
	}
	aud, slice, filler := []byte{0x09, 0xf0}, []byte{0x41, 0x9a, 0x02}, []byte{0x0c, 0xff, 0xff, 0xff, 0x80}
	in := join(aud, slice, filler, filler)
	if got, want := dropFiller(CodecH264, in), join(aud, slice); !slices.Equal(got, want) {
		t.Fatalf("H.264：% x，期望 % x", got, want)
	}
	plain := join(aud, slice)
	if got := dropFiller(CodecH264, plain); &got[0] != &plain[0] {
		t.Fatal("没有填充时应返回原切片")
	}
	hevcSlice, hevcFiller := []byte{0x02, 0x01, 0xd0}, []byte{0x4c, 0x01, 0xff, 0x80} // TRAIL_R、FD_NUT（38）
	if got, want := dropFiller(CodecHEVC10, join(hevcSlice, hevcFiller)), join(hevcSlice); !slices.Equal(got, want) {
		t.Fatalf("H.265：% x，期望 % x", got, want)
	}
	if got := dropFiller(CodecAV1, in); !slices.Equal(got, in) {
		t.Fatal("AV1 不应改动")
	}
}
