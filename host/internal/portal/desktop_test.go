package portal

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// fakeSource 每 20 ms 输出一帧假的 H.264，记录打开次数与关键帧请求。
type fakeSource struct {
	// av1、hevc 为 true 时假装有硬件 AV1、HEVC Main 编码器；codecs 记录每次打开的编码。
	av1       atomic.Bool
	hevc      atomic.Bool
	codecs    []desktop.Codec
	opens     atomic.Int32
	keyframes atomic.Int32
	// rate 是最近一次 SetRate 的码率。
	rate atomic.Int64
	mu   sync.Mutex
	open int
	// cursors 是各显示器最近一次打开时的 StreamConfig.Cursor。
	cursors map[string]func(desktop.Cursor)
	// aux 为 true 时假装支持色度辅助码流；auxOn 是最近打开的 Stream 收到的 SetAux。
	aux   atomic.Bool
	auxOn atomic.Bool
	// hdr 为 true 时假装有 HEVC Main10 编码器、显示器都开着 HDR。
	hdr atomic.Bool
}

func (f *fakeSource) Displays() ([]desktop.Display, error) {
	return []desktop.Display{{ID: "1", Name: "Built-in", Width: 2560, Height: 1600, Primary: true}, {ID: "2", Width: 1920, Height: 1080}}, nil
}

type fakeStream struct {
	f    *fakeSource
	stop chan struct{}
	once sync.Once
	key  atomic.Bool
}

func (f *fakeSource) AV1() bool  { return f.av1.Load() }
func (f *fakeSource) HEVC() bool { return f.hevc.Load() }

func (f *fakeSource) Aux() bool { return f.aux.Load() }

func (f *fakeSource) HDR() bool                 { return f.hdr.Load() }
func (f *fakeSource) HDRDisplay(id string) bool { return f.hdr.Load() }

func (s *fakeStream) SetAux(on bool) { s.f.auxOn.Store(on) }

func (f *fakeSource) Open(id string, cfg desktop.StreamConfig, out func(desktop.Sample)) (desktop.Stream, error) {
	f.opens.Add(1)
	f.mu.Lock()
	f.codecs = append(f.codecs, cfg.Codec)
	f.open++
	if f.cursors == nil {
		f.cursors = map[string]func(desktop.Cursor){}
	}
	f.cursors[id] = cfg.Cursor
	f.mu.Unlock()
	s := &fakeStream{f: f, stop: make(chan struct{})}
	frame := []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x33}
	if cfg.Codec == desktop.CodecHEVC10 || cfg.Codec == desktop.CodecHEVC {
		frame = []byte{0, 0, 0, 1, 0x26, 0x01, 0xaf, 0x00, 0x10} // IDR_W_RADL
	}
	go func() {
		t := time.NewTicker(20 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				now := time.Now()
				out(desktop.Sample{Data: frame, Keyframe: s.key.Swap(false), Captured: now})
				if f.auxOn.Load() {
					out(desktop.Sample{Data: []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x33}, Keyframe: true, Captured: now.Add(time.Millisecond), Aux: true})
				}
			}
		}
	}()
	return s, nil
}

func (s *fakeStream) SetRate(bitRate, _ int) { s.f.rate.Store(int64(bitRate)) }

func (s *fakeStream) Keyframe() {
	s.f.keyframes.Add(1)
	s.key.Store(true)
}

func (s *fakeStream) Close() {
	s.once.Do(func() {
		close(s.stop)
		s.f.mu.Lock()
		s.f.open--
		s.f.mu.Unlock()
	})
}

func (f *fakeSource) openCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func startDesktop(t *testing.T, mod func(*Config)) (*host, *fakeSource) {
	t.Helper()
	src := &fakeSource{}
	return start(t, func(c *Config) {
		c.Capabilities = []portalv1.Capability{portalv1.Capability_CAPABILITY_DESKTOP, portalv1.Capability_CAPABILITY_FILES}
		c.Desktop = src
		if mod != nil {
			mod(c)
		}
	}), src
}

func (s *sim) driverChanged() *portalv1.DriverChanged {
	s.t.Helper()
	return s.event("DriverChanged", func(e *portalv1.ControlEvent) bool { return e.GetDriverChanged() != nil }).GetDriverChanged()
}

func watch(t *testing.T, s *sim, id string) *portalv1.ControlResponse {
	t.Helper()
	return s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_WatchDisplay{WatchDisplay: &portalv1.WatchDisplay{DisplayId: id}}})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("超时：" + what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDesktopWatch(t *testing.T) {
	h, src := startDesktop(t, nil)
	a := h.connected("Alice")

	r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ListDisplays{ListDisplays: &portalv1.ListDisplays{}}})
	if ds := r.GetDisplays().GetDisplays(); len(ds) != 2 || ds[0].GetId() != "1" || ds[0].GetWidth() != 2560 || !ds[0].GetPrimary() {
		t.Fatalf("ListDisplays: %v", r)
	}
	if r := watch(t, a, "1"); r.GetAck() == nil {
		t.Fatalf("WatchDisplay: %v", r)
	}
	waitFor(t, "收到视频 RTP", func() bool { return a.rtp.Load() > 5 })
	if src.keyframes.Load() == 0 {
		t.Fatal("开始观看时应请求关键帧")
	}

	// 第二个观看者共享同一路采集。View 等级也能观看。
	h.p.cfg.Access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW
	b := h.connected("Bob")
	if r := watch(t, b, "1"); r.GetAck() == nil {
		t.Fatalf("View 观看：%v", r)
	}
	waitFor(t, "Bob 收到视频 RTP", func() bool { return b.rtp.Load() > 5 })
	if n := src.opens.Load(); n != 1 {
		t.Fatalf("同一显示器应只打开一次采集，实际 %d", n)
	}

	// 切换显示器不需要重新协商；两人都离开后停止采集。
	if r := watch(t, a, "2"); r.GetAck() == nil {
		t.Fatalf("切换显示器：%v", r)
	}
	before := a.rtp.Load()
	waitFor(t, "切换后继续收到 RTP", func() bool { return a.rtp.Load() > before+5 })
	watch(t, a, "")
	_ = b.pc.Close()
	waitFor(t, "无人观看后停止采集", func() bool { return src.openCount() == 0 })
}

// 延迟测量：观看后能取到视频时钟映射与 Host 内耗时。
// 停止观看再观看：沿用已知的带宽估计，不从档位码率重新开始（审计 M-20）。
func TestRewatchKeepsEstimate(t *testing.T) {
	h, src := startDesktop(t, nil)
	a := h.connected("Alice")
	a.driverChanged()
	watch(t, a, "1")
	waitFor(t, "按档位码率打开", func() bool { return src.rate.Load() > 0 })
	h.p.post(func() { h.p.onBandwidth(h.p.controllers[a.id], 1_000_000) })
	watch(t, a, "")
	waitFor(t, "停止采集", func() bool { return src.openCount() == 0 })
	src.rate.Store(0)
	watch(t, a, "1")
	waitFor(t, "按已知的估计编码", func() bool { return src.rate.Load() == 900_000 })
}

func TestVideoTiming(t *testing.T) {
	h, _ := startDesktop(t, nil)
	a := h.connected("Alice")
	timing := func() *portalv1.VideoTiming {
		r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_GetVideoTiming{GetVideoTiming: &portalv1.GetVideoTiming{}}})
		if r.GetVideoTiming() == nil {
			t.Fatalf("GetVideoTiming: %v", r)
		}
		return r.GetVideoTiming()
	}
	if v := timing(); v.GetHasClock() || v.GetHostTimeUs() == 0 {
		t.Fatalf("没观看时：%v", v)
	}
	if r := watch(t, a, "1"); r.GetAck() == nil {
		t.Fatalf("WatchDisplay: %v", r)
	}
	waitFor(t, "收到视频 RTP", func() bool { return a.rtp.Load() > 5 })
	v := timing()
	if !v.GetHasClock() || v.GetSend().GetFrames() == 0 {
		t.Fatalf("观看后：%v", v)
	}
	if d := v.GetHostTimeUs() - v.GetCapturedUs(); d < 0 || d > 5_000_000 {
		t.Fatalf("采集时刻 %d 与 Host 时刻 %d 相差 %d µs", v.GetCapturedUs(), v.GetHostTimeUs(), d)
	}
}

// 浏览器协商不出 H.264 时视频段被拒绝，control、Shell、Files 仍要可用。
func TestDesktopWithoutH264(t *testing.T) {
	h, _ := startDesktop(t, nil)
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		PayloadType:        96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	s := h.hub.connect()
	s.api = webrtc.NewAPI(webrtc.WithMediaEngine(m))
	s.enter(h.link(), "Alice")
	s.connectRTC()
	h.wait("P2P 已连接", func(v View) bool { return len(v.Controllers) == 1 && v.Controllers[0].Connected })
	r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ListDisplays{ListDisplays: &portalv1.ListDisplays{}}})
	if len(r.GetDisplays().GetDisplays()) != 2 {
		t.Fatalf("ListDisplays: %v", r)
	}
	if r := watch(t, s, "1"); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_CAPABILITY_DISABLED {
		t.Fatalf("没有视频段时观看：%v", r)
	}
}

func TestDesktopDisabled(t *testing.T) {
	h := start(t, nil)
	a := h.connected("Alice")
	r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ListDisplays{ListDisplays: &portalv1.ListDisplays{}}})
	if r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_CAPABILITY_DISABLED {
		t.Fatalf("Desktop 未开放：%v", r)
	}
}

func TestDriverArbitration(t *testing.T) {
	h, _ := startDesktop(t, nil)
	a := h.connected("Alice")
	if d := a.driverChanged(); !d.GetYou() || d.GetDriverDisplayName() != "Alice" {
		t.Fatalf("第一个 Full 应自动成为 Driver：%v", d)
	}
	b := h.connected("Bob")
	if d := b.driverChanged(); d.GetYou() || !d.GetHasDriver() || d.GetDriverDisplayName() != "Alice" {
		t.Fatalf("Bob 看到的 Driver：%v", d)
	}
	h.wait("TUI 显示 Driver", func(v View) bool {
		return len(v.Controllers) == 2 && v.Controllers[0].Driver && !v.Controllers[1].Driver
	})

	// Bob 申请，Alice 收到申请后让给 Bob。
	if r := b.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_RequestDriver{RequestDriver: &portalv1.RequestDriver{}}}); r.GetAck() == nil {
		t.Fatalf("RequestDriver: %v", r)
	}
	req := a.event("DriverRequested", func(e *portalv1.ControlEvent) bool { return e.GetDriverRequested() != nil }).GetDriverRequested()
	if req.GetControllerId() != b.id || req.GetDisplayName() != "Bob" {
		t.Fatalf("DriverRequested: %v", req)
	}
	// 申请同时提交给 Host 终端。
	h.wait("Host 看到 Bob 的申请", func(v View) bool { return len(v.Controllers) == 2 && v.Controllers[1].DriverRequested })
	// 不是 Driver 不能让出。
	if r := b.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ReleaseDriver{ReleaseDriver: &portalv1.ReleaseDriver{}}}); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("非 Driver 让出：%v", r)
	}
	if r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ReleaseDriver{ReleaseDriver: &portalv1.ReleaseDriver{ToControllerId: b.id}}}); r.GetAck() == nil {
		t.Fatalf("ReleaseDriver: %v", r)
	}
	if d := b.driverChanged(); !d.GetYou() {
		t.Fatalf("Bob 应成为 Driver：%v", d)
	}
	if d := a.driverChanged(); d.GetYou() || d.GetDriverDisplayName() != "Bob" {
		t.Fatalf("Alice 看到的 Driver：%v", d)
	}

	h.wait("交出后申请清空", func(v View) bool { return !v.Controllers[1].DriverRequested && v.Controllers[1].Driver })

	// Host 收回并锁定：申请不再立即生效，只能由 Host 分配。
	h.p.ToggleDriverLock()
	if d := a.driverChanged(); d.GetHasDriver() || !d.GetHostLocked() {
		t.Fatalf("收回后应锁定且没有 Driver：%v", d)
	}
	b.driverChanged()
	a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_RequestDriver{RequestDriver: &portalv1.RequestDriver{}}})
	h.wait("Host 看到 Alice 的申请", func(v View) bool {
		return v.DriverLocked && v.Controllers[0].DriverRequested && !v.Controllers[0].Driver
	})
	h.p.GrantDriver(a.id)
	if d := a.driverChanged(); !d.GetYou() || d.GetHostLocked() {
		t.Fatalf("Host 分配后 Alice 应成为 Driver 并解除锁定：%v", d)
	}
	b.driverChanged()

	// 解除锁定后，没有 Driver 时申请立即生效。
	h.p.ToggleDriverLock()
	a.driverChanged()
	b.driverChanged()
	h.p.ToggleDriverLock()
	a.driverChanged()
	b.driverChanged()
	b.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_RequestDriver{RequestDriver: &portalv1.RequestDriver{}}})
	if d := b.driverChanged(); !d.GetYou() {
		t.Fatalf("未锁定且没有 Driver 时申请应立即生效：%v", d)
	}
	a.driverChanged()
	h.p.GrantDriver(a.id)
	a.driverChanged()
	b.driverChanged()

	// 降为 View 时失去 Driver，且不能再申请。
	h.p.ToggleAccess(a.id)
	if d := b.driverChanged(); d.GetHasDriver() {
		t.Fatalf("Driver 降为 View 后应释放：%v", d)
	}
	if r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_RequestDriver{RequestDriver: &portalv1.RequestDriver{}}}); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("View 申请 Driver：%v", r)
	}
}

func TestDriverSurvivesResume(t *testing.T) {
	h, _ := startDesktop(t, nil)
	link := h.link()
	a := h.hub.connect()
	adm := a.enter(link, "Alice")
	a.connectRTC()
	a.driverChanged()
	b := h.connected("Bob")
	b.driverChanged()

	// Alice 刷新：断开后凭 resumeToken 续连，仍是 Driver。
	_ = a.pc.Close()
	h.wait("Alice 断开", func(v View) bool { return len(v.Controllers) == 1 })
	a2 := h.hub.connect()
	if r := a2.hello(linkKey(t, link), "Alice", adm.GetResumeToken()); r.GetAck() == nil {
		t.Fatalf("续连：%v", r)
	}
	a2.admitted()
	a2.connectRTC()
	if d := a2.driverChanged(); !d.GetYou() {
		t.Fatalf("续连后应仍是 Driver：%v", d)
	}
}

func TestDriverReleasedAfterGrace(t *testing.T) {
	h, _ := startDesktop(t, func(c *Config) { c.DriverGrace = 200 * time.Millisecond })
	a := h.connected("Alice")
	a.driverChanged()
	b := h.connected("Bob")
	b.driverChanged()
	_ = a.pc.Close()
	if d := b.driverChanged(); d.GetHasDriver() {
		t.Fatalf("Driver 断开超过宽限后应释放：%v", d)
	}
}

func TestKickedDriverReleasedImmediately(t *testing.T) {
	h, _ := startDesktop(t, nil)
	a := h.connected("Alice")
	a.driverChanged()
	b := h.connected("Bob")
	b.driverChanged()
	h.p.Kick(a.id)
	if d := b.driverChanged(); d.GetHasDriver() {
		t.Fatalf("Driver 被踢出后应立即释放：%v", d)
	}
}

func (s *sim) qualityChanged() portalv1.Quality {
	s.t.Helper()
	return s.event("QualityChanged", func(e *portalv1.ControlEvent) bool { return e.GetQualityChanged() != nil }).GetQualityChanged().GetQuality()
}

// 只有 Driver 能改画质；改后正在观看的显示器重新采集，所有 Controller 收到 QualityChanged。
func TestSetQuality(t *testing.T) {
	h, src := startDesktop(t, nil)
	a := h.connected("Alice")
	if q := a.qualityChanged(); q != portalv1.Quality_QUALITY_AUTO {
		t.Fatalf("初始画质：%v", q)
	}
	b := h.connected("Bob")
	if q := b.qualityChanged(); q != portalv1.Quality_QUALITY_AUTO {
		t.Fatalf("Bob 看到的初始画质：%v", q)
	}
	if r := watch(t, a, "1"); r.GetAck() == nil {
		t.Fatalf("WatchDisplay: %v", r)
	}
	waitFor(t, "收到视频 RTP", func() bool { return a.rtp.Load() > 5 })

	set := func(s *sim, q portalv1.Quality) *portalv1.ControlResponse {
		return s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetQuality{SetQuality: &portalv1.SetQuality{Quality: q}}})
	}
	if r := set(b, portalv1.Quality_QUALITY_SMOOTH); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("非 Driver 改画质：%v", r)
	}
	if r := set(a, portalv1.Quality(99)); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("未知画质：%v", r)
	}
	if r := set(a, portalv1.Quality_QUALITY_NATIVE); r.GetAck() == nil {
		t.Fatalf("SetQuality: %v", r)
	}
	if q := a.qualityChanged(); q != portalv1.Quality_QUALITY_NATIVE {
		t.Fatalf("Alice 收到的画质：%v", q)
	}
	if q := b.qualityChanged(); q != portalv1.Quality_QUALITY_NATIVE {
		t.Fatalf("Bob 收到的画质：%v", q)
	}
	waitFor(t, "按新画质重新采集", func() bool { return src.opens.Load() == 2 && src.openCount() == 1 })
	before := a.rtp.Load()
	waitFor(t, "重新采集后继续收到 RTP", func() bool { return a.rtp.Load() > before+5 })
}

func (s *sim) settingsChanged() *portalv1.StreamSettings {
	s.t.Helper()
	return s.event("StreamSettingsChanged", func(e *portalv1.ControlEvent) bool { return e.GetStreamSettingsChanged() != nil }).GetStreamSettingsChanged().GetSettings()
}

// 只有 Driver 能改编码侧单项；改后所有 Controller 收到 StreamSettingsChanged，正在观看的显示器重新采集。接收侧单项谁都能设。
func TestSetStreamSettings(t *testing.T) {
	h, src := startDesktop(t, nil)
	a := h.connected("Alice")
	if s := a.settingsChanged(); s.GetFrameRateCap() != portalv1.FrameRateCap_FRAME_RATE_CAP_STANDARD || s.GetEncodeBuffer() != portalv1.EncodeBuffer_ENCODE_BUFFER_DEFAULT {
		t.Fatalf("初始设置：%v", s)
	}
	b := h.connected("Bob")
	b.settingsChanged()
	if r := watch(t, a, "1"); r.GetAck() == nil {
		t.Fatalf("WatchDisplay: %v", r)
	}
	waitFor(t, "收到视频 RTP", func() bool { return a.rtp.Load() > 5 })

	low := &portalv1.StreamSettings{FrameRateCap: portalv1.FrameRateCap_FRAME_RATE_CAP_HIGH, EncodeBuffer: portalv1.EncodeBuffer_ENCODE_BUFFER_ONE_FRAME}
	set := func(s *sim, v *portalv1.StreamSettings) *portalv1.ControlResponse {
		return s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetStreamSettings{SetStreamSettings: &portalv1.SetStreamSettings{Settings: v}}})
	}
	if r := set(b, low); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("非 Driver 改设置：%v", r)
	}
	if r := set(a, &portalv1.StreamSettings{FrameRateCap: portalv1.FrameRateCap(99)}); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("未知取值：%v", r)
	}
	if r := set(a, low); r.GetAck() == nil {
		t.Fatalf("SetStreamSettings: %v", r)
	}
	for _, s := range []*sim{a, b} {
		if got := s.settingsChanged(); got.GetFrameRateCap() != low.GetFrameRateCap() || got.GetEncodeBuffer() != low.GetEncodeBuffer() {
			t.Fatalf("收到的设置：%v", got)
		}
	}
	waitFor(t, "按新设置重新采集", func() bool { return src.opens.Load() == 2 && src.openCount() == 1 })
	if s := h.p.desktop.Settings(); !s.HighFrameRate || s.Buffer != desktop.BufferOneFrame {
		t.Fatalf("Hub 的设置：%+v", s)
	}

	for _, s := range []*sim{a, b} {
		r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetReceiveOptions{SetReceiveOptions: &portalv1.SetReceiveOptions{LowLatencyJitterBuffer: true}}})
		if r.GetAck() == nil {
			t.Fatalf("SetReceiveOptions: %v", r)
		}
	}
}

// 高画质的单项经 SetStreamSettings 往返；Host 在 StreamSettingsChanged 里表明支持；未知取值返回 INVALID_ARGUMENT。
func TestSetStreamSettingsHighQuality(t *testing.T) {
	h, _ := startDesktop(t, nil)
	a := h.connected("Alice")
	ev := a.event("StreamSettingsChanged", func(e *portalv1.ControlEvent) bool { return e.GetStreamSettingsChanged() != nil }).GetStreamSettingsChanged()
	if !ev.GetHighQuality() || ev.GetSettings().GetBitRateCap() != portalv1.BitRateCap_BIT_RATE_CAP_STANDARD || ev.GetSettings().GetDegradation() != portalv1.Degradation_DEGRADATION_STANDARD {
		t.Fatalf("初始推送：%v", ev)
	}
	if r := watch(t, a, "1"); r.GetAck() == nil {
		t.Fatalf("WatchDisplay: %v", r)
	}
	set := func(v *portalv1.StreamSettings) *portalv1.ControlResponse {
		return a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetStreamSettings{SetStreamSettings: &portalv1.SetStreamSettings{Settings: v}}})
	}
	for _, bad := range []*portalv1.StreamSettings{{EncodeBuffer: portalv1.EncodeBuffer(99)}, {BitRateCap: portalv1.BitRateCap(99)}, {Degradation: portalv1.Degradation(99)}} {
		if r := set(bad); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
			t.Fatalf("未知取值 %v：%v", bad, r)
		}
	}
	hq := &portalv1.StreamSettings{FrameRateCap: portalv1.FrameRateCap_FRAME_RATE_CAP_STANDARD, EncodeBuffer: portalv1.EncodeBuffer_ENCODE_BUFFER_HALF_SECOND,
		BitRateCap: portalv1.BitRateCap_BIT_RATE_CAP_DOUBLE, Degradation: portalv1.Degradation_DEGRADATION_KEEP_RESOLUTION}
	if r := set(hq); r.GetAck() == nil {
		t.Fatalf("SetStreamSettings: %v", r)
	}
	if got := a.settingsChanged(); got.GetEncodeBuffer() != hq.GetEncodeBuffer() || got.GetBitRateCap() != hq.GetBitRateCap() || got.GetDegradation() != hq.GetDegradation() {
		t.Fatalf("收到的设置：%v", got)
	}
	if s := h.p.desktop.Settings(); s != (desktop.StreamSettings{Buffer: desktop.BufferHalfSecond, HighBitRate: true, KeepResolution: true}) {
		t.Fatalf("Hub 的设置：%+v", s)
	}
}

func (f *fakeSource) lastCodec() desktop.Codec {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.codecs) == 0 {
		return ""
	}
	return f.codecs[len(f.codecs)-1]
}

func setCodecs(t *testing.T, s *sim, codecs ...portalv1.VideoCodec) {
	t.Helper()
	if r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetVideoCodecs{SetVideoCodecs: &portalv1.SetVideoCodecs{Codecs: codecs}}}); r.GetAck() == nil {
		t.Fatalf("SetVideoCodecs: %v", r)
	}
}

func setPreferred(t *testing.T, s *sim, preferred portalv1.VideoCodec, codecs ...portalv1.VideoCodec) {
	t.Helper()
	if r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetVideoCodecs{SetVideoCodecs: &portalv1.SetVideoCodecs{Codecs: codecs, Preferred: preferred}}}); r.GetAck() == nil {
		t.Fatalf("SetVideoCodecs: %v", r)
	}
}

// SDR 的 HEVC（ADR-0012）：默认 AV1 优先；Driver 选“HEVC 优先”时用 HEVC，其他观看者的偏好不起作用；
// 任一观看者选“仅 H.264”时整路用 H.264。模拟浏览器（Pion 默认编码表）的 H265 没有 fmtp，按 profile-id=1 协商出 Main。
func TestDesktopHEVC(t *testing.T) {
	h, src := startDesktop(t, nil)
	src.av1.Store(true)
	src.hevc.Store(true)
	both := []portalv1.VideoCodec{portalv1.VideoCodec_VIDEO_CODEC_AV1, portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN}
	a := h.connected("Alice") // 第一个 Full，成为 Driver
	setPreferred(t, a, portalv1.VideoCodec_VIDEO_CODEC_UNSPECIFIED, both...)
	watch(t, a, "1")
	waitFor(t, "默认按 AV1 打开", func() bool { return src.lastCodec() == desktop.CodecAV1 })

	b := h.connected("Bob")
	setPreferred(t, b, portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN, both...)
	watch(t, b, "1")
	time.Sleep(100 * time.Millisecond)
	if c := src.lastCodec(); c != desktop.CodecAV1 {
		t.Fatalf("非 Driver 的偏好不应起作用，实际 %q", c)
	}

	setPreferred(t, a, portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN, both...)
	waitFor(t, "Driver 选 HEVC 优先", func() bool { return src.lastCodec() == desktop.CodecHEVC })
	before := b.rtp.Load()
	waitFor(t, "Bob 收到 HEVC 的 RTP", func() bool { return b.rtp.Load() > before+5 })

	setCodecs(t, b) // Bob 选“仅 H.264”
	waitFor(t, "仅 H.264", func() bool { return src.lastCodec() == desktop.CodecH264 })
}

// 显示器的所有观看者都上报能接收 AV1 时用 AV1；没有上报的观看者（旧版网页）进入时整路改用 H.264，离开后切回。
func TestDesktopAV1(t *testing.T) {
	h, src := startDesktop(t, nil)
	src.av1.Store(true)
	a := h.connected("Alice")
	setCodecs(t, a, portalv1.VideoCodec_VIDEO_CODEC_AV1)
	watch(t, a, "1")
	waitFor(t, "按 AV1 打开", func() bool { return src.lastCodec() == desktop.CodecAV1 })
	waitFor(t, "收到视频 RTP", func() bool { return a.rtp.Load() > 5 })

	b := h.connected("Bob")
	watch(t, b, "1")
	waitFor(t, "Bob 进入后改用 H.264", func() bool { return src.lastCodec() == desktop.CodecH264 })
	before := b.rtp.Load()
	waitFor(t, "Bob 收到视频 RTP", func() bool { return b.rtp.Load() > before+5 })

	_ = b.pc.Close()
	waitFor(t, "Bob 离开后切回 AV1", func() bool { return src.lastCodec() == desktop.CodecAV1 })
	// 选“仅 H.264”时重新上报，不再列出 AV1。
	setCodecs(t, a)
	waitFor(t, "仅 H.264", func() bool { return src.lastCodec() == desktop.CodecH264 })
}

// 浏览器的 answer 里没有 AV1 时，即使上报了 AV1 也只用 H.264。
func TestDesktopAV1NotNegotiated(t *testing.T) {
	h, src := startDesktop(t, nil)
	src.av1.Store(true)
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
		PayloadType:        106,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	s := h.hub.connect()
	s.api = webrtc.NewAPI(webrtc.WithMediaEngine(m))
	s.enter(h.link(), "Alice")
	s.connectRTC()
	h.wait("P2P 已连接", func(v View) bool { return len(v.Controllers) == 1 && v.Controllers[0].Connected })
	setCodecs(t, s, portalv1.VideoCodec_VIDEO_CODEC_AV1)
	watch(t, s, "1")
	waitFor(t, "收到视频 RTP", func() bool { return s.rtp.Load() > 5 })
	if c := src.lastCodec(); c != desktop.CodecH264 {
		t.Fatalf("没有协商出 AV1 时应用 H.264，实际 %q", c)
	}
}

// 接收路径 B：Host 推送支持信号；选了这条路径的 Controller 的 PLI 被忽略，关键帧只经 RequestKeyframe 请求。
// 换了 P2P 连接（续连）后按默认处理。
func TestWebCodecsReceive(t *testing.T) {
	h, src := startDesktop(t, nil)
	a := h.connected("Alice")
	if e := a.event("StreamSettingsChanged", func(e *portalv1.ControlEvent) bool { return e.GetStreamSettingsChanged() != nil }); !e.GetStreamSettingsChanged().GetWebcodecsReceive() {
		t.Fatalf("StreamSettingsChanged 应带 webcodecs_receive：%v", e)
	}
	if r := watch(t, a, "1"); r.GetAck() == nil {
		t.Fatalf("WatchDisplay: %v", r)
	}
	waitFor(t, "收到视频 RTP", func() bool { return a.rtp.Load() > 5 && a.videoSSRC.Load() != 0 })
	pli := func() {
		t.Helper()
		if err := a.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: a.videoSSRC.Load()}}); err != nil {
			t.Fatal(err)
		}
	}
	// 等开始观看时的关键帧请求（含合并延后的）都执行完。
	settle := func() int32 {
		time.Sleep(2 * keyframeSettle)
		return src.keyframes.Load()
	}

	before := settle()
	pli()
	waitFor(t, "默认路径下 PLI 触发关键帧", func() bool { return src.keyframes.Load() > before })

	r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetReceiveOptions{SetReceiveOptions: &portalv1.SetReceiveOptions{Webcodecs: true}}})
	if r.GetAck() == nil {
		t.Fatalf("SetReceiveOptions: %v", r)
	}
	before = settle()
	pli()
	pli()
	if got := settle(); got != before {
		t.Fatalf("路径 B 下 PLI 不应触发关键帧：%d → %d", before, got)
	}
	if r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_RequestKeyframe{RequestKeyframe: &portalv1.RequestKeyframe{}}}); r.GetAck() == nil {
		t.Fatalf("RequestKeyframe: %v", r)
	}
	waitFor(t, "RequestKeyframe 触发关键帧", func() bool { return src.keyframes.Load() > before })

	// 关掉路径 B 后 PLI 恢复生效。
	r = a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetReceiveOptions{SetReceiveOptions: &portalv1.SetReceiveOptions{}}})
	if r.GetAck() == nil {
		t.Fatalf("SetReceiveOptions: %v", r)
	}
	before = settle()
	pli()
	waitFor(t, "关掉路径 B 后 PLI 触发关键帧", func() bool { return src.keyframes.Load() > before })
}

// keyframeSettle 不短于 Hub 合并关键帧请求的间隔（desktop.keyframeGap，250 ms）。
const keyframeSettle = 300 * time.Millisecond

// 色度辅助码流：Hello.aux_video 的观看者多一个视频段；开了 4:4:4、走接收路径 B 时，辅助帧写进这条辅助轨，不进主视频轨。
func TestDesktopChroma444(t *testing.T) {
	h, src := startDesktop(t, nil)
	src.aux.Store(true)
	a := h.connectedWith("Alice", true)
	ev := a.event("StreamSettingsChanged", func(e *portalv1.ControlEvent) bool { return e.GetStreamSettingsChanged() != nil }).GetStreamSettingsChanged()
	if !ev.GetChroma444() || ev.GetSettings().GetChroma444() {
		t.Fatalf("初始推送：%v", ev)
	}
	if n := len(a.pc.GetTransceivers()); n != 2 {
		t.Fatalf("aux_video 的观看者有 %d 个 transceiver，应为 2", n)
	}
	old := h.connected("Bob")
	if n := len(old.pc.GetTransceivers()); n != 1 {
		t.Fatalf("旧版网页有 %d 个 transceiver，应为 1", n)
	}
	watch(t, a, "1")
	watch(t, old, "1")
	set := &portalv1.StreamSettings{Chroma444: true}
	if r := a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetStreamSettings{SetStreamSettings: &portalv1.SetStreamSettings{Settings: set}}}); r.GetAck() == nil {
		t.Fatalf("SetStreamSettings: %v", r)
	}
	if got := a.settingsChanged(); !got.GetChroma444() {
		t.Fatalf("收到的设置：%v", got)
	}
	if !h.p.desktop.Settings().Chroma444 {
		t.Fatal("Hub 没有开 4:4:4")
	}
	// 还没走接收路径 B：不编辅助码流。
	time.Sleep(100 * time.Millisecond)
	if src.auxOn.Load() || a.auxRTP.Load() != 0 {
		t.Fatal("没走接收路径 B 时不应编辅助码流")
	}
	recv := func(s *sim, on bool) {
		t.Helper()
		if r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetReceiveOptions{SetReceiveOptions: &portalv1.SetReceiveOptions{Webcodecs: on}}}); r.GetAck() == nil {
			t.Fatalf("SetReceiveOptions: %v", r)
		}
	}
	// 旧版网页走接收路径 B：没有辅助视频段，也不开。
	recv(old, true)
	time.Sleep(100 * time.Millisecond)
	if src.auxOn.Load() {
		t.Fatal("没有辅助视频段的观看者不应打开辅助码流")
	}
	recv(a, true)
	waitFor(t, "打开辅助码流", src.auxOn.Load)
	waitFor(t, "辅助轨收到 RTP", func() bool { return a.auxRTP.Load() > 3 })
	if old.auxRTP.Load() != 0 {
		t.Fatal("旧版网页不应收到辅助帧")
	}
	recv(a, false)
	waitFor(t, "关掉辅助码流", func() bool { return !src.auxOn.Load() })
}

// HDR：Host 推送是否支持；打开 HDR 后，上报了 H265_MAIN10、answer 里也有 H265 的观看者看到 HEVC。
// 只上报不协商（或协商了不上报，如旧版网页）都维持 SDR。
func TestDesktopHDR(t *testing.T) {
	h, src := startDesktop(t, nil)
	src.hdr.Store(true)
	m := &webrtc.MediaEngine{}
	for _, c := range []webrtc.RTPCodecParameters{
		{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, PayloadType: 106},
		{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH265, ClockRate: 90000, SDPFmtpLine: "level-id=180;profile-id=2;tier-flag=0;tx-mode=SRST"}, PayloadType: 49},
	} {
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeVideo); err != nil {
			t.Fatal(err)
		}
	}
	s := h.hub.connect()
	s.api = webrtc.NewAPI(webrtc.WithMediaEngine(m))
	s.enter(h.link(), "Alice")
	s.connectRTC()
	h.wait("P2P 已连接", func(v View) bool { return len(v.Controllers) == 1 && v.Controllers[0].Connected })
	ev := s.event("StreamSettingsChanged", func(e *portalv1.ControlEvent) bool { return e.GetStreamSettingsChanged() != nil }).GetStreamSettingsChanged()
	if !ev.GetHdr() || ev.GetSettings().GetHdr() {
		t.Fatalf("初始推送：%v", ev)
	}
	// 协商出了 H265 但还没上报（旧版网页的情形）：开 HDR 也用 H.264。
	watch(t, s, "1")
	if r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_SetStreamSettings{SetStreamSettings: &portalv1.SetStreamSettings{Settings: &portalv1.StreamSettings{Hdr: true}}}}); r.GetAck() == nil {
		t.Fatalf("SetStreamSettings: %v", r)
	}
	if got := s.settingsChanged(); !got.GetHdr() {
		t.Fatalf("收到的设置：%v", got)
	}
	waitFor(t, "收到视频 RTP", func() bool { return s.rtp.Load() > 5 })
	if c := src.lastCodec(); c != desktop.CodecH264 {
		t.Fatalf("没上报 H265 时应用 H.264，实际 %q", c)
	}
	setCodecs(t, s, portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN10)
	waitFor(t, "按 H265 打开", func() bool { return src.lastCodec() == desktop.CodecHEVC10 })
	// Host 告诉网页 HDR 是否真的生效：能力都有但没用上时，网页据此改用 4:4:4。
	hdrActive := func(want bool) {
		t.Helper()
		s.event("HDR 生效状态", func(e *portalv1.ControlEvent) bool {
			m := e.GetStreamSettingsChanged()
			return m != nil && m.HdrActive != nil && m.GetHdrActive() == want
		})
	}
	hdrActive(true)
	before := s.rtp.Load()
	waitFor(t, "收到 H265 的 RTP", func() bool { return s.rtp.Load() > before+5 })

	// 默认的模拟浏览器（Pion 默认编码表，没有 HEVC Main10）上报了也不协商：整路回到 SDR。
	b := h.connected("Bob")
	setCodecs(t, b, portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN10)
	watch(t, b, "1")
	waitFor(t, "Bob 进入后回到 SDR", func() bool { return src.lastCodec() == desktop.CodecH264 })
	hdrActive(false)
}
