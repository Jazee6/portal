package rtc

import (
	"sync"
	"testing"
	"time"

	"github.com/pion/logging"
	"github.com/pion/transport/v5/vnet"
	"github.com/pion/webrtc/v4"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// startPair 创建 Host 端的 Peer，与模拟浏览器的 ctrl 交换信令（ctrl 作为 answerer）。h.Signal 由这里接管，h.State 为 nil 时忽略状态。
func startPair(t *testing.T, ctrl *webrtc.PeerConnection, opts Options, h Handlers) *Peer {
	t.Helper()
	var mu sync.Mutex
	var pending []webrtc.ICECandidateInit
	answered := false
	signals := make(chan *portalv1.SignalMessage, 64)
	h.Signal = func(m *portalv1.SignalMessage) { signals <- m }
	if h.State == nil {
		h.State = func(State, Route) {}
	}
	peer, err := NewPeer(nil, nil, opts, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	ctrl.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		init := c.ToJSON()
		idx := uint32(0)
		_ = peer.HandleSignal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_IceCandidate{IceCandidate: &portalv1.IceCandidate{
			Candidate: init.Candidate, SdpMid: init.SDPMid, SdpMLineIndex: &idx,
		}}})
	})
	go func() {
		for m := range signals {
			switch v := m.GetMessage().(type) {
			case *portalv1.SignalMessage_Description:
				if err := ctrl.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: v.Description.GetSdp()}); err != nil {
					t.Error(err)
					return
				}
				answer, err := ctrl.CreateAnswer(nil)
				if err == nil {
					err = ctrl.SetLocalDescription(answer)
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				answered = true
				for _, c := range pending {
					_ = ctrl.AddICECandidate(c)
				}
				pending = nil
				mu.Unlock()
				_ = peer.HandleSignal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Description{Description: &portalv1.SessionDescription{
					Type: portalv1.SdpType_SDP_TYPE_ANSWER, Sdp: answer.SDP,
				}}})
			case *portalv1.SignalMessage_IceCandidate:
				c := v.IceCandidate
				if c.GetCandidate() == "" {
					continue
				}
				init := webrtc.ICECandidateInit{Candidate: c.GetCandidate(), SDPMid: c.SdpMid}
				mu.Lock()
				if answered {
					_ = ctrl.AddICECandidate(init)
				} else {
					pending = append(pending, init)
				}
				mu.Unlock()
			}
		}
	}()
	return peer
}

// vnetPair 返回同一虚拟网络上的 Host 与 Controller 两端（不限速）。
func vnetPair(t *testing.T) (host, ctrl *webrtc.SettingEngine) {
	t.Helper()
	wan, err := vnet.NewRouter(&vnet.RouterConfig{CIDR: "1.2.3.0/24", LoggerFactory: logging.NewDefaultLoggerFactory()})
	if err != nil {
		t.Fatal(err)
	}
	se := func(ip string) *webrtc.SettingEngine {
		n, err := vnet.NewNet(&vnet.NetConfig{StaticIPs: []string{ip}})
		if err != nil {
			t.Fatal(err)
		}
		if err := wan.AddNet(n); err != nil {
			t.Fatal(err)
		}
		s := &webrtc.SettingEngine{}
		s.SetNet(n)
		s.SetICETimeouts(time.Second, time.Second, 200*time.Millisecond)
		return s
	}
	host, ctrl = se("1.2.3.4"), se("1.2.3.5")
	if err := wan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wan.Stop() })
	return host, ctrl
}
