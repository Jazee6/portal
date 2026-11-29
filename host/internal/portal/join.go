package portal

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"time"

	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/crypto"
	"portal.vuiki.com/host/internal/crypto/cpace"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// pendingTTL 是编号被解析之后、等待对应 JoinRequest 的时间。
const pendingTTL = 60 * time.Second

// joinState 是 Join Code 的状态（docs/architecture.md §4.3）。
type joinState struct {
	enabled    bool // 未传 --no-join-code
	paused     bool // 连续失败后暂停，按 j 恢复
	allocating bool

	// 当前展示的 Join Code。
	nameplate, password string
	// 已被解析、等待 JoinRequest 的编号 → 密码。
	pending map[string]string
	// 已完成 CPace、等待有效 Hello 的 controllerId。
	awaiting map[string]bool
	failures int
}

// newPassword 生成 6 位数字密码。
func newPassword() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func (j *joinState) code() string {
	if j.nameplate == "" {
		return ""
	}
	return j.nameplate + "-" + j.password
}

func (j *joinState) active() bool { return j.enabled && !j.paused }

func (j *joinState) allocate(p *Portal) {
	j.allocating = true
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_AllocateNameplate{AllocateNameplate: &portalv1.AllocateNameplate{}}})
}

func (j *joinState) onOnline(p *Portal) {
	if j.active() && j.nameplate == "" {
		j.allocate(p)
	}
}

func (j *joinState) onAllocated(p *Portal, n string) {
	j.allocating = false
	if !j.active() {
		p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_ReleaseNameplate{ReleaseNameplate: &portalv1.ReleaseNameplate{}}})
		return
	}
	j.nameplate, j.password = n, newPassword()
	p.publish(&Notice{Kind: NoticeJoinCode})
}

// consume 取出编号对应的密码并使其作废；当前编号被消耗时申请新的。
func (j *joinState) consume(p *Portal, n string) (string, bool) {
	if pw, ok := j.pending[n]; ok {
		delete(j.pending, n)
		return pw, true
	}
	if n == "" || n != j.nameplate {
		return "", false
	}
	pw := j.password
	j.nameplate, j.password = "", ""
	j.allocate(p)
	return pw, true
}

func (j *joinState) onResolved(p *Portal, n string) {
	if !j.active() || n != j.nameplate {
		return // 已由 JoinRequest 消耗，或已过期
	}
	pw, _ := j.consume(p, n)
	if j.pending == nil {
		j.pending = map[string]string{}
	}
	j.pending[n] = pw
	p.after(pendingTTL, func() {
		if j.pending[n] == pw {
			delete(j.pending, n)
		}
	})
	p.publish(&Notice{Kind: NoticeJoinCode})
}

func (j *joinState) onRequest(p *Portal, c *controller, req *portalv1.JoinRequest) {
	fail := func(code portalv1.ErrorCode) {
		p.sendJoin(c.id, &portalv1.JoinMessage{Message: &portalv1.JoinMessage_Failed{Failed: &portalv1.JoinFailed{Code: code}}})
	}
	if c.phase != phaseHello || c.session != nil || j.awaiting[c.id] {
		return
	}
	switch {
	case !j.enabled:
		fail(portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_INVALID)
		return
	case j.paused:
		fail(portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_PAUSED)
		return
	}
	pw, ok := j.consume(p, req.GetNameplate())
	if !ok {
		fail(portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_INVALID)
		return
	}
	params := crypto.JoinParams(pw, p.cfg.PortalID, req.GetNameplate(), c.id)
	yb, isk, err := cpace.Respond(params, req.GetShare())
	if err != nil {
		j.failure(p)
		fail(portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_INVALID)
		return
	}
	grant, _ := proto.Marshal(&portalv1.JoinGrant{PortalId: p.cfg.PortalID, PortalKey: p.keys[0]})
	p.sendJoin(c.id, &portalv1.JoinMessage{Message: &portalv1.JoinMessage_Response{Response: &portalv1.JoinResponse{
		Share:       yb,
		SealedGrant: crypto.Seal(crypto.JoinKey(isk), grant, crypto.JoinGrantAAD(c.id)),
	}}})
	if j.awaiting == nil {
		j.awaiting = map[string]bool{}
	}
	j.awaiting[c.id] = true
	id := c.id
	p.after(p.cfg.JoinTimeout, func() {
		if !j.awaiting[id] {
			return
		}
		delete(j.awaiting, id)
		j.failure(p)
		if c, ok := p.controllers[id]; ok && c.phase == phaseHello {
			p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Kick{Kick: &portalv1.Kick{ControllerId: id}}})
			p.remove(id)
			p.publish(nil)
		}
	})
	p.publish(&Notice{Kind: NoticeJoinCode})
}

// onHello：Join 之后收到了该 Controller 的有效 Hello。用当前 portalKey 解开才算成功。
func (j *joinState) onHello(p *Portal, id string, currentKey bool) {
	if !j.awaiting[id] {
		return
	}
	delete(j.awaiting, id)
	if currentKey {
		j.failures = 0
	}
	p.publish(nil)
}

// onControllerGone：等待 Hello 期间离开计为一次失败。
func (j *joinState) onControllerGone(p *Portal, id string) {
	if j.awaiting[id] {
		delete(j.awaiting, id)
		j.failure(p)
	}
}

func (j *joinState) failure(p *Portal) {
	j.failures++
	if j.failures < MaxJoinFailures || j.paused {
		p.publish(nil)
		return
	}
	j.paused = true
	j.nameplate, j.password, j.pending = "", "", nil
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_ReleaseNameplate{ReleaseNameplate: &portalv1.ReleaseNameplate{}}})
	p.publish(&Notice{Kind: NoticeJoinPaused})
}

func (j *joinState) resume(p *Portal) {
	if !j.enabled || !j.paused {
		return
	}
	j.paused, j.failures = false, 0
	if p.online {
		j.allocate(p)
	}
	p.publish(&Notice{Kind: NoticeJoinCode})
}

func (j *joinState) onRotate(p *Portal) {
	j.pending = nil
	if !j.active() {
		return
	}
	j.nameplate, j.password = "", ""
	if p.online {
		j.allocate(p)
	}
}
