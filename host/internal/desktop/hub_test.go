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
	// entered 在进入 Open 时递增（在等待 block 之前）。
	entered atomic.Int32
	fails   atomic.Int32
	opens   atomic.Int32
	block   chan struct{}
	last    atomic.Pointer[flakyStream]
}

func (f *flakySource) Displays() ([]Display, error) {
	return []Display{{ID: "1", Width: 2560, Height: 1600}}, nil
}

func (f *flakySource) Open(_ string, q Quality, out func(Sample)) (Stream, error) {
	f.entered.Add(1)
	if f.block != nil {
		<-f.block
	}
	f.opens.Add(1)
	if f.fails.Add(-1) >= 0 {
		return nil, errors.New("boom")
	}
	s := &flakyStream{out: out, quality: q}
	f.last.Store(s)
	return s, nil
}

type flakyStream struct {
	out     func(Sample)
	quality Quality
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
	mu sync.Mutex
	n  int
}

func (w *countWriter) WriteSample(media.Sample) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n++
	return nil
}

func (w *countWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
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
