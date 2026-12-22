package desktop

import (
	"cmp"
	"slices"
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

// moving 假装画面在动、最近实际发送的码率是 bps（见 rateState.moving）。
func (h *Hub) moving(id string, bps int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.streams[id]
	st.rate.sentRate, st.rate.changeRate, st.rate.sentSince = bps, bps, time.Now()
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
	if r, fps := streamRate(s); r != clearBitRate || fps != 30 {
		t.Fatalf("没有截到档位上限，或帧率没有等一会儿再升：%d、%d", r, fps)
	}
	defer func(d time.Duration) { fpsUpAfter = d }(fpsUpAfter)
	fpsUpAfter = 0
	h.SetEstimate(a, 50_000_000)
	if r, fps := streamRate(s); r != clearBitRate || fps != maxFPS {
		t.Fatalf("帧率没有升回：%d、%d", r, fps)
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
// 静止超过 probeAfter 后开始 probing，画面动起来后逐级回到档位上限、自动档升回清晰；带宽其实不够时，GCC 一降估计就跟着降。
func TestHubRateRecoversAfterIdle(t *testing.T) {
	oldDown, oldUp, oldMax, oldProbe, oldStep := autoDownAfter, autoUpAfter, autoUpMax, probeAfter, probeStep
	autoDownAfter, autoUpAfter, autoUpMax, probeAfter, probeStep = 30*time.Millisecond, 60*time.Millisecond, time.Second, 50*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() {
		autoDownAfter, autoUpAfter, autoUpMax, probeAfter, probeStep = oldDown, oldUp, oldMax, oldProbe, oldStep
	})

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

	// 解除限速后画面静止：实际发送很少，估计停在拥塞时的值（GCC 在 app-limited 时保持），之后不再有新的估计。
	// 静止 probeAfter 后开始 probing，从 2 倍估计起步；画面动起来、估计在涨时每 probeStep 翻倍，回到上限、升回清晰。
	h.sending("1", 100_000)
	h.SetEstimate(a, 150_000)
	eventually(t, "开始 probing", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.streams["1"].rate.probing })
	est := 150_000
	eventually(t, "动起来后逐级升回清晰、码率回到上限", func() bool {
		time.Sleep(probeStep) // 估计每一步都在涨，给每一步留出 probeStep
		h.moving("1", 20_000_000)
		est = min(est*13/10, 2_000_000)
		h.SetEstimate(a, est)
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

// 最后一次估计落在静止补清期间（实际发送还接近码率），之后静止、不再有新的估计：补清结束后仍要按 probeAfter 放回上限。
func TestHubRateRecoversAfterRefine(t *testing.T) {
	oldDown, oldUp, oldProbe, oldRecheck := autoDownAfter, autoUpAfter, probeAfter, probeRecheck
	autoDownAfter, autoUpAfter, probeAfter, probeRecheck = 30*time.Millisecond, 60*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { autoDownAfter, autoUpAfter, probeAfter, probeRecheck = oldDown, oldUp, oldProbe, oldRecheck })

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

	// 补清期间：实际发送接近码率，估计不变。之后没有流量，也没有新的估计。
	h.sending("1", 1_800_000)
	h.SetEstimate(a, 2_000_000)
	h.mu.Lock()
	h.streams["1"].rate.sentSince = time.Now().Add(-time.Second + 50*time.Millisecond)
	h.mu.Unlock()
	// 补清结束后照样开始 probing，从 2 倍估计起步（逐级翻倍要等画面动起来，见 TestHubRateRecoversAfterIdle）。
	eventually(t, "补清结束后开始 probing", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		r := &h.streams["1"].rate
		return r.probing && r.target == 4_000_000
	})
}

func (h *Hub) testStreamLocked(id string) *stream { return h.streams[id] }

// 高帧率按编码尺寸的宏块速率封顶：2560×1600 及以下到 120，4K、带鱼屏仍为 60。
// 帧率滞回：降时立即按门槛；升时码率要高出门槛 15% 并持续 fpsUpAfter；新打开的 Stream 直接按门槛。
func TestPickFPSHysteresis(t *testing.T) {
	f := func(b int) int { return frameRate(b, maxFPS, 1920, 1080, false) }
	t0 := time.Now()
	r := rateState{fps: maxFPS}
	pick := func(at time.Duration, rate int) (int, time.Duration) {
		fps, wait := r.pickFPS(t0.Add(at), rate, f)
		r.fps = fps
		return fps, wait
	}
	if fps, _ := pick(0, 1_900_000); fps != 30 {
		t.Fatalf("低于门槛应立即降到 30，得到 %d", fps)
	}
	// 刚过门槛（不到 15%）：不升。
	if fps, wait := pick(time.Second, 2_100_000); fps != 30 || wait != 0 {
		t.Fatalf("刚过门槛时 %d、%v", fps, wait)
	}
	// 高出 15%：要持续 fpsUpAfter。
	if fps, wait := pick(2*time.Second, 2_400_000); fps != 30 || wait != fpsUpAfter {
		t.Fatalf("高出门槛时应等待：%d、%v", fps, wait)
	}
	// 中途回落：重新计时。
	pick(3*time.Second, 2_100_000)
	if fps, wait := pick(4*time.Second, 2_400_000); fps != 30 || wait != fpsUpAfter {
		t.Fatalf("回落后应重新计时：%d、%v", fps, wait)
	}
	if fps, _ := pick(4*time.Second+fpsUpAfter, 2_400_000); fps != maxFPS {
		t.Fatalf("持续够久应升到 %d，得到 %d", maxFPS, fps)
	}
	// 新打开的 Stream 不等。
	r = rateState{fps: 15, fresh: true}
	if fps, _ := r.pickFPS(t0, 2_000_000, f); fps != maxFPS {
		t.Fatalf("新打开时应直接按门槛，得到 %d", fps)
	}
}

// 升帧率后很快因为码率下降又降回来（3 Mbps 限速下升到 30 fps 后实发超过链路）：下次升要等 fpsBackoffMin，每次加倍；
// 撑过 fpsUpFail 或带宽回到档位上限时清零。
func TestPickFPSBackoff(t *testing.T) {
	f := func(b int) int { return frameRate(b, maxFPS, 1920, 1080, false) }
	t0 := time.Now()
	r := rateState{fps: 15, netLimited: true}
	at := time.Duration(0)
	pick := func(d time.Duration, rate int) (int, time.Duration) {
		at += d
		fps, wait := r.pickFPS(t0.Add(at), rate, f)
		r.fps = fps
		return fps, wait
	}
	// 码率到了 30 fps 的门槛之上：照常等 fpsUpAfter 后升。
	pick(0, 1_200_000)
	if fps, _ := pick(fpsUpAfter, 1_200_000); fps != 30 {
		t.Fatalf("持续 fpsUpAfter 后应升到 30，得到 %d", fps)
	}
	for i, want := range []time.Duration{fpsBackoffMin, 2 * fpsBackoffMin, 4 * fpsBackoffMin} {
		// 2 秒后估计塌了，降回 15。
		if fps, _ := pick(2*time.Second, 600_000); fps != 15 {
			t.Fatalf("码率下降时应降回 15，得到 %d", fps)
		}
		// 估计回升：要等退避时间才升。
		if fps, wait := pick(time.Second, 1_200_000); fps != 15 || wait != want {
			t.Fatalf("第 %d 次失败后：fps=%d wait=%v，期望等 %v", i+1, fps, wait, want)
		}
		if fps, _ := pick(want, 1_200_000); fps != 30 {
			t.Fatalf("第 %d 次失败后等够 %v 应升到 30，得到 %d", i+1, want, fps)
		}
	}
	// 这次撑过 fpsUpFail：清零，之后再降回来不算升帧率失败，按 fpsUpAfter。
	pick(fpsUpFail, 1_200_000)
	pick(time.Second, 600_000)
	if _, wait := pick(time.Second, 1_200_000); wait != fpsUpAfter {
		t.Fatalf("撑过 fpsUpFail 之后再降回来应按 %v 升，得到 %v", fpsUpAfter, wait)
	}
	// 再升上去、很快失败：从 fpsBackoffMin 重新开始。
	pick(fpsUpAfter, 1_200_000)
	pick(time.Second, 600_000)
	if _, wait := pick(time.Second, 1_200_000); wait != fpsBackoffMin {
		t.Fatalf("清零后的失败应从 %v 开始退避，得到 %v", fpsBackoffMin, wait)
	}
	// 带宽回到档位上限：清零，按 fpsUpAfter。
	r.netLimited = false
	pick(time.Second, 600_000)
	r.netLimited = true
	if _, wait := pick(time.Second, 1_200_000); wait != fpsUpAfter {
		t.Fatalf("带宽恢复后应按 %v 升，得到 %v", fpsUpAfter, wait)
	}
}

func TestFPSCap(t *testing.T) {
	for _, c := range []struct {
		high bool
		w, h int
		want int
	}{
		{false, 1920, 1080, maxFPS},
		{true, 1920, 1080, highFPS},
		{true, 2560, 1600, highFPS},
		{true, 3440, 1440, maxFPS},
		{true, 3840, 2160, maxFPS},
		{true, 0, 0, maxFPS},
	} {
		if got := fpsCap(c.high, c.w, c.h); got != c.want {
			t.Errorf("fpsCap(%v, %d, %d) = %d，期望 %d", c.high, c.w, c.h, got, c.want)
		}
	}
}

// 帧率上限截到显示器刷新率；取不到刷新率时不截。
func TestRefreshCap(t *testing.T) {
	for _, c := range []struct {
		limit int
		hz    float64
		want  int
	}{
		{highFPS, 59.94, 60},
		{highFPS, 119.88, 120},
		{highFPS, 144, highFPS},
		{highFPS, 0, highFPS},
		{maxFPS, 144, maxFPS},
		{maxFPS, 30, 30},
	} {
		if got := refreshCap(c.limit, c.hz); got != c.want {
			t.Errorf("refreshCap(%d, %v) = %d，期望 %d", c.limit, c.hz, got, c.want)
		}
	}
}

// 高帧率的门槛按编码像素数缩放（2560×1600 为 4 Mbps，1080p 约 2 Mbps），再往下先降到 60，再按原来的规则降到 30、15；
// 上限为 60 时与原来相同。
func TestFrameRateTiers(t *testing.T) {
	for _, c := range []struct{ rate, limit, w, h, want int }{
		{8_000_000, highFPS, 2560, 1600, highFPS},
		{4_000_000, highFPS, 2560, 1600, highFPS},
		{3_900_000, highFPS, 2560, 1600, maxFPS},
		{3_600_000, highFPS, 2560, 1440, highFPS},
		{3_500_000, highFPS, 2560, 1440, maxFPS},
		{4_000_000, highFPS, 1920, 1080, highFPS},
		{2_100_000, highFPS, 1920, 1080, highFPS},
		{2_000_000, highFPS, 1920, 1080, maxFPS},
		{1_900_000, highFPS, 1920, 1080, 30},
		{2_000_000, highFPS, 1280, 720, highFPS},
		{1_800_000, highFPS, 2560, 1600, 30},
		{500_000, highFPS, 2560, 1600, 15},
		{8_000_000, maxFPS, 2560, 1600, maxFPS},
		{4_000_000, maxFPS, 1920, 1080, maxFPS},
		{1_800_000, maxFPS, 2560, 1600, 30},
	} {
		if got := frameRate(c.rate, c.limit, c.w, c.h, false); got != c.want {
			t.Errorf("frameRate(%d, %d, %d×%d) = %d，期望 %d", c.rate, c.limit, c.w, c.h, got, c.want)
		}
	}
}

// 修改编码侧单项后重新打开采集，新的 StreamConfig 带上帧率上限与低延迟缓冲；设置不变时不重开。
func TestHubSetSettings(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "打开", func() bool { s := src.last.Load(); return s != nil && s.fps.Load() == maxFPS })
	if s := src.last.Load(); s.cfg.FPS != maxFPS || s.cfg.Buffer != BufferDefault || s.cfg.HighBitRate {
		t.Fatalf("均衡模式的设置不对：%+v", s.cfg)
	}
	first := src.last.Load()
	h.SetSettings(StreamSettings{HighFrameRate: true, Buffer: BufferOneFrame})
	eventually(t, "按新设置重新打开", func() bool {
		s := src.last.Load()
		return s != first && s.fps.Load() == highFPS
	})
	if !first.closed.Load() {
		t.Fatal("旧的采集没有关闭")
	}
	s := src.last.Load()
	if s.cfg.FPS != highFPS || s.cfg.Buffer != BufferOneFrame {
		t.Fatalf("新设置没有带到 StreamConfig：%+v", s.cfg)
	}
	opens := src.opens.Load()
	h.SetSettings(StreamSettings{HighFrameRate: true, Buffer: BufferOneFrame})
	time.Sleep(20 * time.Millisecond)
	if n := src.opens.Load(); n != opens {
		t.Fatalf("设置没变也重新打开了：%d → %d", opens, n)
	}
	// 码率降到 4 Mbps 以下时先降到 60 fps。
	h.SetLead(w)
	h.SetEstimate(w, 3_000_000)
	if _, fps := streamRate(s); fps != maxFPS {
		t.Fatalf("3 Mbps 下帧率 %d，期望 %d", fps, maxFPS)
	}
}

// 不降分辨率：门槛按编码像素数从 1080p 的 2 / 0.8 / 0.4 Mbps 缩放（不低于这三个值），最低 5 fps；高帧率的门槛不变。
func TestFrameRateKeepResolution(t *testing.T) {
	for _, c := range []struct{ rate, limit, w, h, want int }{
		{2_000_000, maxFPS, 1920, 1080, maxFPS},
		{1_999_999, maxFPS, 1920, 1080, 30},
		{800_000, maxFPS, 1920, 1080, 30},
		{400_000, maxFPS, 1920, 1080, 15},
		{399_999, maxFPS, 1920, 1080, keepMinFPS},
		// 小于 1080p 时不缩小门槛。
		{1_999_999, maxFPS, 1280, 720, 30},
		// 2560×1600 约为 1080p 的 1.98 倍。
		{4_000_000, maxFPS, 2560, 1600, maxFPS},
		{3_900_000, maxFPS, 2560, 1600, 30},
		{1_500_000, maxFPS, 2560, 1600, 15},
		{700_000, maxFPS, 2560, 1600, keepMinFPS},
		{minBitRate, maxFPS, 3840, 2160, keepMinFPS},
		{4_000_000, highFPS, 2560, 1600, highFPS},
	} {
		if got := frameRate(c.rate, c.limit, c.w, c.h, true); got != c.want {
			t.Errorf("frameRate(%d, %d, %d×%d, keep) = %d，期望 %d", c.rate, c.limit, c.w, c.h, got, c.want)
		}
	}
}

// 高画质的单项：码率上限翻倍、约 0.5 秒的缓冲带到 StreamConfig；不降分辨率时自动档估计再低也停在清晰，帧率最低降到 5。
func TestHubHighQualitySettings(t *testing.T) {
	oldDown := autoDownAfter
	autoDownAfter = 20 * time.Millisecond
	t.Cleanup(func() { autoDownAfter = oldDown })

	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "打开", func() bool { return src.last.Load() != nil })
	first := src.last.Load()
	h.SetSettings(StreamSettings{Buffer: BufferHalfSecond, HighBitRate: true, KeepResolution: true})
	eventually(t, "按新设置重新打开", func() bool { s := src.last.Load(); return s != first && s.rate.Load() > 0 })
	s := src.last.Load()
	if !s.cfg.HighBitRate || s.cfg.Buffer != BufferHalfSecond || s.quality != QualityClear {
		t.Fatalf("新设置没有带到 StreamConfig：%+v", s.cfg)
	}
	// 没有估计时用翻倍后的档位码率（清晰 16 Mbps）。
	if r, fps := streamRate(s); r != 2*clearBitRate || fps != maxFPS {
		t.Fatalf("码率 %d、帧率 %d，期望 %d、%d", r, fps, 2*clearBitRate, maxFPS)
	}
	h.SetLead(w)
	h.sending("1", 2*clearBitRate)
	h.SetEstimate(w, 40_000_000)
	if r, _ := streamRate(s); r != 2*clearBitRate {
		t.Fatalf("估计够用时码率 %d，期望截到 %d", r, 2*clearBitRate)
	}
	h.SetEstimate(w, 600_000)
	if r, fps := streamRate(s); r != 540_000 || fps != keepMinFPS {
		t.Fatalf("0.6 Mbps 下码率 %d、帧率 %d，期望 540000、%d", r, fps, keepMinFPS)
	}
	time.Sleep(4 * autoDownAfter)
	h.SetEstimate(w, 600_000)
	time.Sleep(4 * autoDownAfter)
	if src.last.Load() != s {
		t.Fatal("不降分辨率时自动档切换了分辨率")
	}
}

// probing 时估计逐步下跌（每次不到 5%）也要退出 probing 跟着降，不能一直按上限发。
func TestRateProbingGradualDecline(t *testing.T) {
	now := time.Now()
	r := rateState{target: MaxBitRate, probing: true, bitRate: 10_000_000, est: 4_000_000, sentRate: 10_000_000, sentSince: now}
	est := 4_000_000
	for range 20 {
		est = est * 97 / 100
		r.follow(now, est, 10_000_000)
		if !r.probing {
			break
		}
	}
	if r.probing || r.target >= MaxBitRate {
		t.Fatalf("估计跌到 %d 仍在 probing，target=%d", est, r.target)
	}
}

// probing 时实际发送不到码率一半（不算静止），估计却跌到实际发送的一半以下：是拥塞，要跟着降。
func TestRateProbingBelowSent(t *testing.T) {
	now := time.Now()
	r := rateState{target: MaxBitRate, probing: true, bitRate: 8_000_000, est: 700_000, sentRate: 3_000_000, sentSince: now}
	r.follow(now, 560_000, 8_000_000)
	if r.probing || r.target != 504_000 {
		t.Fatalf("probing=%v target=%d，期望退出 probing、target=504000", r.probing, r.target)
	}
	// 静止（实际发送很小）时估计跌到实际发送附近仍不跟。
	r = rateState{target: 8_000_000, bitRate: 8_000_000, est: 8_000_000, sentRate: 500_000, sentSince: now}
	r.follow(now, 400_000, 8_000_000)
	if r.target != 8_000_000 {
		t.Fatalf("静止时码率被压到 %d", r.target)
	}
}

// probing 中估计贴在下限不再变化（3 Mbps 限速下停在 68 kbps，按 8 Mbps 发了 60 秒，2026-12-20 实测）：等不到估计下跌，
// 画面在动、估计 probeStall 没涨又不到实际发送的一半时也要跟着降。刚动起来、估计还在涨时继续 probing。
func TestRateProbingStuckAtFloor(t *testing.T) {
	now := time.Now()
	r := rateState{target: MaxBitRate, probing: true, probeRise: now, bitRate: 8_000_000, est: 68_000, lastEst: 68_000, sentRate: 8_000_000, changeRate: 8_000_000, sentSince: now}
	step := func(d time.Duration, est int) {
		now = now.Add(d)
		r.sentSince = now // 统计窗口还没结束：实际发送一直是上面的值
		r.follow(now, est, 8_000_000)
	}
	step(time.Second, 68_000)
	if !r.probing {
		t.Fatal("估计停在下限才 1 秒就放弃了 probing")
	}
	if wait := r.probe(now); wait != min(probeRecheck, probeStep) {
		t.Fatalf("probing 时 probe 返回 %v，期望 %v（估计不变时没有回调，要靠它再查）", wait, min(probeRecheck, probeStep))
	}
	step(probeStall, 68_000)
	if r.probing || r.target != minBitRate || r.dropAt != now {
		t.Fatalf("估计停在下限 %v：probing=%v target=%d", probeStall+time.Second, r.probing, r.target)
	}

	// 估计在涨（局域网上画面刚动起来，从塌下的估计往回爬）：继续 probing。
	now = time.Now()
	r = rateState{target: MaxBitRate, probing: true, probeRise: now, bitRate: 8_000_000, est: 1_000_000, lastEst: 1_000_000, sentRate: 8_000_000, changeRate: 8_000_000, sentSince: now}
	est := 1_000_000
	for range 12 {
		est = est * 108 / 100
		step(500*time.Millisecond, est)
		if !r.probing {
			t.Fatalf("估计涨到 %d 时放弃了 probing", est)
		}
	}
	// 静止时（只有补清或小块重画）估计不涨也不放弃：静止时测不出带宽。
	now = time.Now()
	r = rateState{target: MaxBitRate, probing: true, probeRise: now, bitRate: 8_000_000, est: 68_000, lastEst: 68_000, sentRate: 40_000, changeRate: 36_000, sentSince: now}
	step(2*probeStall, 68_000)
	if !r.probing {
		t.Fatal("静止时放弃了 probing")
	}
}

// Hub：probing 中估计停在下限、之后再没有估计回调，画面动起来后也要按定时检查降码率。
func TestHubProbingStuckAtFloor(t *testing.T) {
	oldProbe, oldRecheck, oldStall := probeAfter, probeRecheck, probeStall
	probeAfter, probeRecheck, probeStall = 50*time.Millisecond, 30*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { probeAfter, probeRecheck, probeStall = oldProbe, oldRecheck, oldStall })

	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	a := &countWriter{}
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	h.SetLead(a)
	eventually(t, "按清晰打开", func() bool { s := src.last.Load(); return s != nil && s.quality == QualityClear })
	s := src.last.Load()
	// 拥塞后静止，估计停在 1 Mbps、之后不再变化：开始 probing，从 2 倍估计起步。
	h.sending("1", 50_000)
	h.SetEstimate(a, 1_000_000)
	eventually(t, "开始 probing", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.streams["1"].rate.probing })
	// 画面动起来，按 probing 的码率发送，估计一直不涨、没有新的回调：不翻倍，probeStall 后跟回估计。
	h.moving("1", 2_000_000)
	eventually(t, "放弃 probing、跟回估计", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		r, _ := streamRate(s)
		return !h.streams["1"].rate.probing && r == 900_000
	})
}

// probe 从 2 倍估计起步；画面在动、按目标在发、估计比上一步涨了才每 probeStep 翻倍，估计不涨或静止时不翻。
// 直接放回档位上限会在弱网上一动就灌满链路（3 Mbps 限速下每次头 8 秒丢 2500–5700 包，2026-12-20 实测）。
func TestRateProbeSteps(t *testing.T) {
	now := time.Now()
	r := rateState{target: 1_350_000, bitRate: 1_350_000, est: 1_500_000, lastEst: 1_500_000, dropAt: now.Add(-time.Minute), sentRate: 40_000, changeRate: 30_000, sentSince: now}
	if r.probe(now); !r.probing || r.target != 3_000_000 {
		t.Fatalf("probing=%v target=%d，期望从 2 倍估计 3000000 起步", r.probing, r.target)
	}
	step := func(est, sent, change int) {
		now = now.Add(probeStep)
		r.sentRate, r.changeRate, r.sentSince = sent, change, now
		r.follow(now, est, 8_000_000)
		r.bitRate = min(r.target, 8_000_000)
		r.probe(now)
	}
	// 静止：估计在涨也不翻。
	step(1_600_000, 40_000, 30_000)
	if r.target != 3_000_000 {
		t.Fatalf("静止时翻到了 %d", r.target)
	}
	// 在动、估计不涨：不翻。
	step(1_600_000, 3_000_000, 3_000_000)
	if r.target != 3_000_000 {
		t.Fatalf("估计不涨时翻到了 %d", r.target)
	}
	// 在动、估计在涨：每步翻倍。
	step(1_800_000, 3_000_000, 3_000_000)
	if r.target != 6_000_000 {
		t.Fatalf("估计在涨时 target=%d，期望 6000000", r.target)
	}
	step(2_000_000, 6_000_000, 6_000_000)
	if r.target != 12_000_000 {
		t.Fatalf("target=%d，期望 12000000", r.target)
	}
	// 静止时码率没跟着估计降：上探不能反而把它调低。
	r = rateState{target: 7_200_000, bitRate: 7_200_000, est: 1_850_000, lastEst: 1_850_000, dropAt: now.Add(-time.Minute), sentRate: 40_000, changeRate: 30_000, sentSince: now}
	if r.probe(now); !r.probing || r.target != 7_200_000 {
		t.Fatalf("probing=%v target=%d，期望保持 7200000", r.probing, r.target)
	}
	// 还没有估计时照旧放回上限。
	r = rateState{target: 1_000_000, bitRate: 1_000_000, dropAt: now.Add(-time.Minute), sentRate: 40_000, changeRate: 30_000, sentSince: now}
	if r.probe(now); !r.probing || r.target != MaxBitRate {
		t.Fatalf("没有估计时 target=%d", r.target)
	}
}

// probing 时估计达到档位上限：带宽已恢复，退出 probing。
func TestRateProbingReachesLimit(t *testing.T) {
	now := time.Now()
	r := rateState{target: MaxBitRate, probing: true, bitRate: 10_000_000, est: 1_000_000, sentRate: 10_000_000, sentSince: now}
	r.follow(now, 12_000_000, 10_000_000)
	if r.probing || r.target != 10_800_000 {
		t.Fatalf("probing=%v target=%d", r.probing, r.target)
	}
}

// Stream 打开之前就收到偏低的估计：也要记下降码率的时间，之后静止时 probe 才会放回上限。
func TestRateFirstEstimateBeforeOpen(t *testing.T) {
	var r rateState
	r.follow(time.Now(), 1_000_000, 10_000_000)
	if r.dropAt.IsZero() {
		t.Fatal("没有记下降码率的时间")
	}
}

// 限速后画面一直在动，编码器却只出码率的一半（3 Mbps 限速下 AMD HEVC 0.7 Mbps 只发 0.3–0.43 Mbps，2026-12-20 实测）：
// 不能当成静止去 probe（一下子按 8 Mbps 灌满链路），码率要能跟着估计往上涨。
// 码率上调后编码器的输出也不跟着涨（每帧有最小大小，15 fps 下一直约 0.35 Mbps），不能因为输出相对码率变小就当成静止。
func TestRateUndershootIsMoving(t *testing.T) {
	now := time.Now()
	r := rateState{target: 703_624, bitRate: 703_624, est: 781_804, dropAt: now.Add(-time.Minute), sentRate: 330_000, changeRate: 320_000, sentSince: now}
	if !r.active(now) {
		t.Fatal("编码器出码不足、画面在动时不算在发送")
	}
	// 降码率很久之后只上探到 2 倍，不能一下子放回上限；刚降下来时不上探。
	blind := r
	if blind.probe(now); !blind.probing || blind.target != 2*703_624 {
		t.Fatalf("probing=%v target=%d，期望只上探到 2 倍", blind.probing, blind.target)
	}
	r.dropAt = now
	if wait := r.probe(now); r.probing || wait != probeRecheck {
		t.Fatalf("刚降码率就 probe 了：probing=%v wait=%v", r.probing, wait)
	}
	est := 781_804
	for range 18 {
		now = now.Add(500 * time.Millisecond)
		r.sentSince = now // 统计窗口还没结束：实际发送一直是上面的值
		est = est * 110 / 100
		r.follow(now, est, 8_000_000)
		r.bitRate = r.target
		if r.probe(now); r.probing {
			t.Fatalf("码率涨到 %d、输出仍为 %d 时 probe 了", r.bitRate, r.changeRate)
		}
	}
	if want := min(int(float64(est)*rateHeadroom), MaxBitRate); r.target != want {
		t.Fatalf("估计涨到 %d 时码率 %d，期望跟到 %d", est, r.target, want)
	}
	// 估计回落（真的拥塞）时跟着降，不当成静止时的抖动。
	r.follow(now, est/2, 8_000_000)
	if want := int(float64(est/2) * rateHeadroom); r.target != want {
		t.Fatalf("估计降到 %d 时码率 %d，期望 %d", est/2, r.target, want)
	}
}

// 画面静止，只有任务栏网速监视之类的小块重画（每 110 ms 几百字节）：仍算静止，到时照样 probe。
func TestRateTinyChangesStillIdle(t *testing.T) {
	now := time.Now()
	r := rateState{target: 703_624, bitRate: 703_624, est: 781_804, dropAt: now.Add(-time.Minute), sentRate: 40_000, changeRate: 36_000, sentSince: now}
	if r.moving(now) || r.active(now) {
		t.Fatal("只有小块重画也算画面在动")
	}
	if r.probe(now); !r.probing || r.target != MaxBitRate {
		t.Fatalf("静止时没有 probe：probing=%v target=%d", r.probing, r.target)
	}
	// 码率上涨仍按实际发送封顶。
	r = rateState{target: 703_624, bitRate: 703_624, est: 781_804, sentRate: 40_000, changeRate: 36_000, sentSince: now}
	r.follow(now, 4_000_000, 8_000_000)
	if r.target != 703_624 {
		t.Fatalf("静止时估计上涨，码率被放到 %d", r.target)
	}
}

// 一直在动，中间有一个窗口几乎没发东西（卡顿）：要连续静止 probeAfter 才 probe，不能一个空窗口就放回上限。
func TestRateProbeNeedsSustainedIdle(t *testing.T) {
	now := time.Now()
	r := rateState{target: 300_000, bitRate: 300_000, est: 300_000, dropAt: now.Add(-time.Minute), sentRate: 330_000, changeRate: 330_000, sentSince: now}
	if wait := r.probe(now); r.probing || wait != probeRecheck {
		t.Fatalf("在动时 probing=%v wait=%v", r.probing, wait)
	}
	now = now.Add(time.Second)
	r.sentRate, r.changeRate, r.sentSince = 5_000, 5_000, now
	if wait := r.probe(now); r.probing || wait != probeAfter-time.Second {
		t.Fatalf("刚静止 1 秒：probing=%v wait=%v，期望等 %v", r.probing, wait, probeAfter-time.Second)
	}
	now = now.Add(probeAfter)
	r.sentSince = now
	if r.probe(now); !r.probing {
		t.Fatal("连续静止 probeAfter 之后没有 probe")
	}
}

// feedFrames 以 fps 送 d 时长、每帧 n 字节的画面变化帧（按 frame、sent 的顺序，与 Hub.write 相同）。
func feedFrames(r *rateState, from time.Time, d time.Duration, fps, n int) time.Time {
	gap := time.Second / time.Duration(fps)
	now := from
	for range int(d / gap) {
		r.frame(now, n)
		r.sent(now, n)
		now = now.Add(gap)
	}
	return now
}

// 编码器压不到码率（每帧有最小大小）时，按帧大小限帧率；码率升高后上限按比例升回。
func TestRateFrameCap(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := rateState{bitRate: 1_000_000, fps: 30, netLimited: true}
	// 30 fps、每帧 25 KB：6 Mbps，超过 1 Mbps 的 1.3 倍。只超一个窗口不触发。
	now := feedFrames(&r, t0, 1500*time.Millisecond, 30, 25_000)
	if r.capFrame != 0 {
		t.Fatalf("只超了一个窗口就触发：capFrame=%d", r.capFrame)
	}
	now = feedFrames(&r, now, 1500*time.Millisecond, 30, 25_000)
	if r.capFrame != 25_000 {
		t.Fatalf("capFrame = %d，期望 25000", r.capFrame)
	}
	for _, c := range []struct{ rate, fps int }{{1_000_000, sizeMinFPS}, {3_000_000, sizeMinFPS}, {6_000_000, 30}, {12_000_000, maxFPS}} {
		if got := r.frameCap(c.rate); got != c.fps {
			t.Errorf("frameCap(%d) = %d，期望 %d", c.rate, got, c.fps)
		}
	}
	// 码率升到 3 Mbps、按上限降到 15 fps 后仍是 25 KB 一帧：3 Mbps，不再超标，不再往下压。
	r.bitRate = 3_000_000
	now = feedFrames(&r, now, 3*time.Second, 15, 25_000)
	if r.capFrame != 25_000 || r.over != 0 {
		t.Fatalf("不超标时不应再变：capFrame=%d over=%d", r.capFrame, r.over)
	}
	// 静止 sizeResetAfter 后清掉。
	if wait := r.capExpired(now); wait <= 0 || r.capFrame == 0 {
		t.Fatalf("刚停下就清掉了：wait=%v", wait)
	}
	if wait := r.capExpired(now.Add(sizeResetAfter)); wait != 0 || r.capFrame != 0 || r.frameCap(1_000_000) != 0 {
		t.Fatalf("静止后应清掉：wait=%v capFrame=%d", wait, r.capFrame)
	}
}

// 码率控制正常（输出贴着码率）的编码器不受影响。
func TestRateFrameCapNotOver(t *testing.T) {
	r := rateState{bitRate: 8_000_000, fps: maxFPS, netLimited: true}
	feedFrames(&r, time.Unix(1000, 0), 5*time.Second, maxFPS, 8_000_000/8/maxFPS*12/10)
	if r.capFrame != 0 {
		t.Fatalf("超出不到 1.3 倍不应触发：capFrame=%d", r.capFrame)
	}
}

// 关键帧、辅助帧与补清帧不算画面变化帧；按帧大小的上限经 pickFPS 交给 Stream。
func TestHubFrameCap(t *testing.T) {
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
	for _, smp := range []Sample{{Data: make([]byte, 100), Keyframe: true}, {Data: make([]byte, 100), Aux: true}, {Data: make([]byte, 100), Refine: true}} {
		s.out(smp)
	}
	s.out(Sample{Data: make([]byte, 100)})
	h.mu.Lock()
	n := h.streams["1"].rate.changeFrames
	h.streams["1"].rate.capFrame = 25_000
	h.mu.Unlock()
	if n != 1 {
		t.Fatalf("变化帧 %d 个，期望 1", n)
	}
	h.sending("1", 6_000_000)
	h.SetEstimate(a, 3_400_000) // 目标 3.06 Mbps：3.06 Mbps / 25 KB ≈ 15 fps
	if _, fps := streamRate(s); fps != 15 {
		t.Fatalf("fps = %d，期望 15", fps)
	}
}

// 码率是档位上限（不是带宽估计）时不限：超出档位只是多发，带宽够。
func TestRateFrameCapTierLimited(t *testing.T) {
	r := rateState{bitRate: 8_000_000, fps: maxFPS}
	feedFrames(&r, time.Unix(1000, 0), 3*time.Second, maxFPS, 45_000)
	if r.capFrame != 0 {
		t.Fatalf("档位限的码率不应触发：capFrame=%d", r.capFrame)
	}
	r.capFrame = 45_000
	if c := r.frameCap(8_000_000); c != 0 {
		t.Fatalf("frameCap = %d，期望 0", c)
	}
}

// 限到 sizeMinFPS 仍超标：估计一直不涨（丢包压住了）才降到 keepMinFPS；估计在涨（局域网估计塌陷后回升）就停在 sizeMinFPS。
func TestRateFrameCapDeep(t *testing.T) {
	for _, c := range []struct {
		name string
		rise int // 每个窗口估计涨的百分比
		deep bool
	}{{"估计不涨", 0, true}, {"估计在涨", 9, false}} {
		t.Run(c.name, func(t *testing.T) {
			r := rateState{bitRate: 300_000, fps: 30, netLimited: true, lastEst: 1_000_000}
			now := feedFrames(&r, time.Unix(1000, 0), 2500*time.Millisecond, 30, 50_000)
			if r.capFrame == 0 {
				t.Fatal("应触发")
			}
			r.fps = sizeMinFPS
			for range 4 {
				r.lastEst = r.lastEst * (100 + c.rise) / 100
				now = feedFrames(&r, now, time.Second, sizeMinFPS, 50_000)
			}
			want := sizeMinFPS
			if c.deep {
				want = keepMinFPS
			}
			if r.deep != c.deep || r.frameCap(300_000) != want {
				t.Fatalf("deep=%v frameCap=%d，期望 %v %d", r.deep, r.frameCap(300_000), c.deep, want)
			}
			// 带宽恢复（码率回到档位上限）后清掉 deep。
			r.netLimited = false
			feedFrames(&r, now, 1500*time.Millisecond, 30, 1_000)
			if r.deep {
				t.Fatal("带宽恢复后应清掉 deep")
			}
		})
	}
}

// 降帧率时放大平均码率的编码器（AMD，见 mfEncoder.meanBitRate）每帧会用满 rate / fps，还常超出约 1.3 倍。
// 限帧率之后在低帧率下量到的帧大小不能把 capFrame 抬上去，否则帧率按它算永远升不回来，
// 带宽没恢复到档位上限之前一直停在 15 fps（2026-12-20 局域网实测：估计塌到 6.7 Mbps 后 capFrame 从 20 KB 涨到 87 KB）。
func TestRateFrameCapBudgetFilling(t *testing.T) {
	r := rateState{bitRate: 6_300_000, fps: maxFPS, netLimited: true, lastEst: 7_000_000}
	fill := func(rate, fps int) int { return rate * 137 / 100 / 8 / fps }
	now := feedFrames(&r, time.Unix(1000, 0), 3*time.Second, maxFPS, fill(r.bitRate, maxFPS))
	if r.capFrame == 0 {
		t.Fatal("60 fps 超出 1.37 倍应触发")
	}
	first := r.capFrame
	for range 10 {
		r.fps = cmp.Or(r.frameCap(r.bitRate), maxFPS)
		now = feedFrames(&r, now, time.Second, r.fps, fill(r.bitRate, r.fps))
	}
	if r.fps < 30 || r.capFrame > first {
		t.Fatalf("限帧率后被低帧率的帧抬高：fps=%d capFrame=%d（触发时 %d）", r.fps, r.capFrame, first)
	}
	// 估计回升到 1.5 倍（仍低于档位上限）：按触发时的帧大小，帧率要能升回 60。
	r.bitRate = r.bitRate * 3 / 2
	now = feedFrames(&r, now, 2*time.Second, r.fps, fill(r.bitRate, r.fps))
	if c := cmp.Or(r.frameCap(r.bitRate), maxFPS); c != maxFPS {
		t.Fatalf("估计回升后 frameCap = %d，期望 %d（capFrame=%d）", c, maxFPS, r.capFrame)
	}
	// 在 30 fps 触发、降到 15 fps 后：估计翻倍（2026-12-20 解除限速时 2.8 → 7.3 Mbps）帧率要能升回 30。
	r = rateState{bitRate: 2_300_000, fps: 30, netLimited: true}
	now = feedFrames(&r, now, 3*time.Second, 30, fill(r.bitRate, 30)*16/10)
	r.fps = cmp.Or(r.frameCap(r.bitRate), maxFPS)
	for _, rate := range []int{2_300_000, 2_800_000, 3_500_000, 4_200_000, 5_000_000, 6_000_000} {
		r.bitRate = rate
		now = feedFrames(&r, now, 2*time.Second, r.fps, fill(rate, r.fps))
	}
	if c := cmp.Or(r.frameCap(r.bitRate), maxFPS); c < 30 {
		t.Fatalf("在 30 fps 触发后估计翻倍，frameCap = %d，期望不低于 30（capFrame=%d）", c, r.capFrame)
	}
	// 真机（2026-12-20 解除限速）：在 30 fps 触发，降到 15 fps；估计回升后回到 30 fps 又按预算超出约 1.3 倍。
	// 同一帧率下再量到的仍是用满预算的帧，不能重设 capFrame，否则又被压回 15 fps，直到估计超过档位上限。
	r = rateState{bitRate: 2_000_000, fps: 30, netLimited: true}
	now = feedFrames(&r, now, 3*time.Second, 30, fill(r.bitRate, 30))
	first = r.capFrame
	r.fps = sizeMinFPS
	for _, rate := range []int{2_000_000, 3_000_000, 3_700_000, 4_200_000, 4_800_000, 5_600_000, 6_400_000} {
		r.bitRate = rate
		r.fps = cmp.Or(r.frameCap(rate), maxFPS)
		now = feedFrames(&r, now, 3*time.Second, r.fps, fill(rate, r.fps))
	}
	// 这个编码器在 60 fps 也超出 1.37 倍，那时量到的帧把上限定在 30；不能回到 15。
	if r.fps = cmp.Or(r.frameCap(r.bitRate), maxFPS); first == 0 || r.fps < 30 {
		t.Fatalf("回到 30 fps 后又被压住：fps=%d capFrame=%d（触发时 %d）", r.fps, r.capFrame, first)
	}
	// 60 fps 卡在最小帧（超出 2.74 倍）、限到 sizeMinFPS 后按预算超出 1.37 倍、估计不涨：capFrame 不被 15 fps 的帧抬高，
	// 码率不变时仍是 15 fps（deep 会置上，码率再降时才到 keepMinFPS，和 #440 里 0.8 Mbps 降到 5 fps 一样）。
	r = rateState{bitRate: 3_000_000, fps: maxFPS, netLimited: true, lastEst: 3_300_000}
	now = feedFrames(&r, now, 3*time.Second, maxFPS, fill(r.bitRate, maxFPS)*2)
	r.fps = sizeMinFPS
	for range 6 {
		now = feedFrames(&r, now, time.Second, sizeMinFPS, fill(r.bitRate, sizeMinFPS))
	}
	if c := cmp.Or(r.frameCap(r.bitRate), maxFPS); c < sizeMinFPS {
		t.Fatalf("frameCap = %d，期望不低于 %d（capFrame=%d deep=%v）", c, sizeMinFPS, r.capFrame, r.deep)
	}
}

// 限速下更常见的是在 15 fps 触发（2560×1440 不降分辨率时码率低于约 1.4 Mbps 就是 15 fps）：估计回升到 7.5 Mbps
// （仍低于清晰档上限）的过程中，帧率要升回 30 以上，不能等估计超过档位上限。
func TestRateFrameCapRecoversFrom15(t *testing.T) {
	fill := func(rate, fps int) int { return rate * 137 / 100 / 8 / fps }
	r := rateState{bitRate: 1_200_000, fps: sizeMinFPS, netLimited: true}
	now := feedFrames(&r, time.Unix(1000, 0), 3*time.Second, sizeMinFPS, fill(r.bitRate, sizeMinFPS))
	if r.capFrame == 0 {
		t.Fatal("应触发")
	}
	best := 0
	for rate := 1_500_000; rate <= 7_500_000; rate += 500_000 {
		r.bitRate = rate
		r.fps = cmp.Or(r.frameCap(rate), maxFPS)
		best = max(best, r.fps)
		now = feedFrames(&r, now, 3*time.Second, r.fps, fill(rate, r.fps))
	}
	if r.fps = cmp.Or(r.frameCap(r.bitRate), maxFPS); r.fps < 30 {
		t.Fatalf("估计回升到 7.5 Mbps 后 fps=%d（期间最高 %d），capFrame=%d", r.fps, best, r.capFrame)
	}
}

// 限过、画面变轻放宽之后又放动画：每帧有最小大小的编码器在 60 fps 超出好几倍，要重新按帧大小限。
func TestRateFrameCapAfterRelax(t *testing.T) {
	r := rateState{bitRate: 2_000_000, fps: maxFPS, netLimited: true}
	now := feedFrames(&r, time.Unix(1000, 0), 3*time.Second, maxFPS, 20_000)
	r.fps = cmp.Or(r.frameCap(r.bitRate), maxFPS)
	now = feedFrames(&r, now, 3*time.Second, r.fps, 1_000)
	r.fps = cmp.Or(r.frameCap(r.bitRate), maxFPS)
	if r.fps != maxFPS {
		t.Fatalf("画面变轻后应放宽到 %d：fps=%d capFrame=%d", maxFPS, r.fps, r.capFrame)
	}
	feedFrames(&r, now, 3*time.Second, maxFPS, 20_000)
	if c := cmp.Or(r.frameCap(r.bitRate), maxFPS); c > sizeMinFPS {
		t.Fatalf("又放动画（每帧 20 KB、60 fps 约 9.6 Mbps）后 frameCap = %d，capFrame=%d", c, r.capFrame)
	}
}

// replayCap 按每秒的码率 rates 回放 2560×1440 清晰档的帧率（frameRate 与 frameCap 中较小的，不带滞回），
// 编码器第 i 秒的每帧大小由 frame(i, 码率, 帧率) 给出。返回每秒用的帧率。
func replayCap(r *rateState, now time.Time, rates []int, frame func(i, rate, fps int) int) []int {
	var fps []int
	for i, rate := range rates {
		r.bitRate = rate
		r.fps = frameRate(rate, maxFPS, 2560, 1440, false)
		if c := r.frameCap(rate); c > 0 {
			r.fps = min(r.fps, c)
		}
		fps = append(fps, r.fps)
		now = feedFrames(r, now, time.Second, r.fps, frame(i, rate, r.fps))
	}
	return fps
}

// 回放 2026-12-20 局域网恢复（AMD HEVC、全屏动画，估计塌到 6.7 Mbps 后回升，始终低于清晰档上限 8 Mbps）：
// 每帧用满预算再超出约 1.3 倍，60、30、15 fps 都一样，降帧率没有用，不能停在 15 fps。
func TestRateFrameCapReplayLAN(t *testing.T) {
	rates := []int{6000000, 6100000, 6100000, 6200000, 6200000, 6300000, 6300000, 6400000, 6400000, 6400000, 6500000, 6500000, 6500000, 6500000, 6600000, 6600000, 6600000, 6700000, 6800000, 6800000, 6800000, 6900000, 6900000, 6900000, 7100000, 7100000, 7100000, 7200000, 7200000, 7300000, 7400000, 7400000, 7600000, 7800000}
	// 每秒实测的变化帧码率 / 码率（%）。
	over := []int{133, 159, 115, 121, 119, 137, 137, 128, 122, 120, 108, 126, 118, 106, 127, 132, 118, 142, 115, 131, 116, 123, 129, 114, 124, 141, 113, 140, 106, 103, 126, 128, 113, 132}
	r := rateState{bitRate: rates[0], fps: maxFPS, netLimited: true}
	fps := replayCap(&r, time.Unix(1000, 0), rates, func(i, rate, fps int) int { return rate * over[i] / 100 / 8 / fps })
	low := 0
	for _, f := range fps {
		if f < 30 {
			low++
		}
	}
	if low > 6 {
		t.Fatalf("%d 秒低于 30 fps：%v", low, fps)
	}
	t.Logf("%v", fps)
}

// 2026-12-20 限速 3 Mbps（同一台机器、同样的动画）：0.3 Mbps 时 HEVC 出接近跳过帧的小帧，capFrame 在 15 fps 放宽到
// 2765；估计回升后回到 30 fps，每帧被约 9 KB 的最小大小卡住，每个窗口超出 1.4–1.9 倍（7c46e48 要 2 倍才重设，
// 在 30 fps 停了约 50 秒，卡顿 17 次 / 8.8 秒）。帧率比放宽时高，要按这时的帧重设，几秒内降回 15 fps；
// 15 fps 时每帧用满预算、不超标，不该进 deep。
func TestRateFrameCapThrottleMinSize(t *testing.T) {
	const rate = 1_200_000
	r := rateState{bitRate: rate, fps: sizeMinFPS, netLimited: true, lastEst: rate * 10 / 9, capFrame: 20_000}
	now := feedFrames(&r, time.Unix(1000, 0), 2*time.Second, sizeMinFPS, 2765)
	if r.capFrame != 2765 {
		t.Fatalf("放宽后 capFrame=%d，期望 2765", r.capFrame)
	}
	var fps []int
	for _, over := range []int{150, 170, 140, 190, 160, 180, 150, 170, 140, 190} {
		r.fps = min(frameRate(rate, maxFPS, 2560, 1440, false), cmp.Or(r.frameCap(rate), maxFPS))
		fps = append(fps, r.fps)
		least := rate * over / 100 / 8 / 30
		now = feedFrames(&r, now, time.Second, r.fps, max(least, rate/8/r.fps))
	}
	if n := slices.Index(fps, sizeMinFPS); n < 0 || n > 4 {
		t.Fatalf("没有几秒内降回 15 fps：%v（capFrame=%d）", fps, r.capFrame)
	}
	if r.deep || fps[len(fps)-1] != sizeMinFPS {
		t.Fatalf("应停在 15 fps、不进 deep：%v deep=%v", fps, r.deep)
	}
}

// 码率刚下调的那个窗口里编码器还按旧码率出帧（缓冲约 0.5 秒），不算超标。
func TestRateFrameCapRateJustLowered(t *testing.T) {
	r := rateState{bitRate: 8_000_000, fps: maxFPS, netLimited: true}
	now := feedFrames(&r, time.Unix(1000, 0), 2*time.Second, maxFPS, 8_000_000/8/maxFPS)
	r.bitRate = 5_000_000
	now = feedFrames(&r, now, time.Second, maxFPS, 8_000_000/8/maxFPS)
	feedFrames(&r, now, 2*time.Second, maxFPS, 5_000_000/8/maxFPS)
	if r.capFrame != 0 {
		t.Fatalf("码率刚下调时的滞后不应触发：capFrame=%d", r.capFrame)
	}
}

// 限过之后画面变轻（网速监视那样的小重画仍不断出变化帧，capExpired 清不掉）：按新的帧大小放宽；带宽恢复后清掉。
func TestRateFrameCapRelax(t *testing.T) {
	r := rateState{bitRate: 1_300_000, fps: keepMinFPS, netLimited: true, capFrame: 50_000, deep: true}
	now := time.Unix(1000, 0)
	for range 30 {
		r.frame(now, 1_000)
		r.sent(now, 1_000)
		now = now.Add(110 * time.Millisecond)
	}
	if c := r.frameCap(1_300_000); c != 0 && c < 30 {
		t.Fatalf("画面变轻后 frameCap = %d，期望放宽（capFrame=%d）", c, r.capFrame)
	}
	r.capFrame = 50_000
	r.netLimited = false
	feedFrames(&r, now, 1500*time.Millisecond, 30, 1_000)
	if r.capFrame != 0 || r.deep {
		t.Fatalf("带宽恢复后应清掉：capFrame=%d deep=%v", r.capFrame, r.deep)
	}
}

// 限帧之后有一段轻量画面（帧率先升回 60、帧越来越小），再放动画时限帧要照样起作用（审计 M-17）。
func TestRateFrameCapAfterLongRelax(t *testing.T) {
	r := rateState{bitRate: 1_620_000, fps: maxFPS, netLimited: true}
	now := feedFrames(&r, time.Unix(1000, 0), 3*time.Second, maxFPS, 6_500)
	if c := r.frameCap(r.bitRate); c == 0 || c > 30 {
		t.Fatalf("动画没有触发限帧：%d", c)
	}
	r.fps = 30
	now = feedFrames(&r, now, 3*time.Second, 30, 1_000)
	r.fps = maxFPS
	now = feedFrames(&r, now, 3*time.Second, maxFPS, 900)
	feedFrames(&r, now, 3*time.Second, maxFPS, 6_500)
	if c := r.frameCap(r.bitRate); c == 0 || c > 30 {
		t.Fatalf("再放动画时没有限帧：frameCap=%d capFrame=%d", c, r.capFrame)
	}
}

// probing 中估计在低位来回抖动不算在涨：probeStall 之后照样放弃（审计 M-19）。
func TestRateProbingStuckWithJitter(t *testing.T) {
	now := time.Now()
	r := rateState{target: 8_000_000, probing: true, probeRise: now, bitRate: 8_000_000, est: 700_000, lastEst: 700_000}
	for i := range 20 {
		now = now.Add(250 * time.Millisecond)
		r.sentRate, r.changeRate, r.sentSince = 3_000_000, 3_000_000, now
		r.follow(now, 680_000+i%2*15_000, 8_000_000)
	}
	if r.probing {
		t.Fatal("估计一直没有创新高，5 秒后仍在 probing")
	}
}

// probing 中画面静止时忽略估计的下跌，但要记得：动起来之后要跟着降，不能当成没跌过（审计 M-19）。
func TestRateProbingRemembersIgnoredDrop(t *testing.T) {
	now := time.Now()
	r := rateState{target: 6_000_000, probing: true, probeRise: now, bitRate: 6_000_000, est: 3_000_000, lastEst: 3_000_000, sentRate: 40_000, sentSince: now}
	r.follow(now, 1_000_000, 8_000_000)
	if !r.probing || r.target != 6_000_000 {
		t.Fatalf("静止时跟着降了：probing=%v target=%d", r.probing, r.target)
	}
	now = now.Add(time.Second)
	r.sentRate, r.changeRate, r.sentSince = 1_500_000, 1_500_000, now
	r.follow(now, 1_010_000, 8_000_000)
	if r.probing || r.target != 909_000 {
		t.Fatalf("动起来之后没有跟回估计：probing=%v target=%d", r.probing, r.target)
	}
}

// 没有证据的上探失败后间隔加倍，带宽够 blindMax 之后重置。
func TestRateBlindProbeBackoff(t *testing.T) {
	now := time.Now()
	r := rateState{target: 900_000, bitRate: 900_000, est: 1_000_000, lastEst: 1_000_000, dropAt: now}
	light := func() { r.sentRate, r.changeRate, r.sentSince = 200_000, 200_000, now }
	until := func() time.Duration {
		begin := now
		for !r.probing {
			now = now.Add(time.Second)
			light()
			if r.probe(now); now.Sub(begin) > 10*time.Minute {
				t.Fatal("一直没有上探")
			}
		}
		return now.Sub(begin)
	}
	for _, want := range []time.Duration{probeAfter, 2 * probeAfter, 4 * probeAfter, 8 * probeAfter, blindWaitMax, blindWaitMax} {
		if got := until(); got != want {
			t.Fatalf("等了 %v 才上探，期望 %v", got, want)
		}
		if r.target != 1_800_000 {
			t.Fatalf("上探到 %d", r.target)
		}
		r.bitRate = r.target
		r.sentRate, r.changeRate, r.sentSince = 1_800_000, 1_800_000, now
		r.follow(now, 800_000, 8_000_000)
		if r.probing {
			t.Fatal("估计下跌后仍在 probing")
		}
		r.follow(now, 1_000_000, 8_000_000)
		r.bitRate = r.target
	}
	r.follow(now, 8_000_000, 8_000_000)
	if r.blindWait != 0 {
		t.Fatalf("带宽恢复后没有重置间隔：%v", r.blindWait)
	}
}

// 自动档在流畅时 Driver 离开或停止观看：其他观看者等 autoDownAfter 后回到清晰；换人时不继承退避（审计 M-21）。
func TestHubAutoResetsWithoutLead(t *testing.T) {
	oldDown := autoDownAfter
	autoDownAfter = 30 * time.Millisecond
	t.Cleanup(func() { autoDownAfter = oldDown })
	for name, leave := range map[string]func(h *Hub, a Writer){
		"没有 Driver": func(h *Hub, _ Writer) { h.SetLead(nil) },
		"停止观看":      func(h *Hub, a Writer) { h.Detach("1", a) },
	} {
		t.Run(name, func(t *testing.T) {
			src := &flakySource{}
			h := NewHub(src)
			defer h.Close()
			a, b := &countWriter{}, &countWriter{}
			for _, w := range []Writer{a, b} {
				if err := h.Attach("1", w); err != nil {
					t.Fatal(err)
				}
			}
			h.SetLead(a)
			eventually(t, "按清晰打开", func() bool { s := src.last.Load(); return s != nil && s.quality == QualityClear })
			h.sending("1", clearBitRate)
			h.SetEstimate(a, 1_000_000)
			eventually(t, "降到流畅", func() bool { return src.last.Load().quality == QualitySmooth })
			h.mu.Lock()
			h.streams["1"].rate.upWait, h.streams["1"].rate.blindWait = autoUpMax, blindWaitMax
			h.mu.Unlock()
			leave(h, a)
			eventually(t, "回到清晰", func() bool { return src.last.Load().quality == QualityClear })
			h.SetLead(b)
			h.mu.Lock()
			defer h.mu.Unlock()
			if r := &h.streams["1"].rate; r.upWait != 0 || r.blindWait != 0 {
				t.Fatalf("新 Driver 继承了退避：%v %v", r.upWait, r.blindWait)
			}
		})
	}
}
