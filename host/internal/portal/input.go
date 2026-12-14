package portal

import (
	"context"
	"math"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// Desktop 输入（见 input.proto）：Driver 打开 pointer 与 input 两条通道，消息在 Pion 的 goroutine 上解码后
// 直接排入注入队列，由一个 goroutine 串行注入，不经过事件循环。

// InputStatus 是 Host 能否注入输入。
type InputStatus int

const (
	InputReady InputStatus = iota
	// InputNoPermission：缺少系统权限（macOS 辅助功能），授权后自动恢复。
	InputNoPermission
	// InputUnsupported：本机无法注入输入。
	InputUnsupported
)

// inputPollInterval 是没有权限时检查授权的间隔。
var inputPollInterval = 2 * time.Second

// inputQueueSize 是注入队列长度；队列满时丢弃新输入（注入只需几微秒，正常不会满）。
const inputQueueSize = 256

type inputState struct {
	ready bool
	// target 是当前可以注入的 Controller（在线的 Full Driver）及其正在观看的显示器，由事件循环更新。
	target atomic.Pointer[inputTarget]
	queue  chan func(desktop.Input)
}

type inputTarget struct {
	c       *controller
	display string
}

func (p *Portal) inputStatus() InputStatus {
	switch {
	case p.cfg.Input == nil:
		return InputUnsupported
	case !p.input.ready:
		return InputNoPermission
	}
	return InputReady
}

// startInput 在 Run 开始时调用。
func (p *Portal) startInput(ctx context.Context) {
	if p.cfg.Input == nil || !p.desktopEnabled() {
		return
	}
	p.input.ready = p.cfg.Input.Ready()
	go func() {
		for {
			select {
			case f := <-p.input.queue:
				f(p.cfg.Input)
			case <-ctx.Done():
				p.cfg.Input.ReleaseAll()
				return
			}
		}
	}()
	p.after(inputPollInterval, p.pollInput)
}

// pollInput 定期检查权限：授权或撤销后通知 Controller 与 TUI。
func (p *Portal) pollInput() {
	if ready := p.cfg.Input.Ready(); ready != p.input.ready {
		p.input.ready = ready
		p.broadcastDriver()
		p.publish(nil)
	}
	p.after(inputPollInterval, p.pollInput)
}

func (p *Portal) enqueueInput(f func(desktop.Input)) {
	select {
	case p.input.queue <- f:
	default:
	}
}

// syncInput 在 Driver、Access Level、成员或观看的显示器变化后调用。换了 Controller（或不再有）时先释放所有按键。
func (p *Portal) syncInput() {
	p.syncLead()
	if p.input.queue == nil {
		return
	}
	var next *inputTarget
	if d := p.driverController(); d != nil && d.access == portalv1.AccessLevel_ACCESS_LEVEL_FULL {
		next = &inputTarget{c: d, display: d.watching}
	}
	prev := p.input.target.Swap(next)
	if prev != nil && (next == nil || next.c != prev.c) {
		p.enqueueInput(func(in desktop.Input) { in.ReleaseAll() })
	}
}

// injectFrom 排入 c 的一次注入。注入时再检查一次：排队期间换了 Driver 时，释放已经排在前面，这里直接丢弃。
func (p *Portal) injectFrom(c *controller, f func(in desktop.Input, display string)) {
	if t := p.input.target.Load(); t == nil || t.c != c {
		return
	}
	p.enqueueInput(func(in desktop.Input) {
		if t := p.input.target.Load(); t != nil && t.c == c {
			f(in, t.display)
		}
	})
}

// openInputChannel 在通道打开后接入 pointer 或 input。
func (p *Portal) openInputChannel(c *controller, dc *webrtc.DataChannel, in *channelInput) {
	pointer := dc.Label() == "pointer"
	dc.OnOpen(func() {
		p.post(func() {
			if p.capabilityError(c, portalv1.Capability_CAPABILITY_DESKTOP) != 0 || p.input.queue == nil {
				_ = dc.Close()
				return
			}
			if pointer {
				in.set(p.pointerHandler(c), nil)
				return
			}
			// 通道关闭（让出输入权、断线）时释放按键，防止卡键。
			dc.OnClose(func() { p.injectFrom(c, func(in desktop.Input, _ string) { in.ReleaseAll() }) })
			in.set(func(b []byte) {
				ev := &portalv1.InputEvent{}
				if proto.Unmarshal(b, ev) == nil {
					p.injectFrom(c, func(in desktop.Input, display string) { inject(in, display, &c.rel, ev) })
				}
			}, nil)
		})
	})
}

// relMotion 是一条 pointer 通道上已注入的相对位移累计值（见 input.proto 的 RelativeMotion），只在注入 goroutine 上读写。
type relMotion struct {
	seq  uint32
	x, y int32
}

// catchUp 注入“新累计 − 已注入累计”；不比已注入的更新的累计值被忽略。
func (r *relMotion) catchUp(in desktop.Input, m *portalv1.RelativeMotion) {
	if int32(m.GetSeq()-r.seq) <= 0 {
		return
	}
	dx, dy := m.GetCumX()-r.x, m.GetCumY()-r.y // int32 回绕
	r.seq, r.x, r.y = m.GetSeq(), m.GetCumX(), m.GetCumY()
	if dx != 0 || dy != 0 {
		in.MoveBy(int(dx), int(dy))
	}
}

// pointerHandler 处理无序的 pointer 通道：只接受比已收到的更新的移动。通道打开时相对位移的累计值从 0 开始。
func (p *Portal) pointerHandler(c *controller) func([]byte) {
	var last uint32
	p.enqueueInput(func(desktop.Input) { c.rel = relMotion{} })
	return func(b []byte) {
		m := &portalv1.PointerMove{}
		if proto.Unmarshal(b, m) != nil || int32(m.GetSeq()-last) <= 0 {
			return
		}
		last = m.GetSeq()
		p.injectFrom(c, func(in desktop.Input, display string) {
			switch {
			case m.GetRel() != nil:
				c.rel.catchUp(in, m.GetRel())
			case display != "" && finite(m.GetX(), m.GetY()):
				in.Move(display, float64(m.GetX()), float64(m.GetY()))
			}
		})
	}
}

var mouseButtons = map[portalv1.MouseButton]desktop.Button{
	portalv1.MouseButton_MOUSE_BUTTON_LEFT:    desktop.ButtonLeft,
	portalv1.MouseButton_MOUSE_BUTTON_MIDDLE:  desktop.ButtonMiddle,
	portalv1.MouseButton_MOUSE_BUTTON_RIGHT:   desktop.ButtonRight,
	portalv1.MouseButton_MOUSE_BUTTON_BACK:    desktop.ButtonBack,
	portalv1.MouseButton_MOUSE_BUTTON_FORWARD: desktop.ButtonForward,
}

// inject 执行一条输入。带坐标的输入在没有观看显示器时丢弃；锁定鼠标时的按键与滚轮先补上还没到的相对位移，
// 再在光标当前位置注入。
func inject(in desktop.Input, display string, rel *relMotion, ev *portalv1.InputEvent) {
	switch e := ev.GetEvent().(type) {
	case *portalv1.InputEvent_Key:
		in.Key(e.Key.GetCode(), e.Key.GetDown(), e.Key.GetRepeat())
	case *portalv1.InputEvent_Text:
		in.Text(e.Text.GetText())
	case *portalv1.InputEvent_ReleaseAll:
		in.ReleaseAll()
	case *portalv1.InputEvent_Button:
		b, ok := mouseButtons[e.Button.GetButton()]
		switch {
		case !ok || display == "":
		case e.Button.GetRel() != nil:
			rel.catchUp(in, e.Button.GetRel())
			in.ButtonHere(b, e.Button.GetDown())
		case finite(e.Button.GetX(), e.Button.GetY()):
			in.Button(display, float64(e.Button.GetX()), float64(e.Button.GetY()), b, e.Button.GetDown())
		}
	case *portalv1.InputEvent_Wheel:
		w := e.Wheel
		dx, dy := wheelDelta(w.GetDx()), wheelDelta(w.GetDy())
		switch {
		case display == "":
		case w.GetRel() != nil:
			rel.catchUp(in, w.GetRel())
			in.WheelHere(dx, dy)
		case finite(w.GetX(), w.GetY()):
			in.Wheel(display, float64(w.GetX()), float64(w.GetY()), dx, dy)
		}
	}
}

// maxWheel 是一条滚轮事件的最大位移（像素）。
const maxWheel = 10_000

// wheelDelta 把滚轮位移限制在 ±maxWheel：NaN、±Inf 当作 0。平台层把小数部分留到下一次，一个 NaN 会让之后的滚轮全部失效。
func wheelDelta(v float32) float64 {
	if !finite(v) {
		return 0
	}
	return math.Max(-maxWheel, math.Min(maxWheel, float64(v)))
}

// finite 报告 vs 都不是 NaN 或 ±Inf。
func finite(vs ...float32) bool {
	for _, v := range vs {
		if f := float64(v); math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}
