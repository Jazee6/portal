package portal

import (
	"bytes"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// fakeClipboard 是内存中的系统剪贴板。
type fakeClipboard struct {
	mu     sync.Mutex
	count  int64
	clip   desktop.Clip
	writes int
	// block 非 nil 时 Write 先通知 entered，再等 block 关闭（模拟写入很慢）。测试开始前设置。
	block, entered chan struct{}
}

func (f *fakeClipboard) ChangeCount() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

func (f *fakeClipboard) Read() (desktop.Clip, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clip, f.count, nil
}

func (f *fakeClipboard) Write(c desktop.Clip) (int64, error) {
	if f.block != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	f.clip = c
	f.writes++
	return f.count, nil
}

// copy 模拟 Host 上的用户复制。
func (f *fakeClipboard) copy(c desktop.Clip) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	f.clip = c
}

func (f *fakeClipboard) get() (desktop.Clip, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clip, f.writes
}

func startClipboard(t *testing.T, mod func(*Config)) (*host, *fakeClipboard) {
	t.Helper()
	old := clipPollInterval
	clipPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { clipPollInterval = old })
	cb := &fakeClipboard{count: 1, clip: desktop.Clip{Text: "init"}}
	h, _ := startDesktop(t, func(c *Config) {
		c.Clipboard = cb
		if mod != nil {
			mod(c)
		}
	})
	return h, cb
}

// clipEvent 是 Controller 从 clipboard 通道收到的一条完整消息。
type clipEvent struct {
	ack     *portalv1.ClipboardAck
	clip    desktop.Clip
	initial bool
}

type clipConn struct {
	t      *testing.T
	dc     *webrtc.DataChannel
	events chan clipEvent
	closed chan struct{}
	nextID uint32
}

func (s *sim) openClipboard() *clipConn {
	s.t.Helper()
	dc, err := s.pc.CreateDataChannel("clipboard", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	cc := &clipConn{t: s.t, dc: dc, events: make(chan clipEvent, 64), closed: make(chan struct{})}
	var asm clipAssembler
	var initial bool
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		f := &portalv1.ClipboardFrame{}
		if proto.Unmarshal(m.Data, f) != nil {
			return
		}
		if a := f.GetAck(); a != nil {
			cc.events <- clipEvent{ack: a}
			return
		}
		if b := f.GetBegin(); b != nil {
			initial = b.GetInitial()
		}
		if _, clip, done, ok := asm.add(f); !ok {
			s.t.Errorf("Host 发来的帧不合法")
		} else if done {
			cc.events <- clipEvent{clip: clip, initial: initial}
		}
	})
	dc.OnClose(func() { close(cc.closed) })
	return cc
}

func (cc *clipConn) next() clipEvent {
	cc.t.Helper()
	select {
	case e := <-cc.events:
		return e
	case <-time.After(5 * time.Second):
		cc.t.Fatal("等待剪贴板消息超时")
	}
	return clipEvent{}
}

func (cc *clipConn) none() {
	cc.t.Helper()
	select {
	case e := <-cc.events:
		cc.t.Fatalf("不应收到：ack=%v text=%q png=%d", e.ack, e.clip.Text, len(e.clip.PNG))
	case <-time.After(150 * time.Millisecond):
	}
}

func (cc *clipConn) sendFrame(f *portalv1.ClipboardFrame) {
	b, _ := proto.Marshal(f)
	if err := cc.dc.Send(b); err != nil {
		cc.t.Fatal(err)
	}
}

// write 按网页端的方式分块发送内容，返回 ack。
func (cc *clipConn) write(c desktop.Clip) *portalv1.ClipboardAck {
	cc.t.Helper()
	id := cc.send(c)
	for {
		if e := cc.next(); e.ack != nil {
			if e.ack.GetId() != id {
				cc.t.Fatalf("ack id %d，期望 %d", e.ack.GetId(), id)
			}
			return e.ack
		}
	}
}

// send 分块发送内容，不等 ack，返回它的 id。
func (cc *clipConn) send(c desktop.Clip) uint32 {
	cc.t.Helper()
	cc.nextID++
	cc.sendFrame(&portalv1.ClipboardFrame{Frame: &portalv1.ClipboardFrame_Begin{Begin: &portalv1.ClipboardBegin{
		Id: cc.nextID, TextSize: uint32(len(c.Text)), PngSize: uint32(len(c.PNG)),
	}}})
	data := append([]byte(c.Text), c.PNG...)
	for len(data) > 0 {
		n := min(len(data), clipChunk)
		cc.sendFrame(&portalv1.ClipboardFrame{Frame: &portalv1.ClipboardFrame_Data{Data: data[:n]}})
		data = data[n:]
	}
	return cc.nextID
}

func (cc *clipConn) waitClosed() {
	cc.t.Helper()
	select {
	case <-cc.closed:
	case <-time.After(5 * time.Second):
		cc.t.Fatal("clipboard 通道应被关闭")
	}
}

func testPNG(n int) []byte {
	b := append([]byte(nil), pngMagic...)
	for i := range n {
		b = append(b, byte(i))
	}
	return b
}

func TestClipboardSync(t *testing.T) {
	h, cb := startClipboard(t, nil)
	a := h.connected("Alice")
	a.driverChanged()
	b := h.connected("Bob")
	b.driverChanged()
	ac, bc := a.openClipboard(), b.openClipboard()

	// 打开后先收到当前内容。
	for _, cc := range []*clipConn{ac, bc} {
		if e := cc.next(); !e.initial || e.clip.Text != "init" {
			t.Fatalf("初始内容：%+v", e)
		}
	}

	// Host 上复制：推送给所有人，大图分块。
	img := testPNG(100 << 10)
	cb.copy(desktop.Clip{Text: "host", PNG: img})
	for _, cc := range []*clipConn{ac, bc} {
		if e := cc.next(); e.initial || e.clip.Text != "host" || !bytes.Equal(e.clip.PNG, img) {
			t.Fatalf("Host 复制后推送：initial=%v text=%q png=%d", e.initial, e.clip.Text, len(e.clip.PNG))
		}
	}

	// 只有其他格式（如文件）时不推送；内容没变时也不推送。
	cb.copy(desktop.Clip{})
	ac.none()
	cb.copy(desktop.Clip{Text: "host", PNG: img})
	ac.next()
	bc.next()
	cb.copy(desktop.Clip{Text: "host", PNG: img})
	ac.none()

	// Driver 写入：写进系统剪贴板，推给 Bob，不推回 Alice。
	img2 := testPNG(40 << 10)
	if ack := ac.write(desktop.Clip{Text: "从浏览器", PNG: img2}); ack.GetError() != 0 {
		t.Fatalf("Driver 写入失败：%v", ack)
	}
	if got, _ := cb.get(); got.Text != "从浏览器" || !bytes.Equal(got.PNG, img2) {
		t.Fatalf("系统剪贴板：%q %d", got.Text, len(got.PNG))
	}
	if e := bc.next(); e.clip.Text != "从浏览器" {
		t.Fatalf("Bob 应收到 Alice 写入的内容：%q", e.clip.Text)
	}
	ac.none()
	// 与当前内容相同时不重写系统剪贴板。
	if ack := ac.write(desktop.Clip{Text: "从浏览器", PNG: img2}); ack.GetError() != 0 {
		t.Fatalf("重复写入：%v", ack)
	}
	if _, n := cb.get(); n != 1 {
		t.Fatalf("相同内容不应重写，写入次数 %d", n)
	}
	bc.none()

	// 不是 Driver 的 Full 不能写入，但照常收到推送。
	if ack := bc.write(desktop.Clip{Text: "bob"}); ack.GetError() != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("非 Driver 写入应被拒绝：%v", ack)
	}
	if _, n := cb.get(); n != 1 {
		t.Fatalf("非 Driver 不应写入系统剪贴板，写入次数 %d", n)
	}
	cb.copy(desktop.Clip{Text: "again"})
	if e := bc.next(); e.clip.Text != "again" {
		t.Fatalf("Bob 收到：%+v", e)
	}
	if e := ac.next(); e.clip.Text != "again" {
		t.Fatalf("Alice 收到：%+v", e)
	}
}

func TestClipboardInvalid(t *testing.T) {
	h, cb := startClipboard(t, nil)
	a := h.connected("Alice")
	a.driverChanged()

	// 声明超限：回 INVALID_ARGUMENT 并关闭通道。
	ac := a.openClipboard()
	ac.next()
	ac.sendFrame(&portalv1.ClipboardFrame{Frame: &portalv1.ClipboardFrame_Begin{Begin: &portalv1.ClipboardBegin{Id: 7, PngSize: desktop.MaxClip + 1}}})
	if e := ac.next(); e.ack.GetId() != 7 || e.ack.GetError() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("超限应被拒绝：%+v", e)
	}
	ac.waitClosed()

	// 图片不是 PNG。
	ac = a.openClipboard()
	ac.next()
	if ack := ac.write(desktop.Clip{PNG: []byte("GIF89a....")}); ack.GetError() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("非 PNG 应被拒绝：%v", ack)
	}
	ac.waitClosed()
	if _, n := cb.get(); n != 0 {
		t.Fatalf("不应写入系统剪贴板，写入次数 %d", n)
	}
}

func TestClipboardAccess(t *testing.T) {
	h, _ := startClipboard(t, func(c *Config) { c.Access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW })
	v := h.connected("Viewer")
	v.openClipboard().waitClosed()

	// Full 降为 View 时关闭通道。
	f := h.connected("Full")
	h.p.ToggleAccess(f.id)
	h.wait("Full 升级", func(v View) bool {
		for _, c := range v.Controllers {
			if c.ID == f.id {
				return c.Access == portalv1.AccessLevel_ACCESS_LEVEL_FULL
			}
		}
		return false
	})
	fc := f.openClipboard()
	fc.next()
	h.p.ToggleAccess(f.id)
	fc.waitClosed()
}

// begin 声明的大小不预先分配：非 Driver 也能发 begin，不能凭 10 字节让 Host 分配 16 MiB。
func TestClipAssemblerNoPrealloc(t *testing.T) {
	var a clipAssembler
	if _, _, _, ok := a.add(&portalv1.ClipboardFrame{Frame: &portalv1.ClipboardFrame_Begin{Begin: &portalv1.ClipboardBegin{Id: 1, TextSize: desktop.MaxClip}}}); !ok {
		t.Fatal("begin 被拒绝")
	}
	if cap(a.buf) > clipChunk {
		t.Fatalf("预先分配了 %d 字节", cap(a.buf))
	}
}

// 排队等写的内容在写入前被收回输入权：不再写入系统剪贴板，回 PERMISSION_DENIED。
func TestClipboardWriteRevokedWhileQueued(t *testing.T) {
	h, cb := startClipboard(t, nil)
	cb.block, cb.entered = make(chan struct{}), make(chan struct{}, 1)
	unblock := sync.OnceFunc(func() { close(cb.block) })
	t.Cleanup(unblock)
	a := h.connected("Alice")
	a.driverChanged()
	ac := a.openClipboard()
	ac.next()

	first := ac.send(desktop.Clip{Text: "one"})
	select {
	case <-cb.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("第一次写入没有开始")
	}
	second := ac.send(desktop.Clip{Text: "two"})
	time.Sleep(200 * time.Millisecond) // 让第二份到达 Host 并排队
	h.p.ToggleDriverLock()
	a.driverChanged()
	time.Sleep(50 * time.Millisecond)
	unblock()

	acks := map[uint32]portalv1.ErrorCode{}
	for len(acks) < 2 {
		if e := ac.next(); e.ack != nil {
			acks[e.ack.GetId()] = e.ack.GetError()
		}
	}
	if acks[first] != 0 || acks[second] != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("acks = %v", acks)
	}
	if got, n := cb.get(); n != 1 || got.Text != "one" {
		t.Fatalf("系统剪贴板：%q，写入 %d 次", got.Text, n)
	}
}

// Portal 结束后不留下剪贴板订阅的发送 goroutine。
func TestClipboardSubsEndWithPortal(t *testing.T) {
	h, _ := startClipboard(t, nil)
	a := h.connected("Alice")
	a.openClipboard().next()
	_ = h.stop() // Run 以 "portal closed" 结束
	waitFor(t, "clipSub 的 goroutine 结束", func() bool {
		buf := make([]byte, 1<<20)
		return !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "(*clipSub).run")
	})
}
