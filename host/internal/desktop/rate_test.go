package desktop

import (
	"testing"
	"time"
)

func streamRate(s *flakyStream) (int, int) { return int(s.rate.Load()), int(s.fps.Load()) }

// sending 假装最近实际发送的码率是 bps（见 rateState.follow）。
func (h *Hub) sending(id string, bps int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.streams[id]
	st.rate.sentRate, st.rate.sentSince = bps, time.Now()
}

// 码率只跟随 lead 的估计；没有 lead 或 lead 不在看时用档位码率。
func TestHubRateFollowsLead(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	h.SetQuality(QualityClear)
	a, b := &countWriter{}, &countWriter{}
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	if err := h.Attach("1", b); err != nil {
		t.Fatal(err)
	}
	eventually(t, "按档位码率打开", func() bool {
		s := src.last.Load()
		if s == nil {
			return false
		}
		r, fps := streamRate(s)
		return r == clearBitRate && fps == maxFPS
	})
	s := src.last.Load()

	h.SetEstimate(b, 1_000_000)
	if r, _ := streamRate(s); r != clearBitRate {
		t.Fatalf("不是 lead 的估计也生效了：%d", r)
	}
	h.SetLead(a)
	h.SetEstimate(a, 2_000_000)
	if r, fps := streamRate(s); r != 1_800_000 || fps != 30 {
		t.Fatalf("码率 %d、帧率 %d，期望 1800000、30", r, fps)
	}
	h.sending("1", clearBitRate)
	h.SetEstimate(a, 50_000_000)
	if r, fps := streamRate(s); r != clearBitRate || fps != maxFPS {
		t.Fatalf("没有截到档位上限：%d、%d", r, fps)
	}
	h.sending("1", clearBitRate)
	h.SetEstimate(a, 100_000)
	if r, fps := streamRate(s); r != minBitRate || fps != 15 {
		t.Fatalf("没有用码率下限：%d、%d", r, fps)
	}
	// lead 换成 b：用 b 之前记下的估计。
	h.SetLead(b)
	if r, _ := streamRate(s); r != 900_000 {
		t.Fatalf("换 lead 后码率 %d，期望 900000", r)
	}
	h.Detach("1", b)
	if r, _ := streamRate(s); r != clearBitRate {
		t.Fatalf("lead 离开后码率 %d，期望回到档位码率", r)
	}
}

// 画面静止（实际发送远低于当前码率）时不跟着估计往下降；跑起流量后再降。
func TestHubRateHoldWhileIdle(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	h.SetQuality(QualityClear)
	a := &countWriter{}
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	h.SetLead(a)
	eventually(t, "打开", func() bool { s := src.last.Load(); return s != nil && s.rate.Load() > 0 })
	s := src.last.Load()
	h.SetEstimate(a, 10_000_000)
	h.SetEstimate(a, 1_000_000)
	if r, _ := streamRate(s); r != clearBitRate {
		t.Fatalf("静止时码率被压到 %d", r)
	}
	h.sending("1", 6_000_000)
	h.SetEstimate(a, 2_000_000)
	if r, _ := streamRate(s); r != 1_800_000 {
		t.Fatalf("有流量时码率 %d，期望 1800000", r)
	}

	// 静止时估计往上涨也不跟：没有流量证明带宽够。
	h.sending("1", 100_000)
	h.SetEstimate(a, 20_000_000)
	if r, _ := streamRate(s); r != 1_800_000 {
		t.Fatalf("静止时码率涨到 %d", r)
	}
	// 有流量时最多涨到实际发送的 1.5 倍。
	h.sending("1", 1_800_000)
	h.SetEstimate(a, 20_000_001)
	if r, _ := streamRate(s); r != 2_700_000 {
		t.Fatalf("码率 %d，期望 2700000", r)
	}
}

// 自动档：估计持续偏低时降到流畅的分辨率，持续够用时升回清晰；刚升回又降下来时，下次升回等更久。
func TestHubAutoResolution(t *testing.T) {
	oldDown, oldUp, oldMax := autoDownAfter, autoUpAfter, autoUpMax
	autoDownAfter, autoUpAfter, autoUpMax = 30*time.Millisecond, 60*time.Millisecond, time.Second
	t.Cleanup(func() { autoDownAfter, autoUpAfter, autoUpMax = oldDown, oldUp, oldMax })

	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	a := &countWriter{}
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	h.SetLead(a)
	eventually(t, "按清晰打开", func() bool { s := src.last.Load(); return s != nil && s.quality == QualityClear })
	first := src.last.Load()

	h.SetEstimate(a, 2_000_000)
	eventually(t, "降到流畅", func() bool {
		s := src.last.Load()
		r, _ := streamRate(s)
		return s != first && s.quality == QualitySmooth && r == 1_800_000
	})
	if !first.closed.Load() {
		t.Fatal("旧的采集没有关闭")
	}
	low := src.last.Load()
	h.sending("1", smoothBitRate)
	h.SetEstimate(a, 10_000_000)
	// 上涨不超过实际发送（4 Mbps）的 1.5 倍。
	eventually(t, "升回清晰", func() bool {
		s := src.last.Load()
		r, _ := streamRate(s)
		return s != low && s.quality == QualityClear && r == 6_000_000
	})
	h.sending("1", clearBitRate)
	h.SetEstimate(a, 2_000_000)
	eventually(t, "又降到流畅", func() bool { return src.last.Load().quality == QualitySmooth })
	h.mu.Lock()
	wait := h.testStreamLocked("1").rate.upWait
	h.mu.Unlock()
	if wait != 2*autoUpAfter {
		t.Fatalf("升回等待 %v，期望 %v", wait, 2*autoUpAfter)
	}

	// 手动选档后不再自动切换。
	h.SetQuality(QualityClear)
	eventually(t, "按清晰打开", func() bool { return src.last.Load().quality == QualityClear })
	fixed := src.last.Load()
	h.sending("1", clearBitRate)
	h.SetEstimate(a, 1_000_000)
	time.Sleep(100 * time.Millisecond)
	if src.last.Load() != fixed {
		t.Fatal("手动档位下切换了分辨率")
	}
}

// 拥塞降码率后画面一直静止：GCC 的估计最多涨到实际发送的 1.5 倍，测不出带宽已经恢复。
// 静止超过 probeAfter 后假定已恢复，码率回到档位上限、自动档升回清晰；带宽其实不够时，GCC 一降估计就跟着降。
func TestHubRateRecoversAfterIdle(t *testing.T) {
	oldDown, oldUp, oldMax, oldProbe := autoDownAfter, autoUpAfter, autoUpMax, probeAfter
	autoDownAfter, autoUpAfter, autoUpMax, probeAfter = 30*time.Millisecond, 60*time.Millisecond, time.Second, 50*time.Millisecond
	t.Cleanup(func() { autoDownAfter, autoUpAfter, autoUpMax, probeAfter = oldDown, oldUp, oldMax, oldProbe })

	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	a := &countWriter{}
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	h.SetLead(a)
	eventually(t, "按清晰打开", func() bool { s := src.last.Load(); return s != nil && s.quality == QualityClear })
	h.sending("1", clearBitRate)
	h.SetEstimate(a, 2_000_000)
	eventually(t, "降到流畅", func() bool { return src.last.Load().quality == QualitySmooth })

	// 解除限速后画面静止：实际发送很少，估计也只有一点点，之后不再有新的估计。
	h.sending("1", 100_000)
	h.SetEstimate(a, 150_000)
	eventually(t, "升回清晰、码率回到上限", func() bool {
		s := src.last.Load()
		r, _ := streamRate(s)
		return s.quality == QualityClear && r == clearBitRate
	})

	// 带宽其实仍然不够：动起来后估计先涨（仍低于码率，不跟），GCC 检测到拥塞降估计时再降。
	s := src.last.Load()
	h.sending("1", clearBitRate)
	h.SetEstimate(a, 3_000_000)
	if r, _ := streamRate(s); r != clearBitRate {
		t.Fatalf("估计还在上涨时码率被压到 %d", r)
	}
	h.SetEstimate(a, 1_700_000)
	if r, _ := streamRate(s); r != 1_530_000 {
		t.Fatalf("GCC 降估计后码率 %d，期望 1530000", r)
	}
	eventually(t, "又降到流畅", func() bool { return src.last.Load().quality == QualitySmooth })
}

func (h *Hub) testStreamLocked(id string) *stream { return h.streams[id] }
