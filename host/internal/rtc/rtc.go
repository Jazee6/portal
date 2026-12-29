// Package rtc 管理每个 Controller 的 WebRTC PeerConnection。Host 是 offerer，并创建 control DataChannel；
// 其余 DataChannel（fs、shell:<id>、file:<id>、input、pointer）由 Controller 创建。
package rtc

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/interceptor/pkg/gcc"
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
	// Bandwidth 报告视频的发送端带宽估计（GCC，bit/s），按变化顺序调用，可为 nil。
	Bandwidth func(bps int)
}

// Options 是 PeerConnection 的可选项。
type Options struct {
	// Video 为 true 时 offer 中带一个 sendonly 的视频段，码流写入 Peer.Video()（见 protocol.md §7）。
	Video bool
	// AuxVideo（要求 Video）时再带一个 sendonly 的视频段，承载 4:4:4 的色度辅助码流，写入 Peer.Aux()。
	// 只有 Hello.aux_video 为真的 Controller 才加：旧版网页会把后到的视频轨当成画面。
	AuxVideo bool
	// Audio（要求 Video）时再带一个 sendonly 的音频段（Opus 立体声），System Audio 写入 Peer.Audio()。
	// 只有 Hello.audio 为真的 Controller 才加。
	Audio bool
	// StartBitRate、MaxBitRate 是带宽估计的初始值与上限（bit/s），零值取 4 Mbps 与 20 Mbps。
	StartBitRate, MaxBitRate int

	// settings 只在测试中使用（vnet）。
	settings *webrtc.SettingEngine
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

// AV1 是两端都有硬件编解码时使用的编码（Main profile，见 ADR-0008）。不注册 RTX。
var AV1 = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeAV1, ClockRate: 90000,
	SDPFmtpLine:  "level-idx=5;profile=0;tier=0",
	RTCPFeedback: videoFeedback,
}

// H265 是 HDR 时使用的编码：HEVC Main10（profile-id=2，见 ADR-0010）。fmtp 与 Chrome 的接收能力一致（level 6.0、Main tier、SRST），
// Chrome 只在有硬件解码器时把它放进 answer。不注册 RTX。
var H265 = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeH265, ClockRate: 90000,
	SDPFmtpLine:  "level-id=180;profile-id=2;tier-flag=0;tx-mode=SRST",
	RTCPFeedback: videoFeedback,
}

// H265Main 是 SDR 的 HEVC：Main（profile-id=1，8 bit 4:2:0，见 ADR-0012），其余同 H265。两者是不同的 payload type，分开协商。
var H265Main = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeH265, ClockRate: 90000,
	SDPFmtpLine:  "level-id=180;profile-id=1;tier-flag=0;tx-mode=SRST",
	RTCPFeedback: videoFeedback,
}

// MimeH265Main10、MimeH265Main 是 VideoTrack.WriteFrame 用来区分两种 HEVC 的编码名：MIME 类型加 fmtp 里的 profile-id。
const (
	MimeH265Main10 = webrtc.MimeTypeH265 + ";profile-id=2"
	MimeH265Main   = webrtc.MimeTypeH265 + ";profile-id=1"
)

// NewAPI 返回协商 H.264、AV1 与 H265（Main、Main10）视频的 Pion API（含 NACK、RTCP 报告等默认 interceptor），不做带宽估计。
func NewAPI() (*webrtc.API, error) { return newAPI(nil, nil) }

// newAPI 在 bwe 非 nil 时加上 GCC 发送端带宽估计与 TWCC 序号；估计器在创建 PeerConnection 时交给 bwe，
// 所以这样的 API 只用来创建一个 PeerConnection。
func newAPI(bwe *gccOptions, settings *webrtc.SettingEngine) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	codecs := []webrtc.RTPCodecParameters{
		{RTPCodecCapability: H264, PayloadType: 106},
		{RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
			SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f",
			RTCPFeedback: videoFeedback,
		}, PayloadType: 102},
		// H.264 排在前面：浏览器的 answer 不含 AV1 时照常可用。
		{RTPCodecCapability: AV1, PayloadType: 45},
		{RTPCodecCapability: H265Main, PayloadType: 48},
		{RTPCodecCapability: H265, PayloadType: 49},
	}
	for _, c := range codecs {
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: Opus, PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	// 低延迟抖动缓冲（见 VideoTrack.SetLowDelay）：总是参与协商，按观看者开关。
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: PlayoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	// HDR 的色彩空间（见 VideoTrack.WriteFrame）：总是参与协商，只在 HEVC Main10 帧上写。
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: ColorSpaceURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	reg := &interceptor.Registry{}
	if bwe != nil {
		// 顺序同 Pion 的 bandwidth-estimation 示例：拥塞控制在 TWCC 序号之前注册，写出时先加序号再记入估计器。
		f, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
			return gcc.NewSendSideBWE(
				gcc.SendSideBWEInitialBitrate(bwe.start),
				gcc.SendSideBWEMinBitrate(100_000),
				gcc.SendSideBWEMaxBitrate(bwe.max),
				// 不做 pacing：编码器自己控码率；按估计排队会让屏幕内容的大关键帧凭空多出延迟。
				gcc.SendSideBWEPacer(gcc.NewNoOpPacer()),
			)
		})
		if err != nil {
			return nil, err
		}
		f.OnNewPeerConnection(func(_ string, e cc.BandwidthEstimator) { bwe.got = e })
		reg.Add(f)
		if err := webrtc.ConfigureTWCCHeaderExtensionSender(m, reg); err != nil {
			return nil, err
		}
	}
	if err := webrtc.RegisterDefaultInterceptors(m, reg); err != nil {
		return nil, err
	}
	opts := []func(*webrtc.API){webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(reg)}
	if settings != nil {
		opts = append(opts, webrtc.WithSettingEngine(*settings))
	}
	return webrtc.NewAPI(opts...), nil
}

type gccOptions struct {
	start, max int
	got        cc.BandwidthEstimator
}

// Peer 是与一个 Controller 的 PeerConnection。
type Peer struct {
	pc      *webrtc.PeerConnection
	control *webrtc.DataChannel
	// 各媒体段的 transceiver：answer 拒绝了哪一段，就移除哪一段的轨道（见 HandleSignal）。
	videoTr, auxTr, audioTr *webrtc.RTPTransceiver
	video                   *webrtc.RTPSender
	// track、aux、audio 在 HandleSignal 里被拒绝时置为 nil；写在 mu 内，Video、Aux、Audio 持 mu 读。
	track *VideoTrack
	aux   *VideoTrack
	audio *AudioTrack
	// av1、h265、h265Main 表示 answer 中协商出了 AV1、H265 Main10（HDR）、H265 Main（SDR）。
	av1, h265, h265Main bool
	h                   Handlers

	// bweDone 在 Close 时关闭，结束 watchBandwidth 的 goroutine。
	bweDone chan struct{}

	mu         sync.Mutex
	remoteSet  bool
	candidates []webrtc.ICECandidateInit
	closed     bool
	// restartPending：要求 restart 时还在协商中，等 answer 回来后补做。
	restartPending bool
	// pendingServers：SetICEServers 时还在收集候选，等收集完成后再更新（serversRestart 是那时是否还要 restart）。
	// Pion 收集 srflx 候选的 goroutine 无锁读 agent 的 URL 列表，收集中改配置是数据竞争（pion/ice v4.4.9）。
	pendingServers *[]webrtc.ICEServer
	serversRestart bool
	// ops 是 Do 排队的操作，opsRunning 表示执行它们的 goroutine 正在运行。
	ops        []func()
	opsRunning bool
}

// Do 按顺序在这个 Peer 自己的 goroutine 上执行 f，不阻塞调用方。HandleSignal、SetICEServers、RestartICE
// 都要等 Pion 的 ICE 任务循环，而循环可能卡住几秒到几十秒（同步等待 TURN 的 CreatePermission）：
// 上层在处理所有 Controller 的 goroutine 上应经 Do 调用它们。
func (p *Peer) Do(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ops = append(p.ops, f)
	if !p.opsRunning {
		p.opsRunning = true
		go p.runOps()
	}
}

func (p *Peer) runOps() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.ops) > 0 {
		f := p.ops[0]
		p.ops = p.ops[1:]
		p.mu.Unlock()
		f()
		p.mu.Lock()
	}
	p.ops, p.opsRunning = nil, false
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

// NewPeer 创建 PeerConnection 与 control 通道，并发出 offer。api 为 nil 时为这个 Peer 单独建一个 API，
// 带视频时同时做带宽估计（见 Handlers.Bandwidth）。
func NewPeer(api *webrtc.API, servers []webrtc.ICEServer, opts Options, h Handlers) (*Peer, error) {
	var bwe *gccOptions
	if api == nil {
		if opts.Video {
			bwe = &gccOptions{start: cmp.Or(opts.StartBitRate, 4_000_000), max: cmp.Or(opts.MaxBitRate, 20_000_000)}
		}
		var err error
		if api, err = newAPI(bwe, opts.settings); err != nil {
			return nil, err
		}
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
		// 每个 Peer 一条自己的轨道：切换显示器或编码只换写入的码流，RTP 序号与时间戳保持连续。
		p.track = newVideoTrack()
		var t *webrtc.RTPTransceiver
		t, err = pc.AddTransceiverFromTrack(p.track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		if err != nil {
			_ = pc.Close()
			return nil, err
		}
		p.videoTr, p.video = t, t.Sender()
		go p.readRTCP()
		if opts.AuxVideo {
			p.aux = newAuxTrack(p.track)
			if t, err = pc.AddTransceiverFromTrack(p.aux, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
				_ = pc.Close()
				return nil, err
			}
			p.auxTr = t
			go drainRTCP(t.Sender())
		}
		if opts.Audio {
			p.audio = newAudioTrack()
			if t, err = pc.AddTransceiverFromTrack(p.audio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
				_ = pc.Close()
				return nil, err
			}
			p.audioTr = t
			go drainRTCP(t.Sender())
		}
	}

	pc.OnICEGatheringStateChange(func(s webrtc.ICEGatheringState) {
		if s == webrtc.ICEGatheringStateComplete {
			// 回调在 ICE agent 的任务循环里，SetConfiguration 要回到这个循环：换个 goroutine 做。
			go p.applyPendingServers()
		}
	})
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
	if bwe != nil && bwe.got != nil && h.Bandwidth != nil {
		p.watchBandwidth(bwe.got)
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

// SetICEServers 换用新的 ICE 服务器（Beacon 续期后的 TURN 凭证）。restart 为 true 时做一次 ICE restart：
// 重新收集候选并发出新的 offer，经 TURN 中继的连接靠它换到新凭证的分配上。
// 上一轮协商还没完成（不在 stable）时先换配置，等 answer 回来后再 restart。
func (p *Peer) SetICEServers(servers []webrtc.ICEServer, restart bool) error {
	p.mu.Lock()
	if p.pc.ICEGatheringState() == webrtc.ICEGatheringStateGathering {
		p.pendingServers = &servers
		p.serversRestart = p.serversRestart || restart
		p.mu.Unlock()
		// 收集可能刚好在上面读状态之后完成，Complete 回调已经错过了这份配置：再看一次，已完成就自己应用。
		if p.pc.ICEGatheringState() != webrtc.ICEGatheringStateGathering {
			p.applyPendingServers()
		}
		return nil
	}
	p.mu.Unlock()
	return p.setICEServers(servers, restart)
}

// applyPendingServers 在候选收集完成后应用收集期间收到的 ICE 服务器。
func (p *Peer) applyPendingServers() {
	p.mu.Lock()
	servers, restart := p.pendingServers, p.serversRestart
	p.pendingServers, p.serversRestart = nil, false
	closed := p.closed
	p.mu.Unlock()
	if servers == nil || closed {
		return
	}
	// 失败只会是 PeerConnection 已关闭或服务器配置无效：后者 SetICEServers 当场也会失败，这里没有调用方可以回报。
	_ = p.setICEServers(*servers, restart)
}

func (p *Peer) setICEServers(servers []webrtc.ICEServer, restart bool) error {
	cfg := p.pc.GetConfiguration()
	cfg.ICEServers = servers
	if err := p.pc.SetConfiguration(cfg); err != nil {
		return err
	}
	if !restart {
		return nil
	}
	return p.RestartICE()
}

// RestartICE 做一次 ICE restart：重新收集候选并发出新的 offer（如经中继连上后试着换成直连）。
// 上一轮协商还没完成（不在 stable）时等 answer 回来后再做。
// 注意 Pion 会先清掉选中的候选对，新的路径选好之前不能发送。
func (p *Peer) RestartICE() error {
	if p.pc.SignalingState() != webrtc.SignalingStateStable {
		p.mu.Lock()
		p.restartPending = true
		p.mu.Unlock()
		return nil
	}
	return p.restartICE()
}

func (p *Peer) restartICE() error {
	offer, err := p.pc.CreateOffer(&webrtc.OfferOptions{ICERestart: true})
	if err != nil {
		return err
	}
	// 新一轮的远端候选要等 answer 设好之后再加，否则 ufrag 对不上。
	p.mu.Lock()
	p.remoteSet = false
	p.mu.Unlock()
	if err := p.pc.SetLocalDescription(offer); err != nil {
		return err
	}
	p.h.Signal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Description{Description: &portalv1.SessionDescription{
		Type: portalv1.SdpType_SDP_TYPE_OFFER, Sdp: offer.SDP,
	}}})
	return nil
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
			return errors.New("rtc: controllers may only send answers")
		}
		// 没有在等 answer：不处理。removeRejected 会按它移除轨道，之后 SetRemoteDescription 才报错，采集就再也停不下来。
		if p.pc.SignalingState() != webrtc.SignalingStateHaveLocalOffer {
			return errors.New("rtc: unexpected answer")
		}
		answer := webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: v.Description.GetSdp()}
		if err := p.removeRejected(answer); err != nil {
			return err
		}
		if p.track != nil {
			p.mu.Lock()
			p.av1 = videoHasCodec(answer, "AV1")
			p.h265 = videoHasH265(answer, "2")
			p.h265Main = videoHasH265(answer, "1")
			p.mu.Unlock()
		}
		if err := p.pc.SetRemoteDescription(answer); err != nil {
			return err
		}
		p.mu.Lock()
		p.remoteSet = true
		pending := p.candidates
		p.candidates = nil
		restart := p.restartPending
		p.restartPending = false
		p.mu.Unlock()
		for _, c := range pending {
			_ = p.pc.AddICECandidate(c)
		}
		if restart {
			return p.restartICE()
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
		return errors.New("rtc: unexpected signal")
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

// drainRTCP 读取色度辅助轨与音频轨的 RTCP（interceptor 需要有人读）。它的 PLI 不处理：辅助码流每次静止都从关键帧开始，
// 只走接收路径 B，浏览器的原生解码器收不到帧，会周期性地发 PLI。
func drainRTCP(s *webrtc.RTPSender) {
	for {
		if _, _, err := s.ReadRTCP(); err != nil {
			return
		}
	}
}

// watchBandwidth 把估计的变化交给 Handlers.Bandwidth。Pion 在各自的 goroutine 上回调，顺序不定，
// 所以回调只做通知，由一个 goroutine 读取最新值，保证按顺序上报。
func (p *Peer) watchBandwidth(e cc.BandwidthEstimator) {
	changed := make(chan struct{}, 1)
	e.OnTargetBitrateChange(func(int) {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	done := make(chan struct{})
	p.bweDone = done
	go func() {
		last := 0
		for {
			select {
			case <-done:
				return
			case <-changed:
			}
			if b := e.GetTargetBitrate(); b != last {
				last = b
				p.h.Bandwidth(b)
			}
		}
	}()
}

// removeRejected 移除 answer 拒绝了的轨道。SetRemoteDescription 会给每条还挂着的轨道调用 Bind，
// 任何一条找不到可用的编码都会让它失败，整个连接（含 control、shell、files）都建不起来。
// 浏览器协商不出 H.264 / AV1 时拒绝视频段（主轨被拒时辅助轨一并移除），不支持 Opus 或不要声音时拒绝音频段。
// 用轨道是否为 nil 判断：移除之后 transceiver 还在，ICE restart 的 answer 不能再移除一次。
func (p *Peer) removeRejected(answer webrtc.SessionDescription) error {
	parsed, err := answer.Unmarshal()
	if err != nil {
		return nil // 让 SetRemoteDescription 报错
	}
	// rejected 报告 tr 对应的媒体段（按 mid 找）是否被拒绝：端口为 0、找不到这一段，或 rtpmap 里没有 codecs 中的任何一种。
	rejected := func(tr *webrtc.RTPTransceiver, codecs ...string) bool {
		if tr == nil {
			return true
		}
		for _, md := range parsed.MediaDescriptions {
			if mid, _ := md.Attribute("mid"); mid != tr.Mid() {
				continue
			}
			if md.MediaName.Port.Value == 0 {
				return true
			}
			for _, a := range md.Attributes {
				if a.Key != "rtpmap" {
					continue
				}
				_, enc, ok := strings.Cut(a.Value, " ")
				if codec, _, _ := strings.Cut(enc, "/"); ok && slices.ContainsFunc(codecs, func(c string) bool { return strings.EqualFold(c, codec) }) {
					return false
				}
			}
			return true
		}
		return true
	}
	videoOff := p.track != nil && rejected(p.videoTr, "H264", "AV1")
	auxOff := p.aux != nil && (videoOff || p.track == nil || rejected(p.auxTr, "H264", "AV1"))
	audioOff := p.audio != nil && rejected(p.audioTr, "opus")
	for _, r := range []struct {
		off bool
		tr  *webrtc.RTPTransceiver
	}{{videoOff, p.videoTr}, {auxOff, p.auxTr}, {audioOff, p.audioTr}} {
		if r.off {
			if err := p.pc.RemoveTrack(r.tr.Sender()); err != nil {
				return err
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if videoOff {
		p.track = nil
	}
	if auxOff {
		p.aux = nil
	}
	if audioOff {
		p.audio = nil
	}
	return nil
}

// videoHasCodec 报告 answer 的视频段是否协商出了某种编码（rtpmap 中的名称，不区分大小写）。
func videoHasCodec(answer webrtc.SessionDescription, name string) bool {
	parsed, err := answer.Unmarshal()
	if err != nil {
		return false
	}
	for _, md := range parsed.MediaDescriptions {
		if md.MediaName.Media != "video" || md.MediaName.Port.Value == 0 {
			continue
		}
		for _, a := range md.Attributes {
			if a.Key != "rtpmap" {
				continue
			}
			// "45 AV1/90000"
			_, enc, ok := strings.Cut(a.Value, " ")
			if codec, _, _ := strings.Cut(enc, "/"); ok && strings.EqualFold(codec, name) {
				return true
			}
		}
		return false
	}
	return false
}

// videoHasH265 报告 answer 的视频段是否协商出了 profile-id 为 profile 的 H265（fmtp 里没有 profile-id 时按 1，同 RFC 7798）。
func videoHasH265(answer webrtc.SessionDescription, profile string) bool {
	parsed, err := answer.Unmarshal()
	if err != nil {
		return false
	}
	for _, md := range parsed.MediaDescriptions {
		if md.MediaName.Media != "video" || md.MediaName.Port.Value == 0 {
			continue
		}
		fmtp := map[string]string{}
		var pts []string
		for _, a := range md.Attributes {
			pt, rest, ok := strings.Cut(a.Value, " ")
			if !ok {
				continue
			}
			switch a.Key {
			case "rtpmap":
				// "48 H265/90000"
				if codec, _, _ := strings.Cut(rest, "/"); strings.EqualFold(codec, "H265") {
					pts = append(pts, pt)
				}
			case "fmtp":
				fmtp[pt] = rest
			}
		}
		for _, pt := range pts {
			if fmtpValue(fmtp[pt], "profile-id", "1") == profile {
				return true
			}
		}
		return false
	}
	return false
}

// fmtpValue 返回 fmtp 行（"a=1;b=2"）里 key 的值，没有时返回 def。
func fmtpValue(line, key, def string) string {
	for _, kv := range strings.Split(line, ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok && strings.EqualFold(k, key) {
			return v
		}
	}
	return def
}

// Video 返回视频轨；没有视频段（Options.Video 为 false），或对端不支持 H.264 / AV1 时返回 nil。
func (p *Peer) Video() *VideoTrack {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.track
}

// Aux 返回色度辅助轨；没有带辅助视频段（Options.AuxVideo），或这一段被拒绝时为 nil。
func (p *Peer) Aux() *VideoTrack {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.aux
}

// Audio 返回音频轨；没有带音频段（Options.Audio），或这一段被拒绝时为 nil。
func (p *Peer) Audio() *AudioTrack {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.audio
}

// H265Main 报告 answer 中是否协商出了 SDR 的 HEVC Main（profile-id=1，收到 answer 之前为 false）。
func (p *Peer) H265Main() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.h265Main
}

// AV1 报告 answer 中是否协商出了 AV1（收到 answer 之前为 false）。
func (p *Peer) AV1() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.av1
}

// H265 报告 answer 中是否协商出了 HEVC Main10（profile-id=2，收到 answer 之前为 false）。
func (p *Peer) H265() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.h265
}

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
	if p.bweDone != nil {
		close(p.bweDone)
	}
	_ = p.pc.Close()
}
