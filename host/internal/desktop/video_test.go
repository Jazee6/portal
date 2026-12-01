package desktop

import (
	"encoding/hex"
	"slices"
	"testing"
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
}

func TestOutputSize(t *testing.T) {
	for _, c := range []struct{ w, h, ow, oh int }{
		{1920, 1080, 1920, 1080}, {3024, 1964, 2462, 1600}, {5120, 2880, 2560, 1440}, {1366, 768, 1366, 768},
	} {
		if w, h := outputSize(c.w, c.h); w != c.ow || h != c.oh {
			t.Errorf("outputSize(%d,%d) = %d,%d, want %d,%d", c.w, c.h, w, h, c.ow, c.oh)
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
