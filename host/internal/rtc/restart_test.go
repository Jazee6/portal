package rtc

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

func iceUfrag(sdp string) string {
	for _, l := range strings.Split(sdp, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "a=ice-ufrag:"); ok {
			return v
		}
	}
	return ""
}

// waitRestarted 等到 Host 端换了 ufrag、协商回到 stable 并重新连上。
func waitRestarted(t *testing.T, peer *Peer, ufrag string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		pc := peer.pc
		if pc.SignalingState() == webrtc.SignalingStateStable &&
			iceUfrag(pc.CurrentLocalDescription().SDP) != ufrag &&
			pc.ICEConnectionState() == webrtc.ICEConnectionStateConnected {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ICE restart 没有完成：signaling=%s ice=%s", pc.SignalingState(), pc.ICEConnectionState())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 续期后的 ICE restart：发出新的 offer，对端应答后用新的 ufrag 重新连上，control 通道还能用。
func TestSetICEServersRestart(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	got := make(chan string, 4)
	ctrl.OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(m webrtc.DataChannelMessage) { got <- string(m.Data) })
	})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	before := iceUfrag(peer.pc.CurrentLocalDescription().SDP)

	if err := peer.SetICEServers(nil, true); err != nil {
		t.Fatal(err)
	}
	waitRestarted(t, peer, before)
	for peer.control.ReadyState() != webrtc.DataChannelStateOpen {
		time.Sleep(20 * time.Millisecond)
	}
	if err := peer.control.SendText("after restart"); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if m != "after restart" {
			t.Fatalf("收到 %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restart 之后 control 通道收不到消息")
	}
}

// 协商还没完成时要求 restart：等 answer 回来后补发 restart offer。
func TestSetICEServersRestartPending(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	offers := make(chan string, 4)
	peer, err := NewPeer(nil, nil, Options{settings: hostSE}, Handlers{
		State: func(State, Route) {},
		Signal: func(m *portalv1.SignalMessage) {
			if d := m.GetDescription(); d != nil {
				offers <- d.GetSdp()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	first := <-offers
	if err := peer.SetICEServers(nil, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-offers:
		t.Fatal("协商中不该立刻 restart")
	case <-time.After(100 * time.Millisecond):
	}
	if err := ctrl.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: first}); err != nil {
		t.Fatal(err)
	}
	answer, err := ctrl.CreateAnswer(nil)
	if err == nil {
		err = ctrl.SetLocalDescription(answer)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.HandleSignal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Description{Description: &portalv1.SessionDescription{
		Type: portalv1.SdpType_SDP_TYPE_ANSWER, Sdp: answer.SDP,
	}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case second := <-offers:
		if iceUfrag(second) == iceUfrag(first) {
			t.Fatal("补发的 offer 应换新的 ufrag")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("answer 之后没有补发 restart offer")
	}
}

// 不 restart 时只换配置，不发 offer。
func TestSetICEServersNoRestart(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	peer := startPair(t, ctrl, Options{settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	before := peer.pc.CurrentLocalDescription().SDP
	servers := []webrtc.ICEServer{{URLs: []string{"stun:stun.example.com:3478"}}}
	if err := peer.SetICEServers(servers, false); err != nil {
		t.Fatal(err)
	}
	if got := peer.pc.GetConfiguration().ICEServers; len(got) != 1 || got[0].URLs[0] != servers[0].URLs[0] {
		t.Fatalf("配置没有更新：%v", got)
	}
	time.Sleep(200 * time.Millisecond)
	if peer.pc.CurrentLocalDescription().SDP != before {
		t.Fatal("不该重新协商")
	}
}

// 浏览器拒绝了所有视频段与音频段（没有共同的编码）时，辅助轨与音频轨也要移除，连接（含 DataChannel）照常建立。
func TestAllMediaRejected(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, []webrtc.RTPCodecParameters{{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		PayloadType:        96,
	}})
	peer := startPair(t, ctrl, Options{Video: true, AuxVideo: true, Audio: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if peer.Video() != nil || peer.Aux() != nil || peer.Audio() != nil {
		t.Fatalf("被拒绝的轨道应为 nil：video=%v aux=%v audio=%v", peer.Video() != nil, peer.Aux() != nil, peer.Audio() != nil)
	}
	// ICE restart 的 answer 不能再移除一次。
	before := iceUfrag(peer.pc.CurrentLocalDescription().SDP)
	if err := peer.SetICEServers(nil, true); err != nil {
		t.Fatal(err)
	}
	waitRestarted(t, peer, before)
}

// 浏览器拒绝了视频段（没有共同的编码）时，restart 的 answer 不能再移除一次视频轨。
func TestSetICEServersRestartVideoRejected(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, []webrtc.RTPCodecParameters{{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		PayloadType:        96,
	}})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if peer.track != nil {
		t.Fatal("视频段应被拒绝")
	}
	before := iceUfrag(peer.pc.CurrentLocalDescription().SDP)
	if err := peer.SetICEServers(nil, true); err != nil {
		t.Fatal(err)
	}
	waitRestarted(t, peer, before)
}

// 没有在等 answer 时收到的 answer 要拒绝，而且不能按它移除视频轨。
func TestUnexpectedAnswer(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, []webrtc.RTPCodecParameters{{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
		PayloadType:        96,
	}})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	track := peer.track
	if track == nil {
		t.Skip("视频段没有协商成功")
	}
	sdp := regexp.MustCompile(`(?m)^m=video \d+`).ReplaceAllString(peer.pc.CurrentRemoteDescription().SDP, "m=video 0")
	err := peer.HandleSignal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Description{Description: &portalv1.SessionDescription{
		Type: portalv1.SdpType_SDP_TYPE_ANSWER, Sdp: sdp,
	}}})
	if err == nil || peer.track != track {
		t.Fatalf("err = %v，视频轨还在 = %v", err, peer.track == track)
	}
}
