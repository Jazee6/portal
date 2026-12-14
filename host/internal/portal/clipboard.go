package portal

import (
	"bytes"
	"context"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
)

// Desktop 剪贴板（见 clipboard.proto）：Full Controller 打开 clipboard 通道后订阅 Host 剪贴板的变化，
// Driver 发来的内容写入系统剪贴板。系统剪贴板的读写都在一个 goroutine（worker）上串行执行，
// 只有存在订阅者时才轮询 changeCount，变化后才读取内容。

// clipPollInterval 是轮询系统剪贴板变更计数的间隔。
var clipPollInterval = 500 * time.Millisecond

// clipChunk 是 data 帧的载荷上限（帧不超过 16 KiB）。
const clipChunk = 16<<10 - 16

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

type clipState struct {
	// 以下由事件循环访问。
	subs    map[*controller]*clipSub
	polling bool
	jobs    chan func(desktop.Clipboard)
	// writing：有一次写入正在 worker 上执行；next 是等它完成后再写的最新内容（更早的被它替换）。
	writing bool
	next    *clipWrite
	// writer 是能写入剪贴板的 Controller（Full Driver），由事件循环在 syncInput 时更新；worker 写入前再核对一次，
	// 排队期间被收回输入权、降为 View 或踢出时不再写入。
	writer atomic.Pointer[controller]

	// 以下只由 worker 访问：最近一次读到或写入时的变更计数，以及对应的内容。
	seen int64
	cur  desktop.Clip
}

type clipSub struct {
	dc     *webrtc.DataChannel
	sender *rtc.Sender
	// ready 表示已推送初始内容，此后才推送变化。
	ready bool
	out   chan clipPush
	done  chan struct{}
}

type clipPush struct {
	clip    desktop.Clip
	initial bool
}

// startClipboard 在 Run 开始时调用。
func (p *Portal) startClipboard(ctx context.Context) {
	if p.cfg.Clipboard == nil || !p.desktopEnabled() {
		return
	}
	p.clip.subs = map[*controller]*clipSub{}
	p.clip.jobs = make(chan func(desktop.Clipboard), 16)
	go func() {
		for {
			select {
			case f := <-p.clip.jobs:
				f(p.cfg.Clipboard)
			case <-ctx.Done():
				return
			}
		}
	}()
}

// clipJob 把 f 排给 worker。wait 为 false 时队列满就丢弃（轮询）。
func (p *Portal) clipJob(f func(desktop.Clipboard), wait bool) {
	select {
	case p.clip.jobs <- f:
	default:
		if wait {
			go func() {
				select {
				case p.clip.jobs <- f:
				case <-p.ctx.Done():
				}
			}()
		}
	}
}

// openClipboardChannel 在通道打开后订阅剪贴板，并接收 Driver 发来的内容。
func (p *Portal) openClipboardChannel(c *controller, dc *webrtc.DataChannel, in *channelInput) {
	dc.OnOpen(func() {
		p.post(func() {
			if p.capabilityError(c, portalv1.Capability_CAPABILITY_DESKTOP) != 0 || p.clip.jobs == nil {
				_ = dc.Close()
				return
			}
			// 同一 Controller 重新打开时替换旧通道（旧通道的关闭可能还没到达）。
			p.dropClip(c)
			s := &clipSub{dc: dc, sender: rtc.NewSender(dc), out: make(chan clipPush, 1), done: make(chan struct{})}
			p.clip.subs[c] = s
			go s.run()
			dc.OnClose(func() {
				p.post(func() {
					if p.clip.subs[c] == s {
						p.dropClip(c)
					}
				})
			})
			var asm clipAssembler
			failed := false // 协议出错后通道正在关闭：之后的帧都不再处理（不能再拼出内容写入）
			in.set(func(b []byte) {
				if failed {
					return
				}
				f := &portalv1.ClipboardFrame{}
				if proto.Unmarshal(b, f) != nil {
					failed = true
					s.fail(0)
					return
				}
				id, clip, done, ok := asm.add(f)
				switch {
				case !ok:
					failed = true
					s.fail(id)
				case done:
					p.post(func() { p.writeClip(c, s, id, clip) })
				}
			}, nil)
			// 先读一次当前内容作为初始推送。
			p.clipJob(func(cb desktop.Clipboard) {
				p.pollClip(cb)
				cur := p.clip.cur
				p.post(func() {
					if p.clip.subs[c] == s {
						s.ready = true
						s.push(clipPush{clip: cur, initial: true})
					}
				})
			}, true)
			p.scheduleClipPoll()
			if st := dc.ReadyState(); st == webrtc.DataChannelStateClosing || st == webrtc.DataChannelStateClosed {
				p.dropClip(c)
			}
		})
	})
}

// dropClip 退订 c 并关闭其通道（断线、降为 View、通道关闭）。
func (p *Portal) dropClip(c *controller) {
	s := p.clip.subs[c]
	if s == nil {
		return
	}
	delete(p.clip.subs, c)
	close(s.done)
	_ = s.dc.Close()
}

func (p *Portal) scheduleClipPoll() {
	if p.clip.polling || len(p.clip.subs) == 0 {
		return
	}
	p.clip.polling = true
	p.after(clipPollInterval, func() {
		p.clip.polling = false
		if len(p.clip.subs) == 0 {
			return
		}
		p.clipJob(p.pollClip, false)
		p.scheduleClipPoll()
	})
}

// pollClip 在 worker 上运行：变更计数变化后读取内容，推送给所有订阅者。
func (p *Portal) pollClip(cb desktop.Clipboard) {
	if cb.ChangeCount() == p.clip.seen {
		return
	}
	clip, n, err := cb.Read()
	if err != nil {
		return
	}
	prev := p.clip.cur
	p.clip.seen, p.clip.cur = n, clip.Fit()
	// 只有文件等其他格式时不推送，免得清空浏览器的剪贴板；内容没变（如浏览器把刚收到的内容写回同一台机器）时也不推送。
	if cur := p.clip.cur; !cur.Empty() && (cur.Text != prev.Text || !bytes.Equal(cur.PNG, prev.PNG)) {
		p.post(func() { p.broadcastClip(cur, nil) })
	}
}

// broadcastClip 把 Host 剪贴板的变化推送给已收到初始内容的订阅者，except 除外（写入方）。
func (p *Portal) broadcastClip(clip desktop.Clip, except *controller) {
	for c, s := range p.clip.subs {
		if c != except && s.ready {
			s.push(clipPush{clip: clip})
		}
	}
}

// writeClip 在事件循环上处理 Controller 发来的完整内容：只有 Driver 能写入。
func (p *Portal) writeClip(c *controller, s *clipSub, id uint32, clip desktop.Clip) {
	if p.clip.subs[c] != s {
		return
	}
	if !p.isDriver(c) || c.access != portalv1.AccessLevel_ACCESS_LEVEL_FULL {
		s.ack(id, portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED)
		return
	}
	if clip.Empty() {
		s.ack(id, 0)
		return
	}
	w := &clipWrite{c: c, s: s, id: id, clip: clip}
	if p.clip.writing {
		// 一次只写一份：还没开始写的旧内容被新的替换（回成功，最新的内容会写入）。
		if old := p.clip.next; old != nil {
			old.s.ack(old.id, 0)
		}
		p.clip.next = w
		return
	}
	p.startClipWrite(w)
}

// clipWrite 是一次待写入的内容。
type clipWrite struct {
	c    *controller
	s    *clipSub
	id   uint32
	clip desktop.Clip
}

// startClipWrite 把 w 交给 worker；完成后接着写 next。只在事件循环上调用。
func (p *Portal) startClipWrite(w *clipWrite) {
	p.clip.writing = true
	job := func(cb desktop.Clipboard) {
		code, changed := p.doClipWrite(cb, w)
		p.post(func() {
			w.s.ack(w.id, code)
			if changed {
				p.broadcastClip(w.clip, w.c)
			}
			p.clip.writing = false
			if n := p.clip.next; n != nil {
				p.clip.next = nil
				p.startClipWrite(n)
			}
		})
	}
	select {
	case p.clip.jobs <- job:
	default:
		// 队列被轮询占满（每次最多一个写入在等）：等空位，Portal 结束时放弃。
		go func() {
			select {
			case p.clip.jobs <- job:
			case <-p.ctx.Done():
			}
		}()
	}
}

// doClipWrite 在 worker 上写入 w，返回回给写入方的错误码与剪贴板是否变了。
func (p *Portal) doClipWrite(cb desktop.Clipboard, w *clipWrite) (portalv1.ErrorCode, bool) {
	if p.clip.writer.Load() != w.c {
		return portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, false
	}
	// 与当前内容相同时不重写，保留系统剪贴板里的其他格式（如富文本）。
	if cur := p.clip.cur; cb.ChangeCount() == p.clip.seen && cur.Text == w.clip.Text && bytes.Equal(cur.PNG, w.clip.PNG) {
		return 0, false
	}
	n, err := cb.Write(w.clip)
	if err != nil {
		return portalv1.ErrorCode_ERROR_CODE_INTERNAL, false
	}
	p.clip.seen, p.clip.cur = n, w.clip
	return 0, true
}

// push 排入一次推送；还没发出的旧内容被替换（只有事件循环调用）。
func (s *clipSub) push(m clipPush) {
	select {
	case <-s.out:
	default:
	}
	s.out <- m
}

func (s *clipSub) run() {
	var id uint32
	for {
		select {
		case <-s.done:
			return
		case m := <-s.out:
			id++
			if s.send(id, m) != nil {
				return
			}
		}
	}
}

func (s *clipSub) send(id uint32, m clipPush) error {
	err := s.frame(&portalv1.ClipboardFrame{Frame: &portalv1.ClipboardFrame_Begin{Begin: &portalv1.ClipboardBegin{
		Id: id, TextSize: uint32(len(m.clip.Text)), PngSize: uint32(len(m.clip.PNG)), Initial: m.initial,
	}}})
	for _, b := range [][]byte{[]byte(m.clip.Text), m.clip.PNG} {
		for err == nil && len(b) > 0 {
			n := min(len(b), clipChunk)
			err = s.frame(&portalv1.ClipboardFrame{Frame: &portalv1.ClipboardFrame_Data{Data: b[:n]}})
			b = b[n:]
		}
	}
	return err
}

func (s *clipSub) frame(f *portalv1.ClipboardFrame) error {
	b, err := proto.Marshal(f)
	if err != nil {
		return err
	}
	return s.sender.Send(b)
}

// ack 直接发送（不排在推送后面）：可以夹在推送的 data 之间。
func (s *clipSub) ack(id uint32, code portalv1.ErrorCode) {
	b, _ := proto.Marshal(&portalv1.ClipboardFrame{Frame: &portalv1.ClipboardFrame_Ack{Ack: &portalv1.ClipboardAck{Id: id, Error: code}}})
	_ = s.dc.Send(b)
}

// fail 回 INVALID_ARGUMENT 并关闭通道：之后的数据已经无法对齐。
func (s *clipSub) fail(id uint32) {
	s.ack(id, portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT)
	go func() { _ = s.dc.Close() }()
}

// clipAssembler 把 begin 与 data 帧拼成完整内容。
type clipAssembler struct {
	active   bool
	id       uint32
	textSize int
	want     int
	buf      []byte
}

// add 处理一帧：done 表示拼出了完整内容；ok 为 false 表示违反协议。
func (a *clipAssembler) add(f *portalv1.ClipboardFrame) (id uint32, clip desktop.Clip, done, ok bool) {
	switch f := f.GetFrame().(type) {
	case *portalv1.ClipboardFrame_Begin:
		b := f.Begin
		total := uint64(b.GetTextSize()) + uint64(b.GetPngSize())
		if a.active || total > desktop.MaxClip {
			return b.GetId(), clip, false, false
		}
		// 不按声明的大小预先分配（最多 16 MiB）：数据到了再增长。
		*a = clipAssembler{active: true, id: b.GetId(), textSize: int(b.GetTextSize()), want: int(total), buf: make([]byte, 0, min(total, clipChunk))}
	case *portalv1.ClipboardFrame_Data:
		if !a.active || len(a.buf)+len(f.Data) > a.want {
			return a.id, clip, false, false
		}
		a.buf = append(a.buf, f.Data...)
	default:
		return a.id, clip, false, false
	}
	if len(a.buf) < a.want {
		return a.id, clip, false, true
	}
	clip = desktop.Clip{Text: string(a.buf[:a.textSize])}
	if png := a.buf[a.textSize:]; len(png) > 0 {
		if !bytes.HasPrefix(png, pngMagic) {
			return a.id, desktop.Clip{}, false, false
		}
		clip.PNG = png
	}
	id = a.id
	*a = clipAssembler{}
	return id, clip, true, true
}
