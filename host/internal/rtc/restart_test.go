package rtc

import (
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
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
