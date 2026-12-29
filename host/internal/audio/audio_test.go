package audio

import (
	"errors"
	"math"
	"slices"
	"sync"
	"testing"
	"time"
)

// fakeSource 由测试手动送入样本。
type fakeSource struct {
	mu     sync.Mutex
	out    func([]float32, time.Time)
	fail   func(error)
	opens  int
	closes int
	err    error
	// block 非空时 Open 等它关闭才返回（模拟锁屏时 SCK 卡住）。
	block chan struct{}
}

func (s *fakeSource) Open(out func([]float32, time.Time), fail func(error)) (Capture, error) {
	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	s.opens++
	s.out, s.fail = out, fail
	return fakeCapture{s}, nil
}

type fakeCapture struct{ s *fakeSource }

func (c fakeCapture) Close() {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.closes++
	c.s.out = nil
}

func (s *fakeSource) counts() (opens, closes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens, s.closes
}

// waitStatus 等 Hub 的状态满足 ok（采集在后台打开）。
func waitStatus(t *testing.T, h *Hub, ok func(Status) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ok(h.Status()) {
		if time.Now().After(deadline) {
			t.Fatalf("状态一直是 %+v", h.Status())
		}
		time.Sleep(time.Millisecond)
	}
}

func active(s Status) bool { return s.Active }

// flush 等到排给各收听者的包都写完。
func flush(t *testing.T, h *Hub) {
	t.Helper()
	h.mu.Lock()
	ls := slices.Clone(h.listeners)
	h.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for _, l := range ls {
		for {
			l.mu.Lock()
			busy := l.active
			l.mu.Unlock()
			if !busy {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("排队的包一直没写完")
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func (s *fakeSource) push(pcm []float32, at time.Time) {
	s.mu.Lock()
	out := s.out
	s.mu.Unlock()
	if out != nil {
		out(pcm, at)
	}
}

type packet struct {
	pos  uint64
	size int
}

type fakeWriter struct {
	mu   sync.Mutex
	pkts []packet
}

func (w *fakeWriter) WritePacket(pos uint64, p []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pkts = append(w.pkts, packet{pos, len(p)})
	return nil
}

func (w *fakeWriter) got() []packet {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]packet(nil), w.pkts...)
}

// tone 返回 n 个样本（每声道）的立体声正弦，左右频率不同。
func tone(n int) []float32 {
	pcm := make([]float32, n*Channels)
	for i := range n {
		pcm[2*i] = float32(0.3 * math.Sin(2*math.Pi*440*float64(i)/SampleRate))
		pcm[2*i+1] = float32(0.3 * math.Sin(2*math.Pi*660*float64(i)/SampleRate))
	}
	return pcm
}

func at(h *Hub, samples uint64) time.Time {
	return h.epoch.Add(time.Duration(samples) * time.Second / SampleRate)
}

// 按 10 ms 一块送入：每两块编一帧，位置按 960 递增，从第一块的真实时间位置开始。
func TestHubEncodesFrames(t *testing.T) {
	src := &fakeSource{}
	h := NewHub(src, nil)
	defer h.Close()
	w := &fakeWriter{}
	h.SetListening(w, true)
	waitStatus(t, h, active)
	if opens, _ := src.counts(); opens != 1 {
		t.Fatalf("有收听者时应打开采集（opens %d）", opens)
	}
	base := uint64(SampleRate) // 1 秒处开始
	for i := range 10 {
		src.push(tone(480), at(h, base+uint64(i*480)))
	}
	flush(t, h)
	ps := w.got()
	if len(ps) != 5 {
		t.Fatalf("应编出 5 帧，得到 %d", len(ps))
	}
	for i, p := range ps {
		if p.pos != base+uint64(i*FrameSamples) {
			t.Errorf("第 %d 帧位置为 %d", i, p.pos)
		}
		if p.size <= 2 {
			t.Errorf("有声音的帧不应是 DTX：%d 字节", p.size)
		}
	}
}

// 采集停了一段（WASAPI 没有声音时不出数据）：补齐当前帧，之后从真实时间的位置继续；小的抖动不跳。
func TestHubResyncsAfterGap(t *testing.T) {
	src := &fakeSource{}
	h := NewHub(src, nil)
	defer h.Close()
	w := &fakeWriter{}
	h.SetListening(w, true)
	waitStatus(t, h, active)
	src.push(tone(1440), at(h, 0))       // 1.5 帧
	src.push(tone(960), at(h, 1440+480)) // 晚 10 ms，属于抖动：接着当前帧
	src.push(tone(960), at(h, 48000))    // 停了约 1 秒
	flush(t, h)
	ps := w.got()
	want := []uint64{0, 960, 1920, 48000}
	if len(ps) != len(want) {
		t.Fatalf("得到 %d 帧：%v", len(ps), ps)
	}
	for i, p := range ps {
		if p.pos != want[i] {
			t.Errorf("第 %d 帧位置为 %d，应为 %d", i, p.pos, want[i])
		}
	}
}

// 静音按 DTX 编码（1 字节的包），由音频轨决定不发送。
func TestHubDTX(t *testing.T) {
	src := &fakeSource{}
	h := NewHub(src, nil)
	defer h.Close()
	w := &fakeWriter{}
	h.SetListening(w, true)
	waitStatus(t, h, active)
	silence := make([]float32, FrameSamples*Channels)
	for i := range 50 {
		src.push(silence, at(h, uint64(i*FrameSamples)))
		flush(t, h)
	}
	small := 0
	for _, p := range w.got() {
		if p.size <= 2 {
			small++
		}
	}
	if small < 30 { // 开头几帧和每 20 帧一次的刷新不是 DTX
		t.Errorf("1 秒静音里只有 %d 个 DTX 包", small)
	}
}

// stuckWriter 在 block 关闭之前卡在写入里。
type stuckWriter struct {
	fakeWriter
	block chan struct{}
}

func (w *stuckWriter) WritePacket(pos uint64, p []byte) error {
	<-w.block
	return w.fakeWriter.WritePacket(pos, p)
}

// 一个收听者写不动时，其他收听者照常收到每一帧；它恢复后只收到最近的，位置仍递增。
func TestHubStuckListener(t *testing.T) {
	src := &fakeSource{}
	h := NewHub(src, nil)
	defer h.Close()
	good, stuck := &fakeWriter{}, &stuckWriter{block: make(chan struct{})}
	h.SetListening(stuck, true)
	h.SetListening(good, true)
	waitStatus(t, h, active)
	const frames = 4 * maxQueued
	for i := range frames {
		src.push(tone(FrameSamples), at(h, uint64(i*FrameSamples)))
		deadline := time.Now().Add(2 * time.Second)
		for len(good.got()) != i+1 {
			if time.Now().After(deadline) {
				t.Fatalf("正常的收听者只收到 %d 帧，应为 %d", len(good.got()), i+1)
			}
			time.Sleep(100 * time.Microsecond)
		}
	}
	close(stuck.block)
	flush(t, h)
	ps := stuck.got()
	if len(ps) == 0 || len(ps) > maxQueued+1 {
		t.Fatalf("恢复后收到 %d 帧，最多应为 %d", len(ps), maxQueued+1)
	}
	if last := ps[len(ps)-1].pos; last != uint64((frames-1)*FrameSamples) {
		t.Errorf("最后一帧位置为 %d", last)
	}
	for i := 1; i < len(ps); i++ {
		if ps[i].pos <= ps[i-1].pos {
			t.Errorf("位置没有递增：%v", ps)
		}
	}
}

// 最后一个收听者离开后过一会儿才关闭采集；期间回来不重新打开。
func TestHubIdleClose(t *testing.T) {
	src := &fakeSource{}
	h := NewHub(src, nil)
	defer h.Close()
	a, b := &fakeWriter{}, &fakeWriter{}
	h.SetListening(a, true)
	waitStatus(t, h, active)
	h.SetListening(b, true)
	h.SetListening(a, false)
	h.SetListening(b, false)
	h.SetListening(a, true)
	if opens, closes := src.counts(); opens != 1 || closes != 0 {
		t.Fatalf("opens %d closes %d", opens, closes)
	}
	h.SetListening(a, false)
	h.mu.Lock()
	idle := h.idle
	h.mu.Unlock()
	if idle == nil {
		t.Fatal("应安排延迟关闭")
	}
	h.closeIdle()
	if _, closes := src.counts(); closes != 1 || h.Status().Active || h.Rate() != 0 {
		t.Fatalf("应已关闭（closes %d）", closes)
	}
	src.push(tone(960), at(h, 0))
	if len(a.got()) != 0 {
		t.Error("关闭后不应再写出")
	}
}

// 打开失败时报告错误，下次有收听者时重试。
func TestHubOpenError(t *testing.T) {
	src := &fakeSource{err: errors.New("no device")}
	var got []Status
	h := NewHub(src, func(s Status) { got = append(got, s) })
	defer h.Close()
	w := &fakeWriter{}
	h.SetListening(w, true)
	waitStatus(t, h, func(s Status) bool { return s.Err != nil })
	h.mu.Lock()
	n := len(got)
	h.mu.Unlock()
	if n != 1 {
		t.Fatalf("应报告一次错误：%v", got)
	}
	src.mu.Lock()
	src.err = nil
	src.mu.Unlock()
	h.SetListening(w, false)
	h.SetListening(w, true)
	waitStatus(t, h, active)
}

// 打开失败后仍有收听者时自动重试；运行中断后也重新打开。相同的错误只通知一次。
func TestHubRetries(t *testing.T) {
	oldMin, oldMax := retryMin, retryMax
	retryMin, retryMax = 5*time.Millisecond, 10*time.Millisecond
	defer func() { retryMin, retryMax = oldMin, oldMax }()
	src := &fakeSource{err: errors.New("no device")}
	var mu sync.Mutex
	errs := 0
	h := NewHub(src, func(s Status) {
		mu.Lock()
		defer mu.Unlock()
		if s.Err != nil {
			errs++
		}
	})
	defer h.Close()
	w := &fakeWriter{}
	h.SetListening(w, true)
	time.Sleep(50 * time.Millisecond)
	src.mu.Lock()
	src.err = nil
	src.mu.Unlock()
	waitStatus(t, h, active)
	mu.Lock()
	if errs != 1 {
		t.Errorf("相同的错误通知了 %d 次", errs)
	}
	mu.Unlock()

	src.mu.Lock()
	fail := src.fail
	src.mu.Unlock()
	fail(errors.New("stream stopped"))
	waitStatus(t, h, func(s Status) bool { opens, closes := src.counts(); return s.Active && opens == 2 && closes == 1 })
	// 旧采集迟到的中断不影响新的。
	fail(errors.New("stream stopped"))
	time.Sleep(20 * time.Millisecond)
	if opens, _ := src.counts(); opens != 2 {
		t.Errorf("打开了 %d 次", opens)
	}

	// 没有收听者时不再重试。
	src.mu.Lock()
	src.err = errors.New("no device")
	fail = src.fail
	src.mu.Unlock()
	fail(errors.New("stream stopped"))
	waitStatus(t, h, func(s Status) bool { return s.Err != nil })
	h.SetListening(w, false)
	src.mu.Lock()
	src.err = nil
	src.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	if opens, _ := src.counts(); opens != 2 {
		t.Errorf("没有收听者时又打开了（%d 次）", opens)
	}
}

// 打开采集很慢（锁屏时 SCK 要等到超时）：SetListening 和其他方法不等它；打开期间收听者都走了，打开完成后直接关掉。
func TestHubSlowOpen(t *testing.T) {
	src := &fakeSource{block: make(chan struct{})}
	h := NewHub(src, nil)
	defer h.Close()
	w := &fakeWriter{}
	done := make(chan struct{})
	go func() {
		h.SetListening(w, true)
		_ = h.Status()
		_ = h.Rate()
		h.SetListening(w, false)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SetListening 等了正在打开的采集")
	}
	close(src.block)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if opens, closes := src.counts(); opens == 1 && closes == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("打开完成后应直接关掉")
		}
		time.Sleep(time.Millisecond)
	}
	if h.Status().Active {
		t.Error("没有收听者时不应是转发中")
	}
}

func TestRateFor(t *testing.T) {
	for _, c := range []struct{ ceiling, est, want int }{
		{96_000, 0, 96_000},
		{96_000, 20_000_000, 96_000},
		{160_000, 2_000_000, 125_000},
		{96_000, 1_000_000, 62_500},
		{96_000, 100_000, 32_000},
		{64_000, 300_000, 32_000},
	} {
		if got := RateFor(c.ceiling, c.est); got != c.want {
			t.Errorf("RateFor(%d, %d) = %d，应为 %d", c.ceiling, c.est, got, c.want)
		}
	}
}
