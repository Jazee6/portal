package desktop

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4/pkg/media"
)

// flakySource 前 fails 次打开失败，之后每次 Keyframe 输出一帧关键帧。
type flakySource struct {
	// av1 为 true 时假装有硬件 AV1 编码器；av1Fails 是 AV1 打开失败的次数。hevc、hevcFails 同样用于 SDR 的 HEVC。
	av1       bool
	av1Fails  atomic.Int32
	hevc      bool
	hevcFails atomic.Int32
	// entered 在进入 Open 时递增（在等待 block 之前）。
	entered atomic.Int32
	fails   atomic.Int32
	// failErr 是 fails 用的错误，nil 时为普通错误。
	failErr error
	opens   atomic.Int32
	block   chan struct{}
	last    atomic.Pointer[flakyStream]
}

func (f *flakySource) Displays() ([]Display, error) {
	return []Display{{ID: "1", Width: 2560, Height: 1600}}, nil
}

func (f *flakySource) Open(_ string, cfg StreamConfig, out func(Sample)) (Stream, error) {
	f.entered.Add(1)
	if f.block != nil {
		<-f.block
	}
	f.opens.Add(1)
	if f.fails.Add(-1) >= 0 {
		if f.failErr != nil {
			return nil, f.failErr
		}
		return nil, errors.New("boom")
	}
	if cfg.Codec == CodecAV1 && f.av1Fails.Add(-1) >= 0 {
		return nil, errors.New("no AV1 encoder")
	}
	if cfg.Codec == CodecHEVC && f.hevcFails.Add(-1) >= 0 {
		return nil, errors.New("no HEVC encoder")
	}
	s := &flakyStream{out: out, quality: cfg.Quality, codec: cfg.Codec, fail: cfg.Fail, cfg: cfg}
	f.last.Store(s)
	return s, nil
}

func (f *flakySource) AV1() bool  { return f.av1 }
func (f *flakySource) HEVC() bool { return f.hevc }

type flakyStream struct {
	cfg     StreamConfig
	out     func(Sample)
	quality Quality
	codec   Codec
	fail    func(error)
	closed  atomic.Bool
	rate    atomic.Int64
	fps     atomic.Int32
}

func (s *flakyStream) Keyframe() { s.out(Sample{Data: []byte{1}, Keyframe: true}) }
func (s *flakyStream) SetRate(bitRate, fps int) {
	s.rate.Store(int64(bitRate))
	s.fps.Store(int32(fps))
}
func (s *flakyStream) Close() { s.closed.Store(true) }

type countWriter struct {
	mu   sync.Mutex
	n    int
	mime string
	// at 是最近一帧带的采集时刻。
	at time.Time
}

func (w *countWriter) WriteFrame(mime string, s media.Sample) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n++
	w.mime = mime
	w.at = s.Timestamp
	return nil
}

// lastMime 返回最近一帧的编码。
func (w *countWriter) lastMime() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.mime
}

func (w *countWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

// flush 等到各观看者排队的帧都写完。
func flush(t *testing.T, h *Hub) {
	t.Helper()
	eventually(t, "排队的帧写完", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, st := range h.streams {
			for _, v := range st.viewers {
				if v.sending {
					return false
				}
			}
		}
		return true
	})
}

func shortRetry(t *testing.T) {
	oldMin, oldMax := openRetryMin, openRetryMax
	openRetryMin, openRetryMax = 10*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { openRetryMin, openRetryMax = oldMin, oldMax })
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("超时：" + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// 打开失败时只要还有观看者就重试，成功后观看者收到关键帧。
func TestHubRetriesOpen(t *testing.T) {
	shortRetry(t)
	src := &flakySource{}
	src.fails.Store(3)
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "重试后收到关键帧", func() bool { return w.count() > 0 })
	if n := src.opens.Load(); n != 4 {
		t.Fatalf("应打开 4 次，实际 %d", n)
	}
}

// 没有观看者之后不再重试。
func TestHubStopsRetryWithoutViewers(t *testing.T) {
	shortRetry(t)
	src := &flakySource{}
	src.fails.Store(1 << 20)
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "至少重试一次", func() bool { return src.opens.Load() >= 2 })
	h.Detach("1", w)
	time.Sleep(50 * time.Millisecond)
	n := src.opens.Load()
	time.Sleep(100 * time.Millisecond)
	if src.opens.Load() > n+1 {
		t.Fatal("没有观看者后仍在重试")
	}
}

func TestHubUnknownDisplay(t *testing.T) {
	h := NewHub(&flakySource{})
	defer h.Close()
	if err := h.Attach("9", &countWriter{}); err == nil {
		t.Fatal("不存在的显示器应返回错误")
	}
}

// Hub 关闭时仍在打开的采集在打开完成后关闭。
func TestHubCloseWhileOpening(t *testing.T) {
	src := &flakySource{block: make(chan struct{})}
	h := NewHub(src)
	if err := h.Attach("1", &countWriter{}); err != nil {
		t.Fatal(err)
	}
	h.Close()
	close(src.block)
	eventually(t, "打开完成后关闭", func() bool { s := src.last.Load(); return s != nil && s.closed.Load() })
}

// 改画质时关掉旧采集、按新画质重新打开；旧采集之后的输出不再写给观看者，观看者从新码流的关键帧开始接收。
func TestHubSetQuality(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "收到第一帧", func() bool { return w.count() > 0 })
	old := src.last.Load()
	h.SetQuality(QualityNative)
	if h.Quality() != QualityNative {
		t.Fatal("画质没有更新")
	}
	eventually(t, "按新画质重新打开", func() bool {
		s := src.last.Load()
		return s != old && s.quality == QualityNative && w.count() > 1
	})
	if !old.closed.Load() {
		t.Fatal("旧采集没有关闭")
	}
	n := w.count()
	old.out(Sample{Data: []byte{2}, Keyframe: true})
	flush(t, h)
	if w.count() != n {
		t.Fatal("旧采集的输出仍写给了观看者")
	}
	h.SetQuality(QualityNative)
	if src.opens.Load() != 2 {
		t.Fatalf("画质不变时不应重新打开，打开了 %d 次", src.opens.Load())
	}
}

// 打开期间改画质：打开完成后关掉，再按新画质打开。
func TestHubSetQualityWhileOpening(t *testing.T) {
	src := &flakySource{block: make(chan struct{})}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "后台开始按旧画质打开", func() bool { return src.entered.Load() == 1 })
	h.SetQuality(QualitySmooth)
	close(src.block)
	eventually(t, "按新画质打开并出帧", func() bool {
		s := src.last.Load()
		return s != nil && s.quality == QualitySmooth && w.count() > 0
	})
	if src.opens.Load() != 2 {
		t.Fatalf("应打开 2 次，实际 %d", src.opens.Load())
	}
}

// 合并延后的关键帧请求在重新打开期间到期时，等打开完成后再请求，不能调用已关闭的旧采集。
func TestHubKeyframeDuringReopen(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "收到第一帧", func() bool { return w.count() > 0 })
	src.block = make(chan struct{})
	h.Keyframe("1") // 落在 keyframeGap 之内，延后执行
	h.SetQuality(QualitySmooth)
	time.Sleep(keyframeGap + 50*time.Millisecond)
	close(src.block)
	eventually(t, "新采集出帧", func() bool {
		s := src.last.Load()
		return s.quality == QualitySmooth && w.count() > 1
	})
}

// receives 等到 w 收到编码为 c 的帧：每次检查前请求一次关键帧，fake 只在关键帧时出帧。
func receives(t *testing.T, h *Hub, src *flakySource, w *countWriter, c Codec) {
	t.Helper()
	eventually(t, "收到 "+string(c)+" 的帧", func() bool {
		if s := src.last.Load(); s != nil && !s.closed.Load() && s.codec == c {
			s.Keyframe()
		}
		return w.lastMime() == string(c)
	})
	_ = h
}

// 所有观看者都能接收 AV1 时用 AV1；不支持的观看者进入时整路改用 H.264，离开后切回 AV1。
func TestHubAV1FollowsViewers(t *testing.T) {
	src := &flakySource{av1: true}
	h := NewHub(src)
	defer h.Close()
	a, b := &countWriter{}, &countWriter{}
	h.SetCodecs(a, []Codec{CodecAV1}, "")
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, a, CodecAV1)
	if c := h.Codec("1"); c != CodecAV1 {
		t.Fatalf("编码应为 AV1，实际 %q", c)
	}
	if err := h.Attach("1", b); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, a, CodecH264)
	receives(t, h, src, b, CodecH264)
	h.Detach("1", b)
	receives(t, h, src, a, CodecAV1)
	// 选“仅 H.264”：整路回到 H.264。
	h.SetCodecs(a, nil, "")
	receives(t, h, src, a, CodecH264)
}

// Host 没有硬件 AV1 编码器时，观看者都支持也只用 H.264。
func TestHubAV1NeedsEncoder(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecAV1}, "")
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, w, CodecH264)
	if n := src.opens.Load(); n != 1 {
		t.Fatalf("应只打开 1 次，实际 %d", n)
	}
}

// AV1 编码器打不开：马上改用 H.264 打开，通知一次，之后不再尝试 AV1。
func TestHubAV1OpenFallback(t *testing.T) {
	src := &flakySource{av1: true}
	src.av1Fails.Store(1)
	h := NewHub(src)
	defer h.Close()
	var fallbacks atomic.Int32
	h.OnFallback(func(Codec, error) { fallbacks.Add(1) })
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecAV1}, "")
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, w, CodecH264)
	eventually(t, "通知回落", func() bool { return fallbacks.Load() == 1 })
	// 新观看者进入、偏好变化都不会再打开 AV1。
	h.SetCodecs(w, nil, "")
	h.SetCodecs(w, []Codec{CodecAV1}, "")
	other := &countWriter{}
	h.SetCodecs(other, []Codec{CodecAV1}, "")
	if err := h.Attach("1", other); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, other, CodecH264)
	if c := h.Codec("1"); c != CodecH264 {
		t.Fatalf("编码应为 H.264，实际 %q", c)
	}
	if fallbacks.Load() != 1 {
		t.Fatalf("应只通知一次，实际 %d", fallbacks.Load())
	}
}

// AV1 编码器打开期间观看者离开：打开失败后不按原编码反复重开。
func TestHubAV1OpenFailsWithoutViewers(t *testing.T) {
	src := &flakySource{av1: true, block: make(chan struct{})}
	src.av1Fails.Store(1 << 20)
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecAV1}, "")
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	eventually(t, "开始打开", func() bool { return src.entered.Load() == 1 })
	h.Detach("1", w)
	close(src.block)
	time.Sleep(300 * time.Millisecond)
	if n := src.opens.Load(); n > 2 {
		t.Fatalf("没有观看者时打开了 %d 次", n)
	}
}

// AV1 编码器运行中出错：关掉这一路，改用 H.264 重新打开。旧采集之后的 Fail 不再起作用。
func TestHubAV1RuntimeFallback(t *testing.T) {
	src := &flakySource{av1: true}
	h := NewHub(src)
	defer h.Close()
	var fallbacks atomic.Int32
	h.OnFallback(func(Codec, error) { fallbacks.Add(1) })
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecAV1}, "")
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, w, CodecAV1)
	old := src.last.Load()
	old.fail(errors.New("device removed"))
	receives(t, h, src, w, CodecH264)
	if !old.closed.Load() {
		t.Fatal("出错的 AV1 采集没有关闭")
	}
	old.fail(errors.New("again"))
	time.Sleep(20 * time.Millisecond)
	eventually(t, "通知回落", func() bool { return fallbacks.Load() == 1 })
	if src.last.Load().codec != CodecH264 {
		t.Fatal("旧采集的 Fail 又触发了重新打开")
	}
}

// 采集打不开（锁屏、UAC）与编码无关：退避后按原来的编码重试，不停用 AV1。
func TestHubCaptureErrorKeepsCodec(t *testing.T) {
	shortRetry(t)
	src := &flakySource{av1: true, failErr: captureError(errors.New("access denied"))}
	src.fails.Store(3)
	h := NewHub(src)
	defer h.Close()
	var fallbacks atomic.Int32
	h.OnFallback(func(Codec, error) { fallbacks.Add(1) })
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecAV1}, "")
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, w, CodecAV1)
	if n := fallbacks.Load(); n != 0 {
		t.Fatalf("不应停用 AV1，通知了 %d 次", n)
	}
}

// 运行中采集中断，或 H.264 编码器出错：关掉这一路，退避后按原来的编码重新打开。
func TestHubReopensAfterCaptureStops(t *testing.T) {
	shortRetry(t)
	for _, tc := range []struct {
		codec Codec
		err   error
	}{
		{CodecAV1, captureError(errors.New("stream stopped"))},
		{CodecH264, captureError(errors.New("stream stopped"))},
		{CodecH264, errors.New("encoder failed")},
	} {
		src := &flakySource{av1: tc.codec == CodecAV1}
		h := NewHub(src)
		w := &countWriter{}
		h.SetCodecs(w, []Codec{CodecAV1}, "")
		if err := h.Attach("1", w); err != nil {
			t.Fatal(err)
		}
		receives(t, h, src, w, tc.codec)
		old := src.last.Load()
		old.fail(tc.err)
		eventually(t, "重新打开", func() bool { return src.last.Load() != old })
		receives(t, h, src, w, tc.codec)
		if !old.closed.Load() {
			t.Fatal("中断的采集没有关闭")
		}
		opens := src.opens.Load()
		old.fail(tc.err)
		time.Sleep(50 * time.Millisecond)
		if src.opens.Load() != opens {
			t.Fatal("旧采集的 Fail 又触发了重新打开")
		}
		h.Close()
	}
}
