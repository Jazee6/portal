package portal

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// fakeInput 记录注入的输入。
type fakeInput struct {
	ready atomic.Bool
	mu    sync.Mutex
	ops   []string
}

func (f *fakeInput) Ready() bool { return f.ready.Load() }

func (f *fakeInput) record(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, fmt.Sprintf(format, args...))
}

func (f *fakeInput) Move(d string, x, y float64) { f.record("move %s %g %g", d, x, y) }
func (f *fakeInput) Button(d string, x, y float64, b desktop.Button, down bool) {
	f.record("button %s %g %g %d %v", d, x, y, b, down)
}
func (f *fakeInput) Wheel(d string, x, y, dx, dy float64) {
	f.record("wheel %s %g %g %g %g", d, x, y, dx, dy)
}
func (f *fakeInput) MoveBy(dx, dy int) { f.record("moveby %d %d", dx, dy) }
func (f *fakeInput) ButtonHere(b desktop.Button, down bool) {
	f.record("button here %d %v", b, down)
}
func (f *fakeInput) WheelHere(dx, dy float64)           { f.record("wheel here %g %g", dx, dy) }
func (f *fakeInput) Key(code string, down, repeat bool) { f.record("key %s %v %v", code, down, repeat) }
func (f *fakeInput) Text(s string)                      { f.record("text %s", s) }
func (f *fakeInput) ReleaseAll()                        { f.record("release") }

// take 等待记录中出现 want，返回并清空此前的全部记录。
func (f *fakeInput) take(t *testing.T, want string) []string {
	t.Helper()
	var got []string
	waitFor(t, "注入 "+want, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if i := slices.Index(f.ops, want); i >= 0 {
			got = f.ops[:i+1]
			f.ops = slices.Clone(f.ops[i+1:])
			return true
		}
		return false
	})
	return got
}

func (f *fakeInput) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ops)
}

func startInput(t *testing.T, mod func(*Config)) (*host, *fakeInput) {
	t.Helper()
	in := &fakeInput{}
	in.ready.Store(true)
	h, _ := startDesktop(t, func(c *Config) {
		c.Input = in
		if mod != nil {
			mod(c)
		}
	})
	return h, in
}

// openInput 打开 input 与 pointer 通道（与网页端相同的参数），等待打开。
func (s *sim) openInput() (input, pointer *webrtc.DataChannel) {
	s.t.Helper()
	open := func(label string, init *webrtc.DataChannelInit) *webrtc.DataChannel {
		dc, err := s.pc.CreateDataChannel(label, init)
		if err != nil {
			s.t.Fatal(err)
		}
		opened := make(chan struct{})
		dc.OnOpen(func() { close(opened) })
		select {
		case <-opened:
		case <-time.After(5 * time.Second):
			s.t.Fatalf("打开 %s 超时", label)
		}
		return dc
	}
	ordered, unordered, zero := true, false, uint16(0)
	input = open("input", &webrtc.DataChannelInit{Ordered: &ordered})
	pointer = open("pointer", &webrtc.DataChannelInit{Ordered: &unordered, MaxRetransmits: &zero})
	return input, pointer
}

func sendInput(t *testing.T, dc *webrtc.DataChannel, ev *portalv1.InputEvent) {
	t.Helper()
	b, _ := proto.Marshal(ev)
	if err := dc.Send(b); err != nil {
		t.Fatal(err)
	}
}

func key(code string, down bool) *portalv1.InputEvent {
	return &portalv1.InputEvent{Event: &portalv1.InputEvent_Key{Key: &portalv1.KeyEvent{Code: code, Down: down}}}
}

func move(t *testing.T, dc *webrtc.DataChannel, seq uint32, x, y float32) {
	t.Helper()
	b, _ := proto.Marshal(&portalv1.PointerMove{Seq: seq, X: x, Y: y})
	if err := dc.Send(b); err != nil {
		t.Fatal(err)
	}
}

func TestInputOnlyFromDriver(t *testing.T) {
	h, in := startInput(t, nil)
	a := h.connected("Alice")
	if d := a.driverChanged(); !d.GetYou() || d.GetInputUnavailable() {
		t.Fatalf("Alice 应是 Driver 且可以输入：%v", d)
	}
	b := h.connected("Bob")
	b.driverChanged()
	aIn, aPtr := a.openInput()
	bIn, _ := b.openInput()

	// 没在观看时，带坐标的输入丢弃，按键照常注入。
	sendInput(t, aIn, &portalv1.InputEvent{Event: &portalv1.InputEvent_Button{Button: &portalv1.MouseButtonEvent{Button: portalv1.MouseButton_MOUSE_BUTTON_LEFT, Down: true}}})
	sendInput(t, aIn, key("KeyA", true))
	if got := in.take(t, "key KeyA true false"); len(got) != 1 {
		t.Fatalf("未观看时的鼠标输入应丢弃：%v", got)
	}

	watch(t, a, "2")
	move(t, aPtr, 1, 0.5, 0.25)
	in.take(t, "move 2 0.5 0.25")
	// 无序通道上过时的移动被丢弃。
	move(t, aPtr, 1, 0.1, 0.1)
	move(t, aPtr, 3, 0.75, 0.5)
	if got := in.take(t, "move 2 0.75 0.5"); len(got) != 1 {
		t.Fatalf("过时的移动应丢弃：%v", got)
	}
	sendInput(t, aIn, &portalv1.InputEvent{Event: &portalv1.InputEvent_Wheel{Wheel: &portalv1.WheelEvent{X: 0.5, Y: 0.5, Dy: 120}}})
	in.take(t, "wheel 2 0.5 0.5 0 120")
	sendInput(t, aIn, &portalv1.InputEvent{Event: &portalv1.InputEvent_Text{Text: &portalv1.TextInput{Text: "你好"}}})
	in.take(t, "text 你好")

	// Bob 不是 Driver：输入被丢弃。
	sendInput(t, bIn, key("KeyB", true))
	sendInput(t, aIn, key("KeyA", false))
	if got := in.take(t, "key KeyA false false"); len(got) != 1 {
		t.Fatalf("非 Driver 的输入应丢弃：%v", got)
	}

	// 交出输入权：先释放 Alice 按下的键，之后 Bob 的输入生效、Alice 的被丢弃。
	sendInput(t, aIn, key("ShiftLeft", true))
	in.take(t, "key ShiftLeft true false")
	a.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ReleaseDriver{ReleaseDriver: &portalv1.ReleaseDriver{ToControllerId: b.id}}})
	b.driverChanged()
	in.take(t, "release")
	sendInput(t, aIn, key("KeyA", true))
	sendInput(t, bIn, key("KeyB", true))
	if got := in.take(t, "key KeyB true false"); len(got) != 1 {
		t.Fatalf("交出后旧 Driver 的输入应丢弃：%v", got)
	}
}

func relMove(t *testing.T, dc *webrtc.DataChannel, seq uint32, x, y int32) {
	t.Helper()
	b, _ := proto.Marshal(&portalv1.PointerMove{Seq: seq, Rel: &portalv1.RelativeMotion{Seq: seq, CumX: x, CumY: y}})
	if err := dc.Send(b); err != nil {
		t.Fatal(err)
	}
}

func relButton(down bool, seq uint32, x, y int32) *portalv1.InputEvent {
	return &portalv1.InputEvent{Event: &portalv1.InputEvent_Button{Button: &portalv1.MouseButtonEvent{
		Button: portalv1.MouseButton_MOUSE_BUTTON_LEFT, Down: down, X: 0.9, Y: 0.9,
		Rel: &portalv1.RelativeMotion{Seq: seq, CumX: x, CumY: y},
	}}}
}

func TestInputRelative(t *testing.T) {
	h, in := startInput(t, nil)
	a := h.connected("Alice")
	a.driverChanged()
	aIn, aPtr := a.openInput()
	watch(t, a, "2")

	relMove(t, aPtr, 1, 5, -3)
	in.take(t, "moveby 5 -3")
	// 第 2 条丢了：第 3 条按累计值补上。
	relMove(t, aPtr, 3, 12, -1)
	in.take(t, "moveby 7 2")
	// 按键带着更新的累计值先到：先补上位移，再在当前位置按下，不按 x、y 移动。
	sendInput(t, aIn, relButton(true, 4, 20, -1))
	if got := in.take(t, "button here 1 true"); !slices.Equal(got, []string{"moveby 8 0", "button here 1 true"}) {
		t.Fatalf("按键前应补上位移：%v", got)
	}
	// 晚到的移动（seq 4 已注入）被丢弃；重复的累计值不再移动。
	relMove(t, aPtr, 4, 20, -1)
	sendInput(t, aIn, relButton(false, 4, 20, -1))
	if got := in.take(t, "button here 1 false"); len(got) != 1 {
		t.Fatalf("已注入的累计值不应再移动：%v", got)
	}
	// 按 int32 回绕。
	relMove(t, aPtr, 5, math.MaxInt32, 0)
	in.take(t, fmt.Sprintf("moveby %d 1", math.MaxInt32-20))
	relMove(t, aPtr, 6, math.MinInt32+1, 0)
	in.take(t, "moveby 2 0")
	sendInput(t, aIn, &portalv1.InputEvent{Event: &portalv1.InputEvent_Wheel{Wheel: &portalv1.WheelEvent{
		X: 0.1, Y: 0.1, Dy: 40, Rel: &portalv1.RelativeMotion{Seq: 6, CumX: math.MinInt32 + 1},
	}}})
	if got := in.take(t, "wheel here 0 40"); len(got) != 1 {
		t.Fatalf("锁定时的滚轮应在当前位置：%v", got)
	}

	// 重新打开 pointer 通道：累计值从 0 开始。
	_ = aPtr.Close()
	_, aPtr = a.openInput()
	relMove(t, aPtr, 1, 3, 4)
	in.take(t, "moveby 3 4")
}

func TestInputReleased(t *testing.T) {
	h, in := startInput(t, nil)
	a := h.connected("Alice")
	a.driverChanged()
	aIn, _ := a.openInput()

	// 页面失焦时网页发 ReleaseAll。
	sendInput(t, aIn, key("KeyA", true))
	sendInput(t, aIn, &portalv1.InputEvent{Event: &portalv1.InputEvent_ReleaseAll{ReleaseAll: &portalv1.ReleaseAll{}}})
	in.take(t, "release")

	// 让出输入权时网页关闭 input 通道。
	sendInput(t, aIn, key("KeyA", true))
	in.take(t, "key KeyA true false")
	_ = aIn.Close()
	in.take(t, "release")

	// 断线立即释放按键，不等 Driver 的宽限期。
	aIn, _ = a.openInput()
	sendInput(t, aIn, key("KeyA", true))
	in.take(t, "key KeyA true false")
	_ = a.pc.Close()
	in.take(t, "release")

	// Host 收回输入权。
	b := h.connected("Bob")
	h.p.GrantDriver(b.id)
	bIn, _ := b.openInput()
	sendInput(t, bIn, key("KeyB", true))
	in.take(t, "key KeyB true false")
	h.p.ToggleDriverLock()
	in.take(t, "release")
}

func TestInputViewCannotOpen(t *testing.T) {
	h, in := startInput(t, func(c *Config) { c.Access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW })
	a := h.connected("Alice")
	if d := a.driverChanged(); d.GetYou() {
		t.Fatalf("View 不应成为 Driver：%v", d)
	}
	dc, err := a.pc.CreateDataChannel("input", nil)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	dc.OnClose(func() { close(closed) })
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("View 打开的 input 通道应被关闭")
	}
	if ops := in.all(); len(ops) != 0 {
		t.Fatalf("不应注入：%v", ops)
	}
}

func TestInputPermission(t *testing.T) {
	old := inputPollInterval
	inputPollInterval = 50 * time.Millisecond
	t.Cleanup(func() { inputPollInterval = old })
	h, in := startInput(t, nil)
	in.ready.Store(false)
	a := h.connected("Alice")
	// startInput 在 Run 开始时读取一次，此后轮询。
	if d := a.driverChanged(); !d.GetInputUnavailable() {
		// 首次推送时可能还未轮询到，等下一次推送。
		if d = a.driverChanged(); !d.GetInputUnavailable() {
			t.Fatalf("没有权限时应告知 Controller：%v", d)
		}
	}
	h.wait("TUI 显示缺少权限", func(v View) bool { return v.Input == InputNoPermission })
	in.ready.Store(true)
	if d := a.driverChanged(); d.GetInputUnavailable() || !d.GetYou() {
		t.Fatalf("授权后应重新推送：%v", d)
	}
	h.wait("TUI 显示已授权", func(v View) bool { return v.Input == InputReady })
}

func TestWheelDeltaSanitized(t *testing.T) {
	nan, inf := float32(math.NaN()), float32(math.Inf(1))
	for in, want := range map[float32]float64{3.5: 3.5, nan: 0, inf: 0, -inf: 0, 1e9: maxWheel, -1e9: -maxWheel} {
		if got := wheelDelta(in); got != want {
			t.Errorf("wheelDelta(%v) = %v", in, got)
		}
	}
	if finite(1, nan) || !finite(1, 2) {
		t.Error("finite")
	}
}

// 注入队列满时释放按键也不会丢，并且排在已排队的输入之前执行。
func TestUrgentInputNotDropped(t *testing.T) {
	f := &fakeInput{}
	p := &Portal{cfg: Config{Input: f}}
	p.input.queue = make(chan func(desktop.Input), 1)
	p.input.urgentReady = make(chan struct{}, 1)
	p.enqueueInput(func(in desktop.Input) { in.Text("a") })
	p.enqueueInput(func(in desktop.Input) { in.Text("dropped") }) // 队列满
	p.enqueueUrgent(func(in desktop.Input) { in.ReleaseAll() })
	<-p.input.urgentReady
	p.runUrgent()
	(<-p.input.queue)(f)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ops) != 2 || f.ops[0] != "release" {
		t.Fatalf("ops = %v", f.ops)
	}
}

// 重新打开 pointer 通道后相对位移从 0 开始；旧通道还排着的相对位移不再注入。
func TestRelMotionGenerations(t *testing.T) {
	var r relMotion
	if !r.use(1) {
		t.Fatal("新代数")
	}
	r.seq, r.x = 10, 100
	if !r.use(2) || r.seq != 0 || r.x != 0 {
		t.Fatalf("新通道没有从 0 开始：%+v", r)
	}
	if r.use(1) {
		t.Fatal("旧通道的相对位移应丢弃")
	}
}

// input 通道的输入在队列满时等待而不是丢弃：丢了松键或 ReleaseAll 就会卡键。
func TestReliableInputWaitsWhenQueueFull(t *testing.T) {
	f := &fakeInput{}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Portal{cfg: Config{Input: f}, ctx: ctx}
	p.input.queue = make(chan func(desktop.Input), 1)
	c := &controller{id: "a"}
	p.input.target.Store(&inputTarget{c: c, display: "1"})
	const n = 600
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range n {
			p.injectFrom(c, p.enqueueInputWait, func(in desktop.Input, _ string) { in.Key("KeyA", false, false) })
		}
	}()
	for range n {
		(<-p.input.queue)(f)
	}
	<-done
	if got := len(f.ops); got != n {
		t.Fatalf("注入了 %d 次，期望 %d", got, n)
	}
	// Portal 关闭后不会一直卡在满的队列上。
	p.input.queue <- func(desktop.Input) {}
	cancel()
	p.enqueueInputWait(func(desktop.Input) {})
}
