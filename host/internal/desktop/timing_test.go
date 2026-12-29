package desktop

import (
	"testing"
	"time"
)

func TestDurRingPercentiles(t *testing.T) {
	var r durRing
	if p := r.percentiles(); p.N != 0 {
		t.Fatal(p)
	}
	for i := 1; i <= 100; i++ {
		r.add(time.Duration(i) * time.Millisecond)
	}
	p := r.percentiles()
	if p.N != 100 || p.P50 != 51*time.Millisecond || p.P95 != 96*time.Millisecond {
		t.Fatalf("%+v", p)
	}
	// 超出窗口后只保留最近的 timingWindow 个。
	for range timingWindow {
		r.add(time.Second)
	}
	if p := r.percentiles(); p.N != timingWindow || p.P50 != time.Second {
		t.Fatalf("%+v", p)
	}
}

func TestHubTiming(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if _, ok := h.Timing(w); ok {
		t.Fatal("没有观看时不应有数据")
	}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "收到关键帧", func() bool { return w.count() > 0 })
	base := time.Now().Add(-time.Second)
	src.last.Load().out(Sample{Data: []byte{1}, Keyframe: true,
		Captured: base, Submitted: base.Add(3 * time.Millisecond), Encoded: base.Add(8 * time.Millisecond)})
	flush(t, h)
	tm, ok := h.Timing(w)
	if !ok || tm.Queue.N != 1 || tm.Queue.P50 != 3*time.Millisecond || tm.Encode.P50 != 5*time.Millisecond || tm.Send.N != 2 || tm.Send.P95 < time.Second-8*time.Millisecond {
		t.Fatalf("%+v %v", tm, ok)
	}
	w.mu.Lock()
	at := w.at
	w.mu.Unlock()
	if !at.Equal(base) {
		t.Fatalf("写进视频轨的采集时刻 %v，应为 %v", at, base)
	}
}
