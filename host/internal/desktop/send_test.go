package desktop

import (
	"sync/atomic"
	"testing"

	"github.com/pion/webrtc/v4/pkg/media"
)

// stuckWriter 在 block 关闭之前卡在写入里，像 ICE restart 期间 TURN 拥塞的连接。
type stuckWriter struct {
	countWriter
	entered atomic.Bool
	block   chan struct{}
	// first 是解除之后写出的第一帧的内容。
	first atomic.Int32
	after atomic.Bool
}

func (w *stuckWriter) WriteFrame(mime string, s media.Sample) error {
	if w.after.Load() {
		w.first.CompareAndSwap(0, int32(s.Data[0]))
	}
	w.entered.Store(true)
	<-w.block
	w.after.Store(true)
	return w.countWriter.WriteFrame(mime, s)
}

// 一个观看者写不动时，其他观看者照常收到每一帧；它的队列有上限，恢复后从关键帧接着收。
func TestHubStuckViewer(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	good, stuck := &countWriter{}, &stuckWriter{block: make(chan struct{})}
	if err := h.Attach("1", good); err != nil {
		t.Fatal(err)
	}
	if err := h.Attach("1", stuck); err != nil {
		t.Fatal(err)
	}
	eventually(t, "两边都开始接收", func() bool { return good.count() > 0 && stuck.entered.Load() })
	s := src.last.Load()
	n := good.count()
	const frames = 10 * maxQueued
	for i := range frames {
		s.out(Sample{Data: []byte{2}})
		want := n + i + 1
		eventually(t, "正常的观看者收到这一帧", func() bool { return good.count() >= want })
	}
	h.mu.Lock()
	v := h.streams["1"].viewers[stuck]
	queued, dropped, waitKey := len(v.queue), v.dropped, v.waitKey
	h.mu.Unlock()
	if queued > maxQueued || !dropped || !waitKey {
		t.Fatalf("写不动的观看者：排队 %d 帧，dropped=%v waitKey=%v", queued, dropped, waitKey)
	}
	close(stuck.block)
	// flakyStream 的关键帧内容是 1：恢复后 Hub 主动要关键帧，不从中间的帧接着发。
	eventually(t, "恢复后收到关键帧", func() bool { return stuck.first.Load() != 0 })
	if got := stuck.first.Load(); got != 1 {
		t.Fatalf("恢复后的第一帧是 %d，应为关键帧", got)
	}
	flush(t, h)
	c := stuck.count()
	s.out(Sample{Data: []byte{2}})
	flush(t, h)
	if stuck.count() != c+1 {
		t.Fatal("恢复后应继续收到后面的帧")
	}
}

// 写不动的观看者离开后，它的写入返回时不再写剩下的帧，也不影响其他人。
func TestHubStuckViewerDetach(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	stuck := &stuckWriter{block: make(chan struct{})}
	if err := h.Attach("1", stuck); err != nil {
		t.Fatal(err)
	}
	eventually(t, "开始接收", stuck.entered.Load)
	h.mu.Lock()
	v := h.streams["1"].viewers[stuck]
	h.mu.Unlock()
	for range 5 {
		src.last.Load().out(Sample{Data: []byte{2}})
	}
	h.Detach("1", stuck)
	close(stuck.block)
	eventually(t, "发送结束", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !v.sending
	})
	if n := stuck.count(); n != 1 {
		t.Fatalf("离开后又写了 %d 帧", n-1)
	}
}
