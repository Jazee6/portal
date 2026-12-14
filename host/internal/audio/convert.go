package audio

import "math"

// converter 把设备的混音格式（float32，任意声道与采样率）转成 48 kHz 立体声：先下混，再线性插值重采样。
type converter struct {
	channels int
	// left、right 是每个声道下混到左右的系数。
	left, right []float32
	// step 是每个输出样本前进的输入样本数；pos 是下一个输出样本在输入中的位置（相对 prev）。
	step float64
	pos  float64
	prev [2]float32
	mix  []float32
}

// 扬声器位置（WAVEFORMATEXTENSIBLE.dwChannelMask）。
const (
	spkFrontLeft   = 0x1
	spkFrontRight  = 0x2
	spkFrontCenter = 0x4
	spkLowFreq     = 0x8
	spkBackLeft    = 0x10
	spkBackRight   = 0x20
	spkSideLeft    = 0x200
	spkSideRight   = 0x400
)

func newConverter(channels int, mask uint32, rate int) *converter {
	c := &converter{channels: channels, left: make([]float32, channels), right: make([]float32, channels), step: float64(rate) / SampleRate}
	if channels == 1 {
		c.left[0], c.right[0] = 1, 1
		return c
	}
	if mask == 0 {
		// 没有声道掩码：只取前两个声道。
		c.left[0], c.right[1] = 1, 1
		return c
	}
	const k = float32(math.Sqrt2 / 2)
	i := 0
	for bit := uint32(1); bit != 0 && i < channels; bit <<= 1 {
		if mask&bit == 0 {
			continue
		}
		switch bit {
		case spkFrontLeft:
			c.left[i] = 1
		case spkFrontRight:
			c.right[i] = 1
		case spkFrontCenter:
			c.left[i], c.right[i] = k, k
		case spkBackLeft, spkSideLeft:
			c.left[i] = k
		case spkBackRight, spkSideRight:
			c.right[i] = k
		case spkLowFreq:
		}
		i++
	}
	return c
}

// run 把 frames 帧输入（src 为 nil 表示静音）转换后追加到 dst。
func (c *converter) run(dst, src []float32, frames int) []float32 {
	if cap(c.mix) < frames*2 {
		c.mix = make([]float32, frames*2)
	}
	mix := c.mix[:frames*2]
	if src == nil {
		clear(mix)
	} else {
		for f := range frames {
			var l, r float32
			for ch := range c.channels {
				v := src[f*c.channels+ch]
				l += v * c.left[ch]
				r += v * c.right[ch]
			}
			mix[2*f], mix[2*f+1] = l, r
		}
	}
	if c.step == 1 {
		return append(dst, mix...)
	}
	// 输入位置 -1 是上一块的最后一个样本（prev），0..frames-1 是这一块。
	at := func(i int) (float32, float32) {
		if i < 0 {
			return c.prev[0], c.prev[1]
		}
		return mix[2*i], mix[2*i+1]
	}
	for c.pos < float64(frames-1) {
		i := int(math.Floor(c.pos))
		t := float32(c.pos - float64(i))
		l0, r0 := at(i)
		l1, r1 := at(i + 1)
		dst = append(dst, l0+(l1-l0)*t, r0+(r1-r0)*t)
		c.pos += c.step
	}
	c.pos -= float64(frames)
	if frames > 0 {
		c.prev = [2]float32{mix[2*(frames-1)], mix[2*(frames-1)+1]}
	}
	return dst
}
