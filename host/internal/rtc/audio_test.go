package rtc

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// chromeOpus 是 Chrome 的 Opus 接收能力：fmtp 里没有 stereo=1（网页在 answer 里另加）。
var chromeOpus = webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1",
}, PayloadType: 111}

// 音频段：浏览器的 Opus fmtp 与 Host 的不同也能绑定；时间戳按样本位置算，DTX 帧不发、序号不跳，之后第一个包带 marker。
func TestAudioTrack(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: H264, PayloadType: 106}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterCodec(chromeOpus, webrtc.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	ctrl, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(*ctrlSE)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })
	got := make(chan *rtp.Packet, 64)
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Kind() != webrtc.RTPCodecTypeAudio {
			return
		}
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			got <- p
		}
	})
	peer := startPair(t, ctrl, Options{Video: true, Audio: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	a := peer.Audio()
	if a == nil {
		t.Fatal("没有音频轨")
	}
	frame := []byte{0xfc, 1, 2, 3, 4}
	// 先发到对端收到为止（连通后绑定可能稍晚），再按 0 → DTX → 1920 → 2880 写。
	var first *rtp.Packet
	var pos uint64
	deadline := time.After(5 * time.Second)
	for first == nil {
		_ = a.WritePacket(pos, frame)
		pos += 960
		select {
		case first = <-got:
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatal("没有收到音频包")
		}
	}
	for len(got) > 0 {
		first = <-got
	}
	start := pos
	_ = a.WritePacket(start, []byte{0xfc}) // DTX
	_ = a.WritePacket(start+960, frame)
	_ = a.WritePacket(start+1920, frame)
	_ = a.WritePacket(start+1920, frame) // 位置不递增，丢弃
	var ps []*rtp.Packet
	for len(ps) < 2 {
		select {
		case p := <-got:
			ps = append(ps, p)
		case <-time.After(2 * time.Second):
			t.Fatalf("只收到 %d 个包", len(ps))
		}
	}
	if ps[0].PayloadType != 111 {
		t.Errorf("payload type 为 %d", ps[0].PayloadType)
	}
	if ps[0].SequenceNumber != first.SequenceNumber+1 || ps[1].SequenceNumber != first.SequenceNumber+2 {
		t.Errorf("序号不连续：%d → %d, %d", first.SequenceNumber, ps[0].SequenceNumber, ps[1].SequenceNumber)
	}
	if d := ps[0].Timestamp - first.Timestamp; d != 960*2 {
		t.Errorf("跳过 DTX 后时间戳差为 %d，应为 1920", d)
	}
	if d := ps[1].Timestamp - ps[0].Timestamp; d != 960 {
		t.Errorf("时间戳差为 %d，应为 960", d)
	}
	if !ps[0].Marker || ps[1].Marker {
		t.Errorf("marker 为 %v, %v，应只在 DTX 之后的第一个包上", ps[0].Marker, ps[1].Marker)
	}
	select {
	case p := <-got:
		t.Errorf("位置不递增的包不应发出：%d", p.SequenceNumber)
	case <-time.After(200 * time.Millisecond):
	}
}

// 没有 Options.Audio 时 offer 里没有音频段。
func TestNoAudioByDefault(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if peer.Audio() != nil {
		t.Fatal("不应有音频轨")
	}
	for _, tr := range peer.pc.GetTransceivers() {
		if tr.Kind() == webrtc.RTPCodecTypeAudio {
			t.Fatal("offer 中不应有音频段")
		}
	}
}
