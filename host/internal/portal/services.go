package portal

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"portal.vuiki.com/host/internal/files"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
	"portal.vuiki.com/host/internal/shell"
)

// syncControl 在事件循环上处理 control 请求（需要读取 Access Level），供 Pion 回调同步等待。
func (p *Portal) syncControl(c *controller, req *portalv1.ControlRequest) *portalv1.ControlHostMessage {
	ch := make(chan *portalv1.ControlHostMessage, 1)
	p.post(func() { ch <- p.handleControl(c, req) })
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		return nil
	}
}

func (p *Portal) hasCapability(cap portalv1.Capability) bool {
	return slices.Contains(p.cfg.Capabilities, cap)
}

// capabilityError 检查 Controller 能否使用某项 Capability。Shell 与 Files 只对 Full 开放。
func (p *Portal) capabilityError(c *controller, cap portalv1.Capability) portalv1.ErrorCode {
	switch {
	case !p.hasCapability(cap):
		return portalv1.ErrorCode_ERROR_CODE_CAPABILITY_DISABLED
	case p.controllers[c.id] != c || c.access != portalv1.AccessLevel_ACCESS_LEVEL_FULL:
		return portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED
	}
	return portalv1.ErrorCode_ERROR_CODE_UNSPECIFIED
}

func controlError(id uint32, code portalv1.ErrorCode, msg string) *portalv1.ControlHostMessage {
	return controlResponse(&portalv1.ControlResponse{Id: id, Result: &portalv1.ControlResponse_Error{Error: &portalv1.Error{Code: code, Message: msg}}})
}

func controlResponse(r *portalv1.ControlResponse) *portalv1.ControlHostMessage {
	return &portalv1.ControlHostMessage{Message: &portalv1.ControlHostMessage_Response{Response: r}}
}

func controlEvent(e *portalv1.ControlEvent) *portalv1.ControlHostMessage {
	return &portalv1.ControlHostMessage{Message: &portalv1.ControlHostMessage_Event{Event: e}}
}

func (p *Portal) handleControl(c *controller, req *portalv1.ControlRequest) *portalv1.ControlHostMessage {
	id := req.GetId()
	switch r := req.GetRequest().(type) {
	case *portalv1.ControlRequest_ListShellSessions, *portalv1.ControlRequest_CreateShellSession,
		*portalv1.ControlRequest_EndShellSession, *portalv1.ControlRequest_ResizeShellSession:
		if code := p.capabilityError(c, portalv1.Capability_CAPABILITY_SHELL); code != 0 {
			return controlError(id, code, "")
		}
		return p.handleShell(c, id, r)
	case *portalv1.ControlRequest_ListDisplays, *portalv1.ControlRequest_WatchDisplay,
		*portalv1.ControlRequest_RequestDriver, *portalv1.ControlRequest_ReleaseDriver,
		*portalv1.ControlRequest_SetQuality, *portalv1.ControlRequest_SetVideoCodecs,
		*portalv1.ControlRequest_GetVideoTiming, *portalv1.ControlRequest_SetStreamSettings,
		*portalv1.ControlRequest_SetReceiveOptions, *portalv1.ControlRequest_RequestKeyframe:
		switch {
		case !p.desktopEnabled():
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_CAPABILITY_DISABLED, "")
		case p.controllers[c.id] != c || c.phase != phaseAdmitted:
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "")
		}
		return p.handleDesktop(c, id, r)
	default:
		return controlError(id, portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown request")
	}
}

// ===== Shell =====

func (p *Portal) handleShell(c *controller, id uint32, req any) *portalv1.ControlHostMessage {
	ack := controlResponse(&portalv1.ControlResponse{Id: id, Result: &portalv1.ControlResponse_Ack{Ack: &portalv1.Ack{}}})
	shellErr := func(err error) *portalv1.ControlHostMessage {
		if errors.Is(err, shell.ErrNotFound) {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "")
		}
		if errors.Is(err, shell.ErrLimit) {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_RATE_LIMITED, err.Error())
		}
		return controlError(id, portalv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
	}
	switch r := req.(type) {
	case *portalv1.ControlRequest_ListShellSessions:
		return controlResponse(&portalv1.ControlResponse{Id: id, Result: &portalv1.ControlResponse_ShellSessions{ShellSessions: p.shellList()}})
	case *portalv1.ControlRequest_CreateShellSession:
		info, err := p.shells.Create(c.id, r.CreateShellSession.GetCols(), r.CreateShellSession.GetRows())
		if err != nil {
			return shellErr(err)
		}
		return controlResponse(&portalv1.ControlResponse{Id: id, Result: &portalv1.ControlResponse_ShellSession{ShellSession: shellInfo(info)}})
	case *portalv1.ControlRequest_EndShellSession:
		if err := p.shells.End(r.EndShellSession.GetSessionId()); err != nil {
			return shellErr(err)
		}
		return ack
	case *portalv1.ControlRequest_ResizeShellSession:
		m := r.ResizeShellSession
		if err := p.shells.Resize(c.id, m.GetSessionId(), m.GetCols(), m.GetRows()); err != nil {
			return shellErr(err)
		}
		return ack
	}
	return controlError(id, portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown request")
}

func shellInfo(i shell.Info) *portalv1.ShellSession {
	return &portalv1.ShellSession{
		Id: i.ID, Shell: i.Shell, CreatedAtUnixMs: i.CreatedAt.UnixMilli(),
		Cols: uint32(i.Cols), Rows: uint32(i.Rows), Attached: uint32(i.Attached),
	}
}

func (p *Portal) shellList() *portalv1.ShellSessionList {
	list := &portalv1.ShellSessionList{}
	for _, i := range p.shells.List() {
		list.Sessions = append(list.Sessions, shellInfo(i))
	}
	return list
}

// broadcastShell 把 Shell 事件推送给所有能使用 Shell 的 Controller。
func (p *Portal) broadcastShell(e *portalv1.ControlEvent) {
	if !p.hasCapability(portalv1.Capability_CAPABILITY_SHELL) {
		return
	}
	m := controlEvent(e)
	for _, id := range p.order {
		c := p.controllers[id]
		if c.phase == phaseAdmitted && c.peer != nil && c.access == portalv1.AccessLevel_ACCESS_LEVEL_FULL {
			_ = c.peer.SendControl(m)
		}
	}
}

func (p *Portal) onShellsChanged() {
	p.broadcastShell(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_ShellSessionsChanged{ShellSessionsChanged: p.shellList()}})
}

func (p *Portal) onShellExited(id string, code int) {
	p.broadcastShell(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_ShellSessionExited{ShellSessionExited: &portalv1.ShellSessionExited{
		SessionId: id, ExitCode: int32(code),
	}}})
}

// ===== Controller 创建的 DataChannel =====

// maxEarlyInput 是通道接入完成之前最多缓存的输入字节数。
const maxEarlyInput = 1 << 20

// channelInput 在 Pion 的回调里同步注册 OnMessage（之后注册会丢消息），
// 接入完成之前到达的消息先缓存，接入后按顺序交给 handler。
// 缓存超过 maxEarlyInput 时关闭通道而不是丢弃中间的消息：已缓存的是连续的前缀，
// 上传可以凭 resume_transfer_id 从已写入的位置续传，Shell 则重新接入。
type channelInput struct {
	mu       sync.Mutex
	handler  func([]byte)
	pending  [][]byte
	size     int
	overflow bool
	// replaying：set 正在另一个 goroutine 上回放，期间到达的消息继续缓存，排在回放之后。
	replaying bool
	// onOverflow 关闭通道。
	onOverflow func()
}

func acceptChannel(dc *webrtc.DataChannel) *channelInput {
	in := &channelInput{onOverflow: func() { go func() { _ = dc.Close() }() }}
	dc.OnMessage(func(m webrtc.DataChannelMessage) { in.push(m.Data) })
	return in
}

func (in *channelInput) push(b []byte) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.handler != nil {
		in.handler(b)
		return
	}
	if in.overflow {
		return
	}
	if in.size+len(b) > maxEarlyInput {
		in.overflow = true
		in.onOverflow()
		return
	}
	in.pending = append(in.pending, b)
	in.size += len(b)
}

// set 接上 handler，并按顺序交给它已缓存的消息；回放完成后调用 after（可为 nil）。
// 有缓存时在新 goroutine 上回放：handler 可能阻塞（Shell 写伪终端、fs 排队、写盘），不能占住事件循环。
// 返回的通道在回放完成、after 返回后关闭。
func (in *channelInput) set(h func([]byte), after func()) <-chan struct{} {
	done := make(chan struct{})
	in.mu.Lock()
	if len(in.pending) == 0 {
		in.install(h)
		in.mu.Unlock()
		if after != nil {
			after()
		}
		close(done)
		return done
	}
	in.replaying = true
	in.mu.Unlock()
	go func() {
		defer close(done)
		for {
			in.mu.Lock()
			batch := in.pending
			in.pending, in.size = nil, 0
			if len(batch) == 0 {
				in.replaying = false
				in.install(h)
				in.mu.Unlock()
				break
			}
			in.mu.Unlock()
			for _, b := range batch {
				h(b)
			}
		}
		if after != nil {
			after()
		}
	}()
	return done
}

// install 在 mu 下设置 handler。溢出之后的消息已经丢失，不再交给 handler，避免数据错位。
func (in *channelInput) install(h func([]byte)) {
	if !in.overflow {
		in.handler = h
	}
}

// onDataChannel 处理 Controller 创建的通道：fs、shell:<id>、file:<id>、pointer、input、clipboard、cursor。
func (p *Portal) onDataChannel(c *controller, dc *webrtc.DataChannel, in *channelInput) {
	label := dc.Label()
	if label == "cursor" {
		// View 也能观看，所以也收光标；其他 Desktop 通道只对 Full 开放。
		if !p.desktopEnabled() {
			_ = dc.Close()
			return
		}
		p.openCursorChannel(c, dc, in)
		return
	}
	var cap portalv1.Capability
	switch {
	case label == "fs", strings.HasPrefix(label, "file:"):
		cap = portalv1.Capability_CAPABILITY_FILES
	case strings.HasPrefix(label, "shell:"):
		cap = portalv1.Capability_CAPABILITY_SHELL
	case label == "pointer", label == "input", label == "clipboard":
		cap = portalv1.Capability_CAPABILITY_DESKTOP
	}
	if cap == portalv1.Capability_CAPABILITY_UNSPECIFIED || p.capabilityError(c, cap) != 0 {
		_ = dc.Close()
		return
	}
	switch cap {
	case portalv1.Capability_CAPABILITY_SHELL:
		p.openShellChannel(c, dc, in, strings.TrimPrefix(label, "shell:"))
		return
	case portalv1.Capability_CAPABILITY_DESKTOP:
		if label == "clipboard" {
			p.openClipboardChannel(c, dc, in)
		} else {
			p.openInputChannel(c, dc, in)
		}
		return
	}
	p.openFilesChannel(c, dc, in)
}

// openFilesChannel 在通道打开后接入 fs 或 file:<transferId>。
func (p *Portal) openFilesChannel(c *controller, dc *webrtc.DataChannel, in *channelInput) {
	label := dc.Label()
	dc.OnOpen(func() {
		p.post(func() {
			if p.capabilityError(c, portalv1.Capability_CAPABILITY_FILES) != 0 || c.peer == nil {
				_ = dc.Close()
				return
			}
			sink, maxMsg := rtc.NewSender(dc), c.peer.MaxMessageSize()
			attach := func(handler func([]byte), closeFn func()) {
				dc.OnClose(closeFn)
				// 已缓存的上传数据先写完再关闭，续传才能从写入的位置继续。
				in.set(handler, func() {
					if s := dc.ReadyState(); s == webrtc.DataChannelStateClosing || s == webrtc.DataChannelStateClosed {
						closeFn()
					}
				})
			}
			if label == "fs" {
				conn := p.files.OpenFs(c.id, sink, maxMsg)
				attach(conn.Handle, conn.Close)
				return
			}
			// 接入传输要拿它的锁，磁盘挂起时可能一直等：不占住事件循环。
			go func() {
				f, err := p.files.AttachFile(c.id, strings.TrimPrefix(label, "file:"), sink, maxMsg)
				if err != nil {
					_ = dc.Close()
					return
				}
				attach(f.Write, f.Close)
				p.post(func() {
					// 接入期间离开或降为 View 的，DetachController 可能没赶上这条通道。
					if p.controllers[c.id] != c || p.capabilityError(c, portalv1.Capability_CAPABILITY_FILES) != 0 {
						f.Close()
					}
				})
			}()
		})
	})
}

var _ files.Sink = (*rtc.Sender)(nil)

// openShellChannel 在通道打开后把它接入 Shell Session：先回放回滚缓冲，再接实时输出。
func (p *Portal) openShellChannel(c *controller, dc *webrtc.DataChannel, in *channelInput, id string) {
	if !p.shells.Exists(id) {
		_ = dc.Close()
		return
	}
	// OnOpen 在通道已打开时也会调用；接入回到事件循环上重新检查权限（期间可能被降为 View）。
	dc.OnOpen(func() {
		p.post(func() {
			if p.capabilityError(c, portalv1.Capability_CAPABILITY_SHELL) != 0 {
				_ = dc.Close()
				return
			}
			att, err := p.shells.Attach(c.id, id, rtc.NewSender(dc))
			if err != nil {
				_ = dc.Close()
				return
			}
			dc.OnClose(att.Close)
			in.set(att.Write, func() {
				if s := dc.ReadyState(); s == webrtc.DataChannelStateClosing || s == webrtc.DataChannelStateClosed {
					att.Close()
				}
			})
		})
	})
}
