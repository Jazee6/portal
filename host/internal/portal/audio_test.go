package portal

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/audio"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// fakeAudio 每 10 ms 输出一块正弦，记录打开次数。
type fakeAudio struct {
	opens atomic.Int32
	open  atomic.Int32
}

type fakeAudioCapture struct {
	f    *fakeAudio
	stop chan struct{}
	once sync.Once
}

func (f *fakeAudio) Open(out func([]float32, time.Time), _ func(error)) (audio.Capture, error) {
	f.opens.Add(1)
	f.open.Add(1)
	c := &fakeAudioCapture{f: f, stop: make(chan struct{})}
	go func() {
		t := time.NewTicker(10 * time.Millisecond)
		defer t.Stop()
		pcm := make([]float32, 480*audio.Channels)
		n := 0
		for {
			select {
			case <-c.stop:
				return
			case <-t.C:
			}
			for i := range 480 {
				v := float32(0.3 * math.Sin(2*math.Pi*440*float64(n+i)/audio.SampleRate))
				pcm[2*i], pcm[2*i+1] = v, v
			}
			n += 480
			out(pcm, time.Now())
		}
	}()
	return c, nil
}

func (c *fakeAudioCapture) Close() {
	c.once.Do(func() {
		close(c.stop)
		c.f.open.Add(-1)
	})
}

func startAudio(t *testing.T) (*host, *fakeSource, *fakeAudio) {
	t.Helper()
	fa := &fakeAudio{}
	h, src := startDesktop(t, func(c *Config) { c.Audio = fa })
	return h, src, fa
}

func (h *host) connectedAudio(name string) *sim {
	h.t.Helper()
	s := h.hub.connect()
	s.audio = true
	s.enter(h.link(), name)
	s.connectRTC()
	return s
}

func settingsChanged(s *sim) *portalv1.StreamSettingsChanged {
	s.t.Helper()
	return s.event("StreamSettingsChanged", func(e *portalv1.ControlEvent) bool { return e.GetStreamSettingsChanged() != nil }).GetStreamSettingsChanged()
}

// 观看 Desktop 时收到音频；静音后不再收到；Host 在 StreamSettingsChanged 里表明支持。
func TestAudioForwarded(t *testing.T) {
	h, _, fa := startAudio(t)
	a := h.connectedAudio("A")
	ev := settingsChanged(a)
	if !ev.GetAudio() || ev.GetSettings().GetAudioBitRate() != portalv1.AudioBitRate_AUDIO_BIT_RATE_96K {
		t.Fatalf("StreamSettingsChanged 应表明支持音频、上限 96 kbps：%v", ev)
	}
	if fa.opens.Load() != 0 {
		t.Fatal("没有观看时不应采集")
	}
	watch(t, a, "1")
	waitFor(t, "收到音频", func() bool { return a.audioRTP.Load() > 10 })
	waitFor(t, "TUI 状态为转发中", func() bool { return h.audioStatus() == AudioActive })
	r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetReceiveOptions{SetReceiveOptions: &portalv1.SetReceiveOptions{AudioMuted: true}}})
	if r.GetAck() == nil {
		t.Fatalf("SetReceiveOptions: %v", r)
	}
	time.Sleep(100 * time.Millisecond)
	n := a.audioRTP.Load()
	time.Sleep(300 * time.Millisecond)
	if m := a.audioRTP.Load(); m != n {
		t.Fatalf("静音后仍在收到音频：%d → %d", n, m)
	}
	a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetReceiveOptions{SetReceiveOptions: &portalv1.SetReceiveOptions{}}})
	waitFor(t, "取消静音后恢复", func() bool { return a.audioRTP.Load() > n+10 })
	if fa.opens.Load() != 1 {
		t.Errorf("短暂静音不应重新打开采集：%d 次", fa.opens.Load())
	}
}

// 旧版网页（没有 Hello.audio）：offer 里没有音频段，也不采集。
func TestAudioNeedsHello(t *testing.T) {
	h, _, fa := startAudio(t)
	a := h.connected("A")
	watch(t, a, "1")
	waitFor(t, "收到视频", func() bool { return a.rtp.Load() > 5 })
	time.Sleep(200 * time.Millisecond)
	if fa.opens.Load() != 0 || a.audioRTP.Load() != 0 {
		t.Fatalf("不应采集音频（opens %d, rtp %d）", fa.opens.Load(), a.audioRTP.Load())
	}
}

// 音频码率上限经 SetStreamSettings 修改，不重新开始画面采集；未指定表示不修改。
func TestAudioBitRate(t *testing.T) {
	h, src, _ := startAudio(t)
	a := h.connectedAudio("A")
	cur := settingsChanged(a).GetSettings()
	watch(t, a, "1")
	waitFor(t, "开始采集", func() bool { return src.opens.Load() == 1 })
	set := func(r portalv1.AudioBitRate) *portalv1.ControlResponse {
		s := proto.CloneOf(cur)
		s.AudioBitRate = r
		return a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetStreamSettings{SetStreamSettings: &portalv1.SetStreamSettings{Settings: s}}})
	}
	if r := set(portalv1.AudioBitRate_AUDIO_BIT_RATE_160K); r.GetAck() == nil {
		t.Fatalf("SetStreamSettings: %v", r)
	}
	if ev := settingsChanged(a); ev.GetSettings().GetAudioBitRate() != portalv1.AudioBitRate_AUDIO_BIT_RATE_160K {
		t.Fatalf("应推送新的上限：%v", ev)
	}
	if got := h.p.audio.Ceiling(); got != 160_000 {
		t.Fatalf("上限为 %d", got)
	}
	if r := set(portalv1.AudioBitRate_AUDIO_BIT_RATE_UNSPECIFIED); r.GetAck() == nil {
		t.Fatalf("SetStreamSettings: %v", r)
	}
	if got := h.p.audio.Ceiling(); got != 160_000 {
		t.Fatalf("未指定不应修改上限：%d", got)
	}
	if n := src.opens.Load(); n != 1 {
		t.Fatalf("改音频上限不应重新采集画面：打开 %d 次", n)
	}
	if r := set(portalv1.AudioBitRate(99)); r.GetError() == nil {
		t.Fatalf("未知取值应返回错误：%v", r)
	}
}

// 没有音频采集（--no-audio 或不支持）：网页不显示音频，也不加音频段。
func TestAudioDisabled(t *testing.T) {
	h, _ := startDesktop(t, nil)
	a := h.connectedAudio("A")
	if settingsChanged(a).GetAudio() {
		t.Fatal("不应表明支持音频")
	}
	if s := h.audioStatus(); s != AudioDisabled {
		t.Fatalf("状态应为已禁用：%v", s)
	}
}

func (h *host) audioStatus() AudioStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.view.Audio
}
