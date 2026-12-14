package portal

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"image"
	"image/png"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// 光标（见 cursor.proto 与 protocol.md §7）：平台推送的光标状态经 Hub.OnCursor 进入事件循环。形状按内容分配 id、
// 编码成 PNG，经 control 推送给每个 Controller 一次；位置经 Controller 打开的 cursor 通道（无序、不重传）发送，
// 只发给正在观看该显示器的 Controller。光标停下后再补发两次最后的状态，以防最后一条丢失。

const (
	cursorResendShort = 150 * time.Millisecond
	cursorResendLong  = time.Second
	// maxCursorShapes 是形状缓存的上限，超过后清空重来（Controller 那边按新 id 重新缓存）。
	maxCursorShapes = 256
	// cursorBacklog：cursor 通道积压超过这么多字节时不再发送位置（只有最新的位置有用）。
	cursorBacklog = 64 << 10
)

type cursorState struct {
	displays map[string]*displayCursor
	// ids 按形状内容（sha256）找 id；shapes 是已编码的形状。
	ids    map[[32]byte]uint32
	shapes map[uint32]*portalv1.CursorShape
	next   uint32
}

type displayCursor struct {
	cur desktop.Cursor
	// shape 与 id 对应：cur.Shape 换了值（或缓存被清空）之后重新查 id。
	shape *desktop.CursorShape
	id    uint32
	gen   int
	timer *time.Timer
}

// cursorConn 是一个 Controller 的 cursor 通道。
type cursorConn struct {
	dc  *webrtc.DataChannel
	seq uint32
	// sent 记录已经推送过的形状 id。
	sent map[uint32]bool
}

// onCursor 记下显示器的光标状态，发给正在观看的 Controller。
func (p *Portal) onCursor(displayID string, cur desktop.Cursor) {
	if p.cursor.displays == nil {
		p.cursor.displays = map[string]*displayCursor{}
	}
	d := p.cursor.displays[displayID]
	if d == nil {
		d = &displayCursor{}
		p.cursor.displays[displayID] = d
	}
	d.cur = cur
	d.gen++
	p.pushCursor(displayID)
	// 位置走不重传的通道：停下之后补发两次，最后一条丢了也能收敛。
	gen := d.gen
	if d.timer != nil {
		d.timer.Stop()
	}
	d.timer = time.AfterFunc(cursorResendShort, func() {
		p.post(func() {
			if d.gen != gen {
				return
			}
			p.pushCursor(displayID)
			p.after(cursorResendLong-cursorResendShort, func() {
				if d.gen == gen {
					p.pushCursor(displayID)
				}
			})
		})
	})
}

// pushCursor 把显示器的光标发给所有正在观看它的 Controller。
func (p *Portal) pushCursor(displayID string) {
	for _, id := range p.order {
		if c := p.controllers[id]; c.phase == phaseAdmitted && c.watching == displayID {
			p.sendCursor(c)
		}
	}
}

// sendCursor 把 c 正在观看的显示器的光标发给 c：形状没推送过时先经 control 推送。
func (p *Portal) sendCursor(c *controller) {
	cc := c.cursor
	if cc == nil || c.peer == nil || c.watching == "" {
		return
	}
	d := p.cursor.displays[c.watching]
	if d == nil {
		return
	}
	id := p.displayShapeID(d)
	if id != 0 && !cc.sent[id] {
		if c.peer.SendControl(controlEvent(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_CursorShape{CursorShape: p.cursor.shapes[id]}})) != nil {
			return
		}
		cc.sent[id] = true
	}
	if cc.dc.ReadyState() != webrtc.DataChannelStateOpen || cc.dc.BufferedAmount() > cursorBacklog {
		return
	}
	cc.seq++
	b, err := proto.Marshal(&portalv1.CursorUpdate{
		Seq: cc.seq, DisplayId: c.watching, X: float32(d.cur.X), Y: float32(d.cur.Y), Visible: d.cur.Visible, ShapeId: id, Hidden: d.cur.Hidden,
	})
	if err == nil {
		_ = cc.dc.Send(b)
	}
}

// displayShapeID 返回显示器当前形状的 id，0 表示没有形状。
func (p *Portal) displayShapeID(d *displayCursor) uint32 {
	if d.cur.Shape == nil {
		return 0
	}
	if d.shape != d.cur.Shape {
		d.shape, d.id = d.cur.Shape, p.shapeID(d.cur.Shape)
	}
	return d.id
}

// shapeID 按内容查找或登记形状；编码失败时返回 0。
func (p *Portal) shapeID(s *desktop.CursorShape) uint32 {
	if s.W <= 0 || s.H <= 0 || len(s.RGBA) < s.W*s.H*4 {
		return 0
	}
	h := sha256.New()
	_ = binary.Write(h, binary.LittleEndian, [4]int32{int32(s.W), int32(s.H), int32(s.HotX), int32(s.HotY)})
	h.Write(s.RGBA[:s.W*s.H*4])
	var key [32]byte
	h.Sum(key[:0])
	if id, ok := p.cursor.ids[key]; ok {
		return id
	}
	img := &image.NRGBA{Pix: s.RGBA, Stride: s.W * 4, Rect: image.Rect(0, 0, s.W, s.H)}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img); err != nil {
		return 0
	}
	if len(p.cursor.shapes) >= maxCursorShapes || p.cursor.ids == nil {
		p.resetCursorShapes()
	}
	p.cursor.next++
	id := p.cursor.next
	p.cursor.ids[key] = id
	p.cursor.shapes[id] = &portalv1.CursorShape{
		Id: id, Png: buf.Bytes(), Width: uint32(s.W), Height: uint32(s.H), HotX: uint32(max(s.HotX, 0)), HotY: uint32(max(s.HotY, 0)),
	}
	return id
}

// resetCursorShapes 清空形状缓存。id 继续递增，不会与 Controller 缓存里的旧 id 混淆。
func (p *Portal) resetCursorShapes() {
	p.cursor.ids = map[[32]byte]uint32{}
	p.cursor.shapes = map[uint32]*portalv1.CursorShape{}
	for _, d := range p.cursor.displays {
		d.shape, d.id = nil, 0
	}
	for _, c := range p.controllers {
		if c.cursor != nil {
			clear(c.cursor.sent)
		}
	}
}

// openCursorChannel 在通道打开后开始给 c 发送光标。View 与 Full 都可以打开。
func (p *Portal) openCursorChannel(c *controller, dc *webrtc.DataChannel, in *channelInput) {
	in.set(func([]byte) {}, nil) // 这条通道只由 Host 发送
	dc.OnOpen(func() {
		p.post(func() {
			if p.controllers[c.id] != c || !p.desktopEnabled() {
				_ = dc.Close()
				return
			}
			if old := c.cursor; old != nil && old.dc != dc {
				_ = old.dc.Close()
			}
			c.cursor = &cursorConn{dc: dc, sent: map[uint32]bool{}}
			dc.OnClose(func() {
				p.post(func() {
					if c.cursor != nil && c.cursor.dc == dc {
						c.cursor = nil
					}
				})
			})
			p.sendCursor(c)
		})
	})
}
