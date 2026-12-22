package portal

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/beacon"
	"portal.vuiki.com/host/internal/crypto"
	"portal.vuiki.com/host/internal/crypto/cpace"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// hub 是内存中的假 Beacon：按 PortalDO 的规则在 Host 与模拟 Controller 之间转发。
type hub struct {
	t      *testing.T
	events chan beacon.Event

	mu          sync.Mutex
	controllers map[string]*sim
	frames      []*portalv1.HostFrame
	nameplates  int
	// dropAllocates：丢掉前几次 AllocateNameplate（不回复）。
	dropAllocates int
	admitted      map[string]bool
	sent          map[string][]byte // 每个 Controller 最近发出的 payload
}

func newHub(t *testing.T) *hub {
	return &hub{t: t, events: make(chan beacon.Event, 256), controllers: map[string]*sim{}, admitted: map[string]bool{}, sent: map[string][]byte{}}
}

func (h *hub) Events() <-chan beacon.Event { return h.events }

func (h *hub) Send(_ context.Context, f *portalv1.HostFrame) error {
	h.mu.Lock()
	h.frames = append(h.frames, f)
	h.mu.Unlock()
	switch v := f.GetFrame().(type) {
	case *portalv1.HostFrame_Envelope:
		if s := h.get(v.Envelope.GetTo()); s != nil {
			s.deliver(&portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_Envelope{Envelope: v.Envelope}})
		}
	case *portalv1.HostFrame_Admit:
		id := v.Admit.GetControllerId()
		h.mu.Lock()
		h.admitted[id] = true
		h.mu.Unlock()
		ice := &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_IceServers{IceServers: &portalv1.IceServers{}}}
		if s := h.get(id); s != nil {
			s.deliver(ice)
		}
		h.events <- ice
	case *portalv1.HostFrame_Kick:
		id := v.Kick.GetControllerId()
		if s := h.get(id); s != nil {
			s.deliver(&portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_Disconnected{Disconnected: &portalv1.Disconnected{
				Reason: portalv1.DisconnectReason_DISCONNECT_REASON_KICKED,
			}}})
			h.leave(id)
		}
	case *portalv1.HostFrame_Close:
		h.mu.Lock()
		all := make([]*sim, 0, len(h.controllers))
		for _, s := range h.controllers {
			all = append(all, s)
		}
		h.mu.Unlock()
		for _, s := range all {
			s.deliver(&portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_Disconnected{Disconnected: &portalv1.Disconnected{
				Reason: portalv1.DisconnectReason_DISCONNECT_REASON_PORTAL_CLOSED,
			}}})
		}
		go func() { h.events <- beacon.Closed{Reason: portalv1.DisconnectReason_DISCONNECT_REASON_PORTAL_CLOSED} }()
	case *portalv1.HostFrame_AllocateNameplate:
		h.mu.Lock()
		if h.dropAllocates > 0 {
			h.dropAllocates--
			h.mu.Unlock()
			return nil
		}
		h.nameplates++
		n := fmt.Sprint(h.nameplates)
		h.mu.Unlock()
		h.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_NameplateAllocated{NameplateAllocated: &portalv1.NameplateAllocated{Nameplate: n}}}
	}
	return nil
}

func (h *hub) get(id string) *sim {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.controllers[id]
}

func (h *hub) countFrames(match func(*portalv1.HostFrame) bool) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, f := range h.frames {
		if match(f) {
			n++
		}
	}
	return n
}

// leave 模拟 Controller 与 Beacon 的连接断开。
func (h *hub) leave(id string) {
	h.mu.Lock()
	_, ok := h.controllers[id]
	delete(h.controllers, id)
	h.mu.Unlock()
	if ok {
		h.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_ControllerLeft{ControllerLeft: &portalv1.ControllerLeft{ControllerId: id}}}
	}
}

var simSeq int

// connect 模拟一个 Controller 连上 Portal。
func (h *hub) connect() *sim {
	h.mu.Lock()
	simSeq++
	s := &sim{t: h.t, hub: h, id: fmt.Sprintf("c%012d", simSeq), inbox: make(chan *portalv1.BeaconFrame, 256)}
	h.controllers[s.id] = s
	h.mu.Unlock()
	h.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_ControllerJoined{ControllerJoined: &portalv1.ControllerJoined{
		ControllerId: s.id, Country: "JP", City: "Tokyo",
	}}}
	return s
}

// sim 是用 Go 写的模拟 Controller，行为与网页端一致。
type sim struct {
	t     *testing.T
	hub   *hub
	id    string
	inbox chan *portalv1.BeaconFrame
	// out 不为空时经真实 Beacon 发送（见 e2e 测试）。
	out func(*portalv1.Envelope)

	portalKey []byte
	helloPriv []byte
	session   *crypto.Session
	controlDC *webrtc.DataChannel
	pc        *webrtc.PeerConnection
	control   chan *portalv1.ControlHostMessage
	events    []*portalv1.ControlEvent
	// rtp 是视频轨上收到的 RTP 包数；videoSSRC 是视频轨的 SSRC（收到轨之前为 0）。
	rtp       atomic.Int64
	videoSSRC atomic.Uint32
	// api 不为空时用它创建 PeerConnection（模拟不同浏览器的编码支持）。
	api *webrtc.API
	// auxVideo 是 Hello.aux_video；auxRTP 是色度辅助轨上收到的 RTP 包数（不计入 rtp）。
	auxVideo bool
	// audio 是 Hello.audio；audioRTP 是音频轨上收到的 RTP 包数（不计入 rtp）。
	audio    bool
	audioRTP atomic.Int64
	auxRTP   atomic.Int64
}

func (s *sim) deliver(f *portalv1.BeaconFrame) { s.inbox <- f }

func (s *sim) send(kind portalv1.EnvelopeKind, payload []byte) {
	if s.out != nil {
		s.out(&portalv1.Envelope{To: crypto.HostID, Kind: kind, Payload: payload})
		return
	}
	s.hub.mu.Lock()
	s.hub.sent[s.id] = payload
	s.hub.mu.Unlock()
	s.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_Envelope{Envelope: &portalv1.Envelope{
		From: s.id, To: crypto.HostID, Kind: kind, Payload: payload,
	}}}
}

// next 等待下一帧，跳过 IceServers。
func (s *sim) next(timeout time.Duration) *portalv1.BeaconFrame {
	s.t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case f := <-s.inbox:
			if f.GetIceServers() != nil {
				continue
			}
			return f
		case <-deadline:
			return nil
		}
	}
}

func (s *sim) mustNext() *portalv1.BeaconFrame {
	s.t.Helper()
	f := s.next(5 * time.Second)
	if f == nil {
		s.t.Fatalf("%s：等待 Beacon 帧超时", s.id)
	}
	return f
}

// expectSilence 断言一段时间内没有收到帧。
func (s *sim) expectSilence() {
	s.t.Helper()
	if f := s.next(300 * time.Millisecond); f != nil {
		s.t.Fatalf("%s：不应收到 %v", s.id, f)
	}
}

func linkKey(t *testing.T, link string) []byte {
	t.Helper()
	k, err := base64.RawURLEncoding.DecodeString(link[strings.LastIndex(link, "#")+1:])
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// sendHello 用 portalKey 发出 Hello，返回本次的临时私钥。
func (s *sim) sendHello(portalKey []byte, name string, resumeToken []byte) []byte {
	priv := crypto.NewEphemeral()
	b, _ := proto.Marshal(&portalv1.Hello{
		Protocol: &portalv1.ProtocolVersion{Major: 1}, DisplayName: name,
		PublicKey: priv.PublicKey().Bytes(), ResumeToken: resumeToken, AuxVideo: s.auxVideo, Audio: s.audio,
	})
	kind := portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO
	s.send(kind, crypto.Seal(crypto.HelloKey(portalKey), b, crypto.AAD(kind, s.id, crypto.HostID)))
	s.portalKey = portalKey
	s.helloPriv = priv.Bytes()
	return priv.Bytes()
}

// hello 发出 Hello 并等待 HelloReply。
func (s *sim) hello(portalKey []byte, name string, resumeToken []byte) *portalv1.HelloReply {
	s.t.Helper()
	s.sendHello(portalKey, name, resumeToken)
	env := s.mustNext().GetEnvelope()
	if env.GetKind() != portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO {
		s.t.Fatalf("期望 HELLO，收到 %v", env)
	}
	pt, err := crypto.Open(crypto.HelloKey(portalKey), env.GetPayload(), crypto.AAD(env.GetKind(), crypto.HostID, s.id))
	if err != nil {
		s.t.Fatal(err)
	}
	reply := &portalv1.HelloReply{}
	if err := proto.Unmarshal(pt, reply); err != nil {
		s.t.Fatal(err)
	}
	if ack := reply.GetAck(); ack != nil {
		priv, _ := ecdh.X25519().NewPrivateKey(s.helloPriv)
		s.session, err = crypto.DeriveSession(portalKey, priv, ack.GetPublicKey(), false)
		if err != nil {
			s.t.Fatal(err)
		}
	}
	return reply
}

// decrypt 解开一帧 SIGNAL。
func (s *sim) decrypt(f *portalv1.BeaconFrame) *portalv1.SignalMessage {
	s.t.Helper()
	env := f.GetEnvelope()
	if env.GetKind() != portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL {
		s.t.Fatalf("期望 SIGNAL，收到 %v", f)
	}
	pt, err := crypto.Open(s.session.H2C, env.GetPayload(), crypto.AAD(env.GetKind(), crypto.HostID, s.id))
	if err != nil {
		s.t.Fatal(err)
	}
	m := &portalv1.SignalMessage{}
	if err := proto.Unmarshal(pt, m); err != nil {
		s.t.Fatal(err)
	}
	return m
}

// signal 等待下一条 SIGNAL 并解密，跳过 WebRTC 协商消息。
func (s *sim) signal() *portalv1.SignalMessage {
	s.t.Helper()
	for {
		m := s.decrypt(s.mustNext())
		if m.GetIceCandidate() == nil && m.GetDescription() == nil {
			return m
		}
	}
}

func (s *sim) sendSignal(m *portalv1.SignalMessage) {
	b, _ := proto.Marshal(m)
	kind := portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL
	s.send(kind, crypto.Seal(s.session.C2H, b, crypto.AAD(kind, s.id, crypto.HostID)))
}

// admitted 等待 Admitted。
func (s *sim) admitted() *portalv1.Admitted {
	s.t.Helper()
	m := s.signal()
	if m.GetAdmitted() == nil {
		s.t.Fatalf("期望 Admitted，收到 %v", m)
	}
	return m.GetAdmitted()
}

// enter 用链接进入并等待接纳。
func (s *sim) enter(link, name string) *portalv1.Admitted {
	s.t.Helper()
	if r := s.hello(linkKey(s.t, link), name, nil); r.GetAck() == nil {
		s.t.Fatalf("Hello 被拒绝：%v", r)
	}
	return s.admitted()
}

// connectRTC 完成 WebRTC 协商，等待 control 通道打开。
func (s *sim) connectRTC() {
	s.t.Helper()
	api := s.api
	if api == nil {
		api = webrtc.NewAPI()
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = pc.Close() })
	s.pc = pc
	s.control = make(chan *portalv1.ControlHostMessage, 1024)
	opened := make(chan *webrtc.DataChannel, 1)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		count := &s.rtp
		switch {
		case tr.Kind() == webrtc.RTPCodecTypeAudio:
			count = &s.audioRTP
		case tr.ID() == "desktop-aux":
			count = &s.auxRTP
		default:
			s.videoSSRC.Store(uint32(tr.SSRC()))
		}
		go func() {
			for {
				if _, _, err := tr.ReadRTP(); err != nil {
					return
				}
				count.Add(1)
			}
		}()
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "control" {
			return
		}
		dc.OnOpen(func() { opened <- dc })
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			m := &portalv1.ControlHostMessage{}
			if proto.Unmarshal(msg.Data, m) == nil {
				s.control <- m
			}
		})
	})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		init := c.ToJSON()
		idx := uint32(*init.SDPMLineIndex)
		s.sendSignal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_IceCandidate{IceCandidate: &portalv1.IceCandidate{
			Candidate: init.Candidate, SdpMid: init.SDPMid, SdpMLineIndex: &idx,
		}}})
	})

	timeout := time.After(10 * time.Second)
	for {
		var f *portalv1.BeaconFrame
		select {
		case dc := <-opened:
			s.controlDC = dc
			return
		case f = <-s.inbox:
		case <-timeout:
			s.t.Fatal("WebRTC 连接超时")
		}
		if f.GetEnvelope() == nil {
			continue
		}
		switch v := s.decrypt(f).GetMessage().(type) {
		case *portalv1.SignalMessage_Description:
			if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: v.Description.GetSdp()}); err != nil {
				s.t.Fatal(err)
			}
			answer, err := pc.CreateAnswer(nil)
			if err != nil {
				s.t.Fatal(err)
			}
			if err := pc.SetLocalDescription(answer); err != nil {
				s.t.Fatal(err)
			}
			s.sendSignal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Description{Description: &portalv1.SessionDescription{
				Type: portalv1.SdpType_SDP_TYPE_ANSWER, Sdp: answer.SDP,
			}}})
		case *portalv1.SignalMessage_IceCandidate:
			c := v.IceCandidate
			if c.GetCandidate() == "" {
				continue
			}
			idx := uint16(c.GetSdpMLineIndex())
			_ = pc.AddICECandidate(webrtc.ICECandidateInit{Candidate: c.GetCandidate(), SDPMid: c.SdpMid, SDPMLineIndex: &idx})
		}
	}
}

// connected 进入 Portal 并完成 WebRTC。
func (h *host) connected(name string) *sim {
	h.t.Helper()
	return h.connectedWith(name, false)
}

// connectedWith 同 connected，auxVideo 为 Hello.aux_video。
func (h *host) connectedWith(name string, auxVideo bool) *sim {
	h.t.Helper()
	s := h.hub.connect()
	s.auxVideo = auxVideo
	s.enter(h.link(), name)
	s.connectRTC()
	return s
}

var reqSeq uint32

// request 在 control 通道上发送请求并等待对应的响应；期间收到的事件存入 events。
func (s *sim) request(req *portalv1.ControlRequest) *portalv1.ControlResponse {
	s.t.Helper()
	reqSeq++
	req.Id = reqSeq
	b, _ := proto.Marshal(req)
	if err := s.controlDC.Send(b); err != nil {
		s.t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-s.control:
			if r := m.GetResponse(); r != nil && r.GetId() == req.Id {
				return r
			}
			if e := m.GetEvent(); e != nil {
				s.events = append(s.events, e)
			}
		case <-deadline:
			s.t.Fatalf("%s：等待 control 响应超时", s.id)
		}
	}
}

// event 等待满足 match 的事件（包括 request 期间已收到的）。
func (s *sim) event(what string, match func(*portalv1.ControlEvent) bool) *portalv1.ControlEvent {
	s.t.Helper()
	for i, e := range s.events {
		if match(e) {
			s.events = append(s.events[:i:i], s.events[i+1:]...)
			return e
		}
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-s.control:
			if e := m.GetEvent(); e != nil {
				if match(e) {
					return e
				}
				s.events = append(s.events, e)
			}
		case <-deadline:
			s.t.Fatalf("%s：等待事件超时：%s", s.id, what)
			return nil
		}
	}
}

// join 用 Join Code 进入：运行 CPace，解开 JoinGrant 后返回 portalKey；失败返回 nil。
func (s *sim) join(portalID, nameplate, password string) ([]byte, *portalv1.JoinFailed) {
	s.t.Helper()
	params := crypto.JoinParams(password, portalID, nameplate, s.id)
	a := cpace.Start(params)
	b, _ := proto.Marshal(&portalv1.JoinMessage{Message: &portalv1.JoinMessage_Request{Request: &portalv1.JoinRequest{
		Nameplate: nameplate, Share: a.Share,
	}}})
	s.send(portalv1.EnvelopeKind_ENVELOPE_KIND_JOIN, b)
	env := s.mustNext().GetEnvelope()
	m := &portalv1.JoinMessage{}
	if env.GetKind() != portalv1.EnvelopeKind_ENVELOPE_KIND_JOIN || proto.Unmarshal(env.GetPayload(), m) != nil {
		s.t.Fatalf("期望 JOIN，收到 %v", env)
	}
	if f := m.GetFailed(); f != nil {
		return nil, f
	}
	res := m.GetResponse()
	isk, err := a.Finish(res.GetShare())
	if err != nil {
		return nil, nil
	}
	pt, err := crypto.Open(crypto.JoinKey(isk), res.GetSealedGrant(), crypto.JoinGrantAAD(s.id))
	if err != nil {
		return nil, nil
	}
	g := &portalv1.JoinGrant{}
	if err := proto.Unmarshal(pt, g); err != nil || g.GetPortalId() != portalID {
		s.t.Fatalf("JoinGrant: %v %v", g, err)
	}
	return g.GetPortalKey(), nil
}

func ecdhPriv(b []byte) (*ecdh.PrivateKey, error) { return ecdh.X25519().NewPrivateKey(b) }

func lastHelloPayload(t *testing.T, h *hub, id string) []byte {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sent[id]
}
