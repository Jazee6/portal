package portal

import (
	"context"
	"math"
	"sync"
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

// inputQueueSize 是注入队列长度；队列满时丢弃新的移动，其他输入等待（注入只需几微秒，正常不会满）。
const inputQueueSize = 256

type inputState struct {
	ready bool
	// target 是当前可以注入的 Controller（在线的 Full Driver）及其正在观看的显示器，由事件循环更新。
	target atomic.Pointer[inputTarget]
	queue  chan func(desktop.Input)
	// urgent 是不能丢的操作（释放按键、重置相对位移），排在 queue 之前执行；urgentReady 通知注入 goroutine。
	urgentMu    sync.Mutex
	urgent      []func(desktop.Input)
	urgentReady chan struct{}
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
			case <-p.input.urgentReady:
				p.runUrgent()
			case f := <-p.input.queue:
				p.runUrgent()
				f(p.cfg.Input)
			case <-ctx.Done():
				p.runUrgent()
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

// enqueueInput 排入一次可以丢的注入（pointer 通道的移动）：队列满时丢弃。
func (p *Portal) enqueueInput(f func(desktop.Input)) {
	select {
	case p.input.queue <- f:
	default:
	}
}

// enqueueInputWait 排入一次不能丢的注入（input 通道：丢了松键就会卡键），队列满时等待，直到注入 goroutine 结束。
// 只能在通道自己的 goroutine 上调用，不能在事件循环上；等待期间由 SCTP 让对端慢下来。
func (p *Portal) enqueueInputWait(f func(desktop.Input)) {
	select {
	case p.input.queue <- f:
	case <-p.ctx.Done():
	}
}

// enqueueUrgent 排入不能丢的操作：队列满时也执行，并排在已排队的普通输入之前
// （换了 Driver 之后旧 Driver 排着的输入注入时会被丢弃，见 injectFrom）。
func (p *Portal) enqueueUrgent(f func(desktop.Input)) {
	if p.input.queue == nil {
		return
	}
	p.input.urgentMu.Lock()
	p.input.urgent = append(p.input.urgent, f)
	p.input.urgentMu.Unlock()
	select {
	case p.input.urgentReady <- struct{}{}:
	default:
	}
}

func (p *Portal) runUrgent() {
	p.input.urgentMu.Lock()
	fs := p.input.urgent
	p.input.urgent = nil
	p.input.urgentMu.Unlock()
	for _, f := range fs {
		f(p.cfg.Input)
	}
}

// releaseInput 停止注入并释放所有按键（关闭 Portal 时最先做，不等 Beacon）。
func (p *Portal) releaseInput() {
	if p.input.queue == nil {
		return
	}
	p.input.target.Store(nil)
	p.enqueueUrgent(func(in desktop.Input) { in.ReleaseAll() })
}

// syncInput 在 Driver、Access Level、成员或观看的显示器变化后调用。换了 Controller（或不再有）时先释放所有按键。
func (p *Portal) syncInput() {
	p.syncLead()
	var next *inputTarget
	if d := p.driverController(); d != nil && d.access == portalv1.AccessLevel_ACCESS_LEVEL_FULL {
		next = &inputTarget{c: d, display: d.watching}
	}
	if next != nil {
		p.clip.writer.Store(next.c)
	} else {
		p.clip.writer.Store(nil)
	}
	if p.input.queue == nil {
		return
	}
	prev := p.input.target.Swap(next)
	if prev != nil && (next == nil || next.c != prev.c) {
		p.enqueueUrgent(func(in desktop.Input) { in.ReleaseAll() })
	}
}

// injectFrom 排入 c 的一次注入。注入时再检查一次：排队期间换了 Driver 时，释放已经排在前面，这里直接丢弃。
// enqueue 是 enqueueInput 或 enqueueInputWait。
func (p *Portal) injectFrom(c *controller, enqueue func(func(desktop.Input)), f func(in desktop.Input, display string)) {
	if t := p.input.target.Load(); t == nil || t.c != c {
		return
	}
	enqueue(func(in desktop.Input) {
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
			// 通道关闭（让出输入权、断线）时释放按键，防止卡键。释放优先执行，之后这条通道还排着的输入（如回放的按下）直接丢弃。
			var closed atomic.Bool
			release := func() {
				closed.Store(true)
				p.enqueueUrgent(func(in desktop.Input) {
					if t := p.input.target.Load(); t != nil && t.c == c {
						in.ReleaseAll()
					}
				})
			}
			dc.OnClose(release)
			in.set(func(b []byte) {
				ev := &portalv1.InputEvent{}
				if proto.Unmarshal(b, ev) == nil {
					gen := c.relGen.Load()
					p.injectFrom(c, p.enqueueInputWait, func(in desktop.Input, display string) {
						if !closed.Load() {
							inject(in, display, &c.rel, gen, ev)
						}
					})
				}
			}, func() {
				// 接入之前通道就关了：OnClose 不会再触发，回放的按下要在这里释放。
				if s := dc.ReadyState(); s == webrtc.DataChannelStateClosing || s == webrtc.DataChannelStateClosed {
					release()
				}
			})
		})
	})
}

// relMotion 是一条 pointer 通道上已注入的相对位移累计值（见 input.proto 的 RelativeMotion），只在注入 goroutine 上读写。
// gen 是这些累计值所属的 pointer 通道代数（controller.relGen）。
type relMotion struct {
	gen  uint32
	seq  uint32
	x, y int32
}

// use 切到代数 gen：更新的代数（重新打开了 pointer 通道）从 0 开始；返回 false 表示 gen 是已经过去的通道，它的相对位移不再注入。
// 按代数判断而不是排一个“重置”：重置可能被挤掉，或者跑到旧通道还排着的移动前面。
func (r *relMotion) use(gen uint32) bool {
	if int32(gen-r.gen) > 0 {
		*r = relMotion{gen: gen}
	}
	return r.gen == gen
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
	gen := c.relGen.Add(1)
	return func(b []byte) {
		m := &portalv1.PointerMove{}
		if proto.Unmarshal(b, m) != nil || int32(m.GetSeq()-last) <= 0 {
			return
		}
		last = m.GetSeq()
		p.injectFrom(c, p.enqueueInput, func(in desktop.Input, display string) {
			switch {
			case m.GetRel() != nil:
				if c.rel.use(gen) {
					c.rel.catchUp(in, m.GetRel())
				}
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
func inject(in desktop.Input, display string, rel *relMotion, gen uint32, ev *portalv1.InputEvent) {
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
			if rel.use(gen) {
				rel.catchUp(in, e.Button.GetRel())
			}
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
			if rel.use(gen) {
				rel.catchUp(in, w.GetRel())
			}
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
