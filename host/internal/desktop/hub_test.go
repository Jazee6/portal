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
	fails atomic.Int32
	opens atomic.Int32
	block chan struct{}
	last  atomic.Pointer[flakyStream]
}

func (f *flakySource) Displays() ([]Display, error) { return []Display{{ID: "1"}}, nil }

func (f *flakySource) Open(_ string, out func(Sample)) (Stream, error) {
	if f.block != nil {
		<-f.block
	}
	f.opens.Add(1)
	if f.fails.Add(-1) >= 0 {
		return nil, errors.New("boom")
	}
	s := &flakyStream{out: out}
	f.last.Store(s)
	return s, nil
}

type flakyStream struct {
	out    func(Sample)
	closed atomic.Bool
}

func (s *flakyStream) Keyframe() { s.out(Sample{Data: []byte{1}, Keyframe: true}) }
func (s *flakyStream) Close()    { s.closed.Store(true) }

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
