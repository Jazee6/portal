// Package rtc 管理每个 Controller 的 WebRTC PeerConnection。Host 是 offerer，并创建 control DataChannel；
// 其余 DataChannel（fs、shell:<id>、file:<id>、input、pointer）由 Controller 创建。
package rtc

import (
	"errors"
	"sync"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// DefaultSTUN 是拿不到 Beacon 下发的 ICE 服务器时使用的 STUN。
const DefaultSTUN = "stun:stun.cloudflare.com:3478"

// ControlLabel 是 Host 创建的控制通道标签。
const ControlLabel = "control"

// State 是 PeerConnection 的连接状态。
type State int

const (
	Connecting State = iota
	Connected
	// Closed 表示连接失败或已关闭，Peer 不再可用。
	Closed
)

// Route 是已建立连接的传输路径。
type Route int

const (
	RouteUnknown Route = iota
	RouteDirect
	RouteTURN
)

// Handlers 是 Peer 的回调，都在 Pion 的 goroutine 上调用。
type Handlers struct {
	// Signal 发送一条信令给 Controller（由上层加密）。
	Signal func(*portalv1.SignalMessage)
	// State 报告连接状态；Connected 时附带传输路径。
	State func(State, Route)
	// Control 处理 control 通道上的请求，返回 nil 表示不回复。
	Control func(*portalv1.ControlRequest) *portalv1.ControlHostMessage
	// DataChannel 处理 Controller 创建的通道。
	DataChannel func(*webrtc.DataChannel)
	// ControlOpen 在 control 通道打开时调用，可为 nil。
	ControlOpen func()
	// Keyframe 在 Controller 请求关键帧（RTCP PLI / FIR）时调用，可为 nil。
	Keyframe func()
}

// Options 是 PeerConnection 的可选项。
type Options struct {
	// Video 为 true 时 offer 中带一个 sendonly 的视频段，码流写入 Peer.Video()（见 protocol.md §7）。
	Video bool
}

// videoFeedback 是视频轨支持的 RTCP 反馈。
var videoFeedback = []webrtc.RTCPFeedback{
	{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "transport-cc"},
}

// H264 是 Host 发送的视频编码：Constrained Baseline，packetization-mode=1。
var H264 = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
	SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	RTCPFeedback: videoFeedback,
}

// NewAPI 返回只协商 H.264 视频的 Pion API（含 NACK、RTCP 报告等默认 interceptor）。
func NewAPI() (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	codecs := []webrtc.RTPCodecParameters{
		{RTPCodecCapability: H264, PayloadType: 106},
		{RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
			SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f",
			RTCPFeedback: videoFeedback,
		}, PayloadType: 102},
	}
	for _, c := range codecs {
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	reg := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, reg); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(reg)), nil
}

// Peer 是与一个 Controller 的 PeerConnection。
type Peer struct {
	pc      *webrtc.PeerConnection
	control *webrtc.DataChannel
	video   *webrtc.RTPSender
	track   *webrtc.TrackLocalStaticSample
	h       Handlers

	mu         sync.Mutex
	remoteSet  bool
	candidates []webrtc.ICECandidateInit
	closed     bool
}

// ICEServers 把 Beacon 下发的服务器转换为 Pion 的配置；ice 为 nil（没有收到）时用默认 STUN。
func ICEServers(ice *portalv1.IceServers) []webrtc.ICEServer {
	if ice == nil {
		return []webrtc.ICEServer{{URLs: []string{DefaultSTUN}}}
	}
	out := make([]webrtc.ICEServer, 0, len(ice.GetServers()))
	for _, s := range ice.GetServers() {
		out = append(out, webrtc.ICEServer{URLs: s.GetUrls(), Username: s.GetUsername(), Credential: s.GetCredential()})
	}
	return out
}

// NewPeer 创建 PeerConnection 与 control 通道，并发出 offer。
func NewPeer(api *webrtc.API, servers []webrtc.ICEServer, opts Options, h Handlers) (*Peer, error) {
	if api == nil {
		api = webrtc.NewAPI()
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: servers})
	if err != nil {
		return nil, err
	}
	p := &Peer{pc: pc, h: h}

	ordered := true
	p.control, err = pc.CreateDataChannel(ControlLabel, &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	p.control.OnMessage(p.onControl)
	if h.ControlOpen != nil {
		p.control.OnOpen(h.ControlOpen)
	}
	if opts.Video {
		// 每个 Peer 一条自己的轨道：切换显示器只换写入的码流，RTP 序号与时间戳保持连续。
		p.track, err = webrtc.NewTrackLocalStaticSample(H264, "desktop", "portal")
		var t *webrtc.RTPTransceiver
		if err == nil {
			t, err = pc.AddTransceiverFromTrack(p.track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		}
		if err != nil {
			_ = pc.Close()
			return nil, err
		}
		p.video = t.Sender()
		go p.readRTCP()
	}

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		m := &portalv1.IceCandidate{}
		if c != nil {
			init := c.ToJSON()
			m.Candidate = init.Candidate
			m.SdpMid = init.SDPMid
			if init.SDPMLineIndex != nil {
				idx := uint32(*init.SDPMLineIndex)
				m.SdpMLineIndex = &idx
			}
			m.UsernameFragment = init.UsernameFragment
		}
		h.Signal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_IceCandidate{IceCandidate: m}})
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		switch s {
		case webrtc.PeerConnectionStateConnected:
			h.State(Connected, p.route())
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			h.State(Closed, RouteUnknown)
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if h.DataChannel != nil {
			h.DataChannel(dc)
		} else {
			_ = dc.Close()
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err == nil {
		err = pc.SetLocalDescription(offer)
	}
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	h.Signal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Description{Description: &portalv1.SessionDescription{
		Type: portalv1.SdpType_SDP_TYPE_OFFER, Sdp: offer.SDP,
	}}})
	return p, nil
}

func (p *Peer) route() Route {
	sctp := p.pc.SCTP()
	if sctp == nil {
		return RouteUnknown
	}
	pair, err := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		return RouteUnknown
	}
	if pair.Local.Typ == webrtc.ICECandidateTypeRelay || pair.Remote.Typ == webrtc.ICECandidateTypeRelay {
		return RouteTURN
	}
	return RouteDirect
}

// MaxMessageSize 返回对端可接收的最大消息字节数，未知时返回 0。
func (p *Peer) MaxMessageSize() int {
	sctp := p.pc.SCTP()
	if sctp == nil {
		return 0
	}
	return int(sctp.GetCapabilities().MaxMessageSize)
}

// HandleSignal 处理来自 Controller 的 answer 与 ICE 候选。
func (p *Peer) HandleSignal(m *portalv1.SignalMessage) error {
	switch v := m.GetMessage().(type) {
	case *portalv1.SignalMessage_Description:
		if v.Description.GetType() != portalv1.SdpType_SDP_TYPE_ANSWER {
			return errors.New("rtc: Controller 只能发送 answer")
		}
		answer := webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: v.Description.GetSdp()}
		// 浏览器协商不出 H.264 时视频段被拒绝；移除视频轨，否则整个连接（含 control）都建不起来。
		if p.video != nil && videoRejected(answer) {
			if err := p.pc.RemoveTrack(p.video); err != nil {
				return err
			}
			p.track = nil
		}
		if err := p.pc.SetRemoteDescription(answer); err != nil {
			return err
		}
		p.mu.Lock()
		p.remoteSet = true
		pending := p.candidates
		p.candidates = nil
		p.mu.Unlock()
		for _, c := range pending {
			_ = p.pc.AddICECandidate(c)
		}
		return nil
	case *portalv1.SignalMessage_IceCandidate:
		c := v.IceCandidate
		init := webrtc.ICECandidateInit{Candidate: c.GetCandidate(), SDPMid: c.SdpMid, UsernameFragment: c.UsernameFragment}
		if c.SdpMLineIndex != nil {
			idx := uint16(c.GetSdpMLineIndex())
			init.SDPMLineIndex = &idx
		}
		p.mu.Lock()
		if !p.remoteSet {
			p.candidates = append(p.candidates, init)
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()
		if init.Candidate == "" {
			return nil
		}
		return p.pc.AddICECandidate(init)
	default:
		return errors.New("rtc: 意外的信令")
	}
}

func (p *Peer) onControl(msg webrtc.DataChannelMessage) {
	req := &portalv1.ControlRequest{}
	if msg.IsString || proto.Unmarshal(msg.Data, req) != nil || p.h.Control == nil {
		return
	}
	if res := p.h.Control(req); res != nil {
		_ = p.SendControl(res)
	}
}

// readRTCP 读取视频轨的 RTCP（interceptor 需要有人读），PLI / FIR 转为关键帧请求。
func (p *Peer) readRTCP() {
	for {
		pkts, _, err := p.video.ReadRTCP()
		if err != nil {
			return
		}
		for _, pkt := range pkts {
			switch pkt.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				if p.h.Keyframe != nil {
					p.h.Keyframe()
				}
			}
		}
	}
}

// videoRejected 报告 answer 中的视频段是否被拒绝（端口为 0 或没有可用的编码）。
func videoRejected(answer webrtc.SessionDescription) bool {
	parsed, err := answer.Unmarshal()
	if err != nil {
		return false
	}
	for _, md := range parsed.MediaDescriptions {
		if md.MediaName.Media == "video" {
			return md.MediaName.Port.Value == 0 || len(md.MediaName.Formats) == 0
		}
	}
	return true
}

// Video 返回视频轨；没有视频段（Options.Video 为 false），或对端不支持 H.264 时返回 nil。
func (p *Peer) Video() *webrtc.TrackLocalStaticSample { return p.track }

// SendControl 在 control 通道上发送一条消息。
func (p *Peer) SendControl(m *portalv1.ControlHostMessage) error {
	b, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	return p.control.Send(b)
}

// Close 关闭连接。可重复调用。
func (p *Peer) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	_ = p.pc.Close()
}
