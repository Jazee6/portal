package audio

import (
	"math"
	"testing"
)

// 5.1（FL FR FC LFE BL BR）下混：中置按 0.707 分到两边，LFE 不要，后置各自进左右。
func TestConverterDownmix(t *testing.T) {
	c := newConverter(6, spkFrontLeft|spkFrontRight|spkFrontCenter|spkLowFreq|spkBackLeft|spkBackRight, SampleRate)
	out := c.run(nil, []float32{0.1, 0.2, 0.4, 1, 0.3, 0}, 1)
	k := float32(math.Sqrt2 / 2)
	if len(out) != 2 || !near(out[0], 0.1+0.4*k+0.3*k) || !near(out[1], 0.2+0.4*k) {
		t.Fatalf("下混结果 %v", out)
	}
	mono := newConverter(1, 0, SampleRate).run(nil, []float32{0.5}, 1)
	if mono[0] != 0.5 || mono[1] != 0.5 {
		t.Fatalf("单声道应复制到两边：%v", mono)
	}
	if s := newConverter(2, 0, SampleRate).run(nil, nil, 3); len(s) != 6 || s[0] != 0 {
		t.Fatalf("静音：%v", s)
	}
}

// 44.1 kHz → 48 kHz：输出样本数按比例增加（分块送入也一样），正弦的频率不变。
func TestConverterResample(t *testing.T) {
	const in = 44100
	c := newConverter(2, 0, in)
	var out []float32
	src := make([]float32, in*2)
	for i := range in {
		v := float32(math.Sin(2 * math.Pi * 1000 * float64(i) / in))
		src[2*i], src[2*i+1] = v, v
	}
	for off := 0; off < in; off += 441 {
		out = c.run(out, src[off*2:(off+441)*2], 441)
	}
	n := len(out) / 2
	if n < SampleRate-2 || n > SampleRate+2 {
		t.Fatalf("1 秒输出 %d 个样本", n)
	}
	// 数过零点：1 kHz 一秒约 2000 次。
	zero := 0
	for i := 1; i < n; i++ {
		if (out[2*(i-1)] < 0) != (out[2*i] < 0) {
			zero++
		}
	}
	if zero < 1990 || zero > 2010 {
		t.Fatalf("过零 %d 次", zero)
	}
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-5 }
