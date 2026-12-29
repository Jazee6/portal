package portal

import (
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/crypto"
	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
)

// Phase 是 Controller 在进入流程中的阶段。
type Phase int

const (
	// PhaseHello：已连上 Beacon，尚未发来有效 Hello。
	PhaseHello Phase = iota
	// PhaseApproval：等待 Host Approval（仅 --approve）。
	PhaseApproval
	// PhaseAdmitted：已接纳。
	PhaseAdmitted
)

const (
	phaseHello    = PhaseHello
	phaseApproval = PhaseApproval
	phaseAdmitted = PhaseAdmitted
)

type controller struct {
	id, country, region, city string
	displayName               string
	phase                     Phase
	wsOnline                  bool
	// hdrActive 是最近一次推送的“HDR 是否生效”（见 Portal.hdrActive）。
	hdrActive *bool
	// restartOnline：信令恢复后要做 ICE restart（换了 TURN 凭证时信令正好断着）。
	restartOnline       bool
	arrived, admittedAt time.Time
	approvalDeadline    time.Time

	session     *crypto.Session
	access      portalv1.AccessLevel
	resumeToken []byte
	resumed     bool

	peer  *rtc.Peer
	state rtc.State
	route rtc.Route
	// watching 是正在观看的显示器，空表示没有。
	watching string
	// webcodecs：接收路径 B（SetReceiveOptions.webcodecs），忽略这个 Controller 的 PLI / FIR。只对当前 P2P 连接有效。
	webcodecs bool
	// codecs、preferred 是 Controller 上报的除 H.264 之外愿意接收的编码与偏好（SetVideoCodecs）。
	codecs    []portalv1.VideoCodec
	preferred portalv1.VideoCodec
	// superseded：已通知它被同一 resumeToken 的新连接取代，移除时稍后才关 P2P（见 supersede）。
	superseded bool
	// auxVideo：Hello.aux_video，网页能处理第二个视频段（4:4:4 的色度辅助轨）。
	auxVideo bool
	// audio：Hello.audio，网页能播放 System Audio，offer 里加音频段。
	audio bool
	// audioMuted：Controller 把 System Audio 静音了（SetReceiveOptions.audio_muted）。只对当前 P2P 连接有效。
	audioMuted bool
	// bandwidth 是这个 Controller 最近的带宽估计（bit/s），0 表示还没有。
	bandwidth int
	// upgrade 是安排好的“经中继连上后试着换成直连”的 ICE restart（见 relay.go），upgrades 是这个连接已经试过的次数。
	upgrade  *time.Timer
	upgrades int
	// cursor 是 Controller 打开的 cursor 通道，没有时为 nil。
	cursor *cursorConn
	// rel 是相对鼠标已注入的累计位移，只在注入 goroutine 上读写（见 input.go）。
	rel relMotion
	// relGen 是 pointer 通道的代数：每打开一条加一，相对位移的累计值按代数从 0 开始（见 relMotion.use）。
	relGen atomic.Uint32
}

// maxDisplayName 是显示名的最大字符数。
const maxDisplayName = 64

// sanitizeName 去掉控制字符（防止终端转义注入）并截断。
func sanitizeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxDisplayName {
		s = string(r[:maxDisplayName])
	}
	return s
}

func (p *Portal) onEnvelope(env *portalv1.Envelope) {
	c, ok := p.controllers[env.GetFrom()]
	if !ok {
		return
	}
	switch env.GetKind() {
	case portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO:
		p.onHello(c, env.GetPayload())
	case portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL:
		p.onSignal(c, env.GetPayload())
	case portalv1.EnvelopeKind_ENVELOPE_KIND_JOIN:
		m := &portalv1.JoinMessage{}
		if proto.Unmarshal(env.GetPayload(), m) == nil {
			if req := m.GetRequest(); req != nil {
				p.join.onRequest(p, c, req)
			}
		}
	}
}

func (p *Portal) onHello(c *controller, payload []byte) {
	if c.phase != phaseHello || c.session != nil {
		return
	}
	aad := crypto.AAD(portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO, c.id, crypto.HostID)
	keyIdx := -1
	var plain []byte
	for i, k := range p.keys {
		if pt, err := crypto.Open(crypto.HelloKey(k), payload, aad); err == nil {
			keyIdx, plain = i, pt
			break
		}
	}
	if keyIdx < 0 {
		return // 没有 portalKey：直接丢弃
	}
	key := p.keys[keyIdx]
	hello := &portalv1.Hello{}
	if proto.Unmarshal(plain, hello) != nil || len(hello.GetPublicKey()) != 32 {
		return
	}
	// Beacon 可以把截获的 Hello 换个 controllerId 重放；同一临时公钥只接受一次。
	if p.seenHello[string(hello.GetPublicKey())] {
		return
	}
	p.seenHello[string(hello.GetPublicKey())] = true
	p.join.onHello(p, c.id, p.keyGen-uint64(keyIdx))

	if hello.GetProtocol().GetMajor() != Protocol.GetMajor() {
		p.rejectHello(c, key, portalv1.ErrorCode_ERROR_CODE_PROTOCOL_INCOMPATIBLE)
		return
	}
	var resume *resumeEntry
	if t := hello.GetResumeToken(); len(t) > 0 {
		e, ok := p.resume[string(t)]
		if !ok {
			p.rejectHello(c, key, portalv1.ErrorCode_ERROR_CODE_RESUME_INVALID)
			return
		}
		resume = &e
	} else if keyIdx > 0 {
		p.rejectHello(c, key, portalv1.ErrorCode_ERROR_CODE_LINK_ROTATED)
		return
	}

	eph := crypto.NewEphemeral()
	session, err := crypto.DeriveSession(key, eph, hello.GetPublicKey(), true)
	if err != nil {
		return
	}
	p.sendHello(c, key, &portalv1.HelloReply{Reply: &portalv1.HelloReply_Ack{Ack: &portalv1.HelloAck{
		Protocol:     Protocol,
		HostVersion:  p.cfg.HostVersion,
		PublicKey:    eph.PublicKey().Bytes(),
		Capabilities: p.cfg.Capabilities,
		Os:           runtime.GOOS,
	}}})
	c.session = session
	c.displayName = sanitizeName(hello.GetDisplayName())
	c.auxVideo = hello.GetAuxVideo()
	c.audio = hello.GetAudio()

	switch {
	case resume != nil:
		if old := resume.controllerID; old != "" && old != c.id {
			p.supersede(old)
		}
		p.admit(c, resume.access, []byte(hello.GetResumeToken()))
	case p.cfg.Approve:
		c.phase = phaseApproval
		c.approvalDeadline = time.Now().Add(p.cfg.ApprovalTimeout)
		p.approvals = append(p.approvals, c.id)
		p.sendSignal(c, &portalv1.SignalMessage{Message: &portalv1.SignalMessage_ApprovalPending{ApprovalPending: &portalv1.ApprovalPending{
			TimeoutSeconds: uint32(p.cfg.ApprovalTimeout / time.Second),
		}}})
		id := c.id
		p.after(p.cfg.ApprovalTimeout, func() { p.reject(id, portalv1.ErrorCode_ERROR_CODE_APPROVAL_TIMEOUT) })
		p.publish(&Notice{Kind: NoticeApprovalRequested, Controller: c.view()})
	default:
		p.admit(c, p.cfg.Access, nil)
	}
}

func (p *Portal) rejectHello(c *controller, key []byte, code portalv1.ErrorCode) {
	p.sendHello(c, key, &portalv1.HelloReply{Reply: &portalv1.HelloReply_Reject{Reject: &portalv1.HelloReject{
		Code: code, Protocol: Protocol, HostVersion: p.cfg.HostVersion,
	}}})
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Kick{Kick: &portalv1.Kick{ControllerId: c.id}}})
	p.remove(c.id)
	p.publish(nil)
}

// admit 接纳 Controller。token 非空表示凭 resumeToken 续连。
func (p *Portal) admit(c *controller, access portalv1.AccessLevel, token []byte) {
	c.resumed = token != nil
	if token == nil {
		token = crypto.RandomBytes(32)
	}
	p.resume[string(token)] = resumeEntry{access: access, displayName: c.displayName, controllerID: c.id}
	c.phase, c.access, c.resumeToken, c.admittedAt = phaseAdmitted, access, token, time.Now()
	p.sendSignal(c, &portalv1.SignalMessage{Message: &portalv1.SignalMessage_Admitted{Admitted: &portalv1.Admitted{
		AccessLevel: access, ResumeToken: token, Resumed: c.resumed,
	}}})
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Admit{Admit: &portalv1.Admit{ControllerId: c.id}}})
	p.publish(&Notice{Kind: NoticeAdmitted, Controller: c.view()})
	p.onAdmittedDriver(c)

	if p.iceValid() {
		p.startPeer(c)
	} else {
		p.after(p.cfg.ICEWait, func() {
			if p.controllers[c.id] == c && c.peer == nil {
				p.startPeer(c)
			}
		})
	}
	if p.cfg.OneTime && !c.resumed {
		p.rotate()
	}
}

// reject 拒绝等待 Approval 的 Controller（主动拒绝或超时）。
func (p *Portal) reject(id string, code portalv1.ErrorCode) {
	c, ok := p.controllers[id]
	if !ok || c.phase != phaseApproval {
		return
	}
	p.sendSignal(c, &portalv1.SignalMessage{Message: &portalv1.SignalMessage_Rejected{Rejected: &portalv1.Rejected{Code: code}}})
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Kick{Kick: &portalv1.Kick{ControllerId: id}}})
	p.remove(id)
	kind := NoticeRejected
	if code == portalv1.ErrorCode_ERROR_CODE_APPROVAL_TIMEOUT {
		kind = NoticeApprovalTimeout
	}
	p.publish(&Notice{Kind: kind, Controller: c.view()})
}

func (p *Portal) decide(id string, access portalv1.AccessLevel) {
	c, ok := p.controllers[id]
	if !ok || c.phase != phaseApproval {
		return
	}
	if access == portalv1.AccessLevel_ACCESS_LEVEL_UNSPECIFIED {
		p.reject(id, portalv1.ErrorCode_ERROR_CODE_APPROVAL_DENIED)
		return
	}
	p.approvals = removeString(p.approvals, id)
	p.admit(c, access, nil)
}

func removeString(s []string, v string) []string {
	out := s[:0]
	for _, x := range s {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

func (p *Portal) iceValid() bool {
	if p.ice == nil {
		return false
	}
	exp := p.ice.GetExpiresAtUnixMs()
	return exp == 0 || time.UnixMilli(exp).After(time.Now().Add(time.Minute))
}

// onIceServers 处理 Beacon 下发的 ICE 服务器。Beacon 每次接纳都会重发 Host 的凭证，过期时间变了才是续期：
// 已有的连接都换上新配置，其中经 TURN 中继的做 ICE restart，否则旧凭证过期后中继分配无法续期。
func (p *Portal) onIceServers(ice *portalv1.IceServers) {
	old := p.ice
	p.ice = ice
	if iceRenewed(old, ice) {
		servers := rtc.ICEServers(ice)
		for _, id := range p.order {
			c := p.controllers[id]
			if c.peer == nil {
				continue
			}
			restart := c.state == rtc.Connected && c.route == rtc.RouteTURN
			if restart && !c.wsOnline {
				// 对方暂时收不到新的 offer：现在重启会打断还能用的中继，等它回到 Beacon 再做（见 onJoined）。
				restart, c.restartOnline = false, true
			}
			peer := c.peer
			peer.Do(func() {
				if err := peer.SetICEServers(servers, restart); err != nil {
					p.peerError(c, err)
				}
			})
		}
	}
	p.startPeers()
}

// iceRenewed 判断是否换了新的 TURN 凭证。只有 STUN（未配置 TURN 或超出配额）时不算。
func iceRenewed(old, ice *portalv1.IceServers) bool {
	exp := ice.GetExpiresAtUnixMs()
	return old != nil && exp > 0 && exp != old.GetExpiresAtUnixMs()
}

// startPeers 为已接纳但还没有 PeerConnection 的 Controller 建立连接。
func (p *Portal) startPeers() {
	for _, id := range p.order {
		if c := p.controllers[id]; c.phase == phaseAdmitted && c.peer == nil {
			p.startPeer(c)
		}
	}
}

func (p *Portal) startPeer(c *controller) {
	var ice *portalv1.IceServers
	if p.iceValid() {
		ice = p.ice
	}
	mine := func() bool { return p.controllers[c.id] == c }
	peer, err := rtc.NewPeer(p.cfg.WebRTC, rtc.ICEServers(ice), rtc.Options{Video: p.desktopEnabled(), AuxVideo: p.desktopEnabled() && c.auxVideo, Audio: p.audioEnabled() && c.audio, StartBitRate: desktop.StartBitRate, MaxBitRate: desktop.MaxBitRate}, rtc.Handlers{
		Signal: func(m *portalv1.SignalMessage) {
			p.post(func() {
				if mine() {
					p.sendSignal(c, m)
				}
			})
		},
		State: func(s rtc.State, r rtc.Route) {
			p.post(func() {
				if !mine() {
					return
				}
				c.state, c.route = s, r
				p.scheduleUpgrade(c)
				if s == rtc.Closed {
					p.remove(c.id)
					p.publish(&Notice{Kind: NoticeLeft, Controller: c.view()})
					return
				}
				p.publish(&Notice{Kind: NoticeConnected, Controller: c.view()})
			})
		},
		Control: func(req *portalv1.ControlRequest) *portalv1.ControlHostMessage {
			return p.syncControl(c, req)
		},
		ControlOpen: func() {
			p.post(func() {
				if mine() && c.peer != nil && p.desktopEnabled() {
					_ = c.peer.SendControl(p.driverMessage(c))
					_ = c.peer.SendControl(p.qualityMessage())
					p.sendSettings(c)
				}
			})
		},
		Keyframe: func() {
			p.post(func() {
				if mine() && c.watching != "" && !c.webcodecs {
					p.desktop.Keyframe(c.watching)
				}
			})
		},
		Bandwidth: func(bps int) {
			p.post(func() {
				if mine() && c.peer != nil && c.peer.Video() != nil && p.desktopEnabled() {
					p.onBandwidth(c, bps)
				}
			})
		},
		DataChannel: func(dc *webrtc.DataChannel) {
			in := acceptChannel(dc)
			p.post(func() {
				if !mine() {
					_ = dc.Close()
					return
				}
				p.onDataChannel(c, dc, in)
			})
		},
	})
	if err != nil {
		p.publish(&Notice{Kind: NoticeError, Err: err, Controller: c.view()})
		return
	}
	c.peer = peer
	c.webcodecs, c.audioMuted, c.bandwidth = false, false, 0
	c.upgrades = 0
}

func (p *Portal) onSignal(c *controller, payload []byte) {
	if c.session == nil || c.peer == nil {
		return
	}
	pt, err := crypto.Open(c.session.C2H, payload, crypto.AAD(portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL, c.id, crypto.HostID))
	if err != nil {
		return
	}
	m := &portalv1.SignalMessage{}
	if proto.Unmarshal(pt, m) != nil {
		return
	}
	peer := c.peer
	peer.Do(func() { _ = peer.HandleSignal(m) })
}

// peerError 提示 c 的连接出错；在任意 goroutine 上调用。
func (p *Portal) peerError(c *controller, err error) {
	p.post(func() { p.publish(&Notice{Kind: NoticeError, Err: err, Controller: c.view()}) })
}

func (p *Portal) sendEnvelope(to string, kind portalv1.EnvelopeKind, payload []byte) {
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Envelope{Envelope: &portalv1.Envelope{
		From: crypto.HostID, To: to, Kind: kind, Payload: payload,
	}}})
}

func (p *Portal) sendHello(c *controller, key []byte, reply *portalv1.HelloReply) {
	b, _ := proto.Marshal(reply)
	kind := portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO
	p.sendEnvelope(c.id, kind, crypto.Seal(crypto.HelloKey(key), b, crypto.AAD(kind, crypto.HostID, c.id)))
}

func (p *Portal) sendSignal(c *controller, m *portalv1.SignalMessage) {
	b, _ := proto.Marshal(m)
	kind := portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL
	p.sendEnvelope(c.id, kind, crypto.Seal(c.session.H2C, b, crypto.AAD(kind, crypto.HostID, c.id)))
}

func (p *Portal) sendJoin(id string, m *portalv1.JoinMessage) {
	b, _ := proto.Marshal(m)
	p.sendEnvelope(id, portalv1.EnvelopeKind_ENVELOPE_KIND_JOIN, b)
}
