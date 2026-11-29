package portal

import (
	"slices"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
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
	return &portalv1.ControlHostMessage{Message: &portalv1.ControlHostMessage_Response{Response: &portalv1.ControlResponse{
		Id: id, Result: &portalv1.ControlResponse_Error{Error: &portalv1.Error{Code: code, Message: msg}},
	}}}
}

func (p *Portal) handleControl(c *controller, req *portalv1.ControlRequest) *portalv1.ControlHostMessage {
	switch req.GetRequest().(type) {
	case *portalv1.ControlRequest_ListShellSessions, *portalv1.ControlRequest_CreateShellSession,
		*portalv1.ControlRequest_EndShellSession, *portalv1.ControlRequest_ResizeShellSession:
		if code := p.capabilityError(c, portalv1.Capability_CAPABILITY_SHELL); code != 0 {
			return controlError(req.GetId(), code, "")
		}
		// Shell Session 见 roadmap M1 §6。
		return controlError(req.GetId(), portalv1.ErrorCode_ERROR_CODE_CAPABILITY_DISABLED, "shell not implemented")
	default:
		return controlError(req.GetId(), portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown request")
	}
}

// onDataChannel 处理 Controller 创建的通道：fs、shell:<id>、file:<id>。
func (p *Portal) onDataChannel(c *controller, dc *webrtc.DataChannel) {
	label := dc.Label()
	var cap portalv1.Capability
	switch {
	case label == "fs", strings.HasPrefix(label, "file:"):
		cap = portalv1.Capability_CAPABILITY_FILES
	case strings.HasPrefix(label, "shell:"):
		cap = portalv1.Capability_CAPABILITY_SHELL
	}
	if cap == portalv1.Capability_CAPABILITY_UNSPECIFIED || p.capabilityError(c, cap) != 0 {
		_ = dc.Close()
		return
	}
	// Shell 与 Files 见 roadmap M1 §6、§7。
	_ = dc.Close()
}
