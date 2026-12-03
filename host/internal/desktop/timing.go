package desktop

import (
	"slices"
	"time"
)

// 延迟测量：Host 内各段耗时，按最近 timingWindow 帧统计。

const timingWindow = 120

// durRing 是最近若干个耗时。
type durRing struct {
	buf [timingWindow]time.Duration
	n   int // 已有的个数（不超过 timingWindow）
	i   int // 下一个写入位置
}

func (r *durRing) add(d time.Duration) {
	r.buf[r.i] = d
	r.i = (r.i + 1) % timingWindow
	r.n = min(r.n+1, timingWindow)
}

// Percentiles 是一段耗时的中位数与 95 分位。N 为样本数，为 0 时没有数据。
type Percentiles struct {
	P50, P95 time.Duration
	N        int
}

func (r *durRing) percentiles() Percentiles {
	if r.n == 0 {
		return Percentiles{}
	}
	s := slices.Clone(r.buf[:r.n])
	slices.Sort(s)
	at := func(q float64) time.Duration { return s[min(int(q*float64(len(s))), len(s)-1)] }
	return Percentiles{P50: at(0.5), P95: at(0.95), N: len(s)}
}

// Timing 是一个观看者所看显示器的 Host 内各段耗时。
type Timing struct {
	// Queue：采集到交给编码器（等帧率间隔、颜色转换）。
	Queue Percentiles
	// Encode：交给编码器到编码器输出。
	Encode Percentiles
	// Send：编码器输出到写进这个观看者的 RTP 层（打包、加密、交给 ICE）。
	Send Percentiles
}

// frame 记下一帧的各段耗时；缺少时刻的段跳过。
func (t *streamTiming) frame(smp Sample) {
	if !smp.Captured.IsZero() && !smp.Submitted.IsZero() {
		t.queue.add(smp.Submitted.Sub(smp.Captured))
	}
	if !smp.Submitted.IsZero() && !smp.Encoded.IsZero() {
		t.encode.add(smp.Encoded.Sub(smp.Submitted))
	}
}

// streamTiming 是一路采集的耗时统计。
type streamTiming struct {
	queue, encode durRing
}
