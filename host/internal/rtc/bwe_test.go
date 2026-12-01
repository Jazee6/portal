package rtc

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/logging"
	"github.com/pion/transport/v5/vnet"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// 在限速的虚拟网络上发送视频：带宽估计应降到链路速率附近，限速解除后再升上去。
// 发送端按估计调整码率，模拟 desktop.Hub 的做法。
func TestBandwidthEstimate(t *testing.T) {
	if testing.Short() {
		t.Skip("需要约 30 秒")
	}
	wan, err := vnet.NewRouter(&vnet.RouterConfig{CIDR: "1.2.3.0/24", LoggerFactory: logging.NewDefaultLoggerFactory()})
	if err != nil {
		t.Fatal(err)
	}
	hostNet, err := vnet.NewNet(&vnet.NetConfig{StaticIPs: []string{"1.2.3.4"}})
	if err != nil {
		t.Fatal(err)
	}
	ctrlNet, err := vnet.NewNet(&vnet.NetConfig{StaticIPs: []string{"1.2.3.5"}})
	if err != nil {
		t.Fatal(err)
	}
	// 只限制发往 Controller 的方向：2 Mbps，约 150 ms 的队列。
	tbf := vnet.NewTBFQueue(2_000_000, 10*1500, 40_000)
	link, err := vnet.NewQueue(ctrlNet, tbf)
	if err != nil {
		t.Fatal(err)
	}
	if err := wan.AddNet(hostNet); err != nil {
		t.Fatal(err)
	}
	if err := wan.AddNet(link); err != nil {
		t.Fatal(err)
	}
	if err := wan.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wan.Stop() }()

	settings := func(n *vnet.Net) *webrtc.SettingEngine {
		se := &webrtc.SettingEngine{}
		se.SetNet(n)
		se.SetICETimeouts(time.Second, time.Second, 200*time.Millisecond)
		return se
	}
	cse := settings(ctrlNet)
	// 浏览器的 SRTP 重放窗口是 1024 个包；Pion 默认只有 64，旧包的重传会被当作重放丢掉，GCC 误以为一直在丢包。
	cse.SetSRTPReplayProtectionWindow(1024)
	ctrl, err := webrtc.NewAPI(webrtc.WithSettingEngine(*cse)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ctrl.Close() }()
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		buf := make([]byte, 1500)
		for {
			if _, _, err := tr.Read(buf); err != nil {
				return
			}
		}
	})

	var estimate atomic.Int64
	var mu sync.Mutex
	var pending []webrtc.ICECandidateInit
	answered := false
	var peer *Peer
	signals := make(chan *portalv1.SignalMessage, 64)
	peer, err = NewPeer(nil, nil, Options{Video: true, StartBitRate: 8_000_000, MaxBitRate: 20_000_000, settings: settings(hostNet)}, Handlers{
		Signal:    func(m *portalv1.SignalMessage) { signals <- m },
		State:     func(State, Route) {},
		Bandwidth: func(bps int) { estimate.Store(int64(bps)) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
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

	// 30 fps，码率取估计的 90%，上限 8 Mbps。
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(time.Second / 30)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			rate := 8_000_000
			if e := int(estimate.Load()); e > 0 {
				rate = min(rate, e*9/10)
			}
			frame := make([]byte, max(rate/8/30, 100))
			copy(frame, []byte{0, 0, 0, 1, 0x41})
			for i := 5; i < len(frame); i++ {
				frame[i] = 0xaa
			}
			if v := peer.Video(); v != nil {
				_ = v.WriteSample(media.Sample{Data: frame, Duration: time.Second / 30})
			}
		}
	}()

	waitFor := func(what string, limit time.Duration, cond func(int) bool) {
		t.Helper()
		deadline := time.Now().Add(limit)
		for {
			e := int(estimate.Load())
			if e > 0 && cond(e) {
				t.Logf("%s：%.2f Mbps", what, float64(e)/1e6)
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("超时：%s（当前估计 %.2f Mbps）", what, float64(e)/1e6)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	waitFor("限速 2 Mbps 后估计降下来", 15*time.Second, func(e int) bool { return e < 2_500_000 })
	// 之后几秒估计应在链路速率附近波动，不能一路掉到底。
	for range 20 {
		time.Sleep(250 * time.Millisecond)
		if e := estimate.Load(); e < 700_000 {
			t.Fatalf("估计掉得太低：%.2f Mbps", float64(e)/1e6)
		}
	}
	if e := estimate.Load(); e < 800_000 {
		t.Fatalf("估计掉得太低：%.2f Mbps", float64(e)/1e6)
	}
	tbf.SetRate(20_000_000)
	waitFor("解除限速后估计回升", 20*time.Second, func(e int) bool { return e > 4_000_000 })
}
