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

// allocateRetry 是申请编号后等待 NameplateAllocated 的时间，超时重新申请（请求或回复可能丢在断线前后）。
var allocateRetry = 15 * time.Second

// joinState 是 Join Code 的状态（docs/architecture.md §4.3）。
type joinState struct {
	enabled    bool // 未传 --no-join-code
	paused     bool // 连续失败后暂停，按 j 恢复
	allocating bool
	// allocSeq 是最近一次申请编号的序号，用来认出过期的重试。
	allocSeq uint64

	// 当前展示的 Join Code。
	nameplate, password string
	// 已被解析、等待 JoinRequest 的编号 → 密码。
	pending map[string]string
	// 已完成 CPace、等待有效 Hello 的 controllerId → 签发 JoinGrant 时 portalKey 的代数（Portal.keyGen）。
	awaiting map[string]uint64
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
	j.allocSeq++
	seq := j.allocSeq
	p.after(allocateRetry, func() {
		// 离线时不重试：重连后 onOnline 会重新申请。
		if j.allocating && j.allocSeq == seq && j.active() && p.online {
			j.allocate(p)
		}
	})
}

// onRoster 用 Beacon 记录的编号（nil 表示旧版 Beacon，不知道）核对当前的 Join Code：对不上说明编号在断线前后已被解析，
// 通知丢了，按刚被解析处理：换新码，旧密码再留一会儿给正在路上的 JoinRequest。
func (j *joinState) onRoster(p *Portal, nameplate *string) {
	if nameplate != nil && j.nameplate != "" && *nameplate != j.nameplate {
		j.onResolved(p, j.nameplate)
	}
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
	if !j.active() || n == "" || n != j.nameplate {
		return // 已由 JoinRequest 消耗，或已过期
	}
	// 直接取当前的码，不经 consume：Beacon 会复用刚释放的编号，pending 里可能还留着同一编号的旧密码。
	// 新的解析代表当前这组码，旧的等待随之作废。
	pw := j.password
	j.nameplate, j.password = "", ""
	j.allocate(p)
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
	if _, ok := j.awaiting[c.id]; ok || c.phase != phaseHello || c.session != nil {
		return
	}
	switch {
	case !j.enabled:
		fail(portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_INVALID)
		return
	case j.paused:
		fail(portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_PAUSED)
		return
	case j.failures+len(j.awaiting) >= MaxJoinFailures:
		// 还没有结果的尝试也占失败名额：否则同时开多条连接，在 JoinTimeout 内能猜远超 MaxJoinFailures 次。
		fail(portalv1.ErrorCode_ERROR_CODE_RATE_LIMITED)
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
		j.awaiting = map[string]uint64{}
	}
	j.awaiting[c.id] = p.keyGen
	id := c.id
	p.after(p.cfg.JoinTimeout, func() {
		if _, ok := j.awaiting[id]; !ok {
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

// onHello：Join 之后收到了该 Controller 的有效 Hello，gen 是解开它的 portalKey 的代数。用当前 portalKey 解开才算成功；
// 用比 JoinGrant 里更旧的 portalKey 解开说明对方没解开 JoinGrant（拿着泄露的旧链接来抵消猜错），计为失败。
// JoinGrant 之后 Host 又做了 Rotation 时不算成功也不算失败。
func (j *joinState) onHello(p *Portal, id string, gen uint64) {
	grant, ok := j.awaiting[id]
	if !ok {
		return
	}
	delete(j.awaiting, id)
	switch {
	case gen < grant:
		j.failure(p)
		return
	case gen == p.keyGen:
		j.failures = 0
	}
	p.publish(nil)
}

// onControllerGone：等待 Hello 期间离开计为一次失败。
func (j *joinState) onControllerGone(p *Portal, id string) {
	if _, ok := j.awaiting[id]; ok {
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
