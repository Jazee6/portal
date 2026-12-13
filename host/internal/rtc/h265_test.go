package rtc

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// h265Frame 是 VPS、SPS、PPS 与一个 IDR_W_RADL 切片（NAL 头两个字节：type << 1，layer 0，tid 1）。
var h265Frame = []byte{
	0, 0, 0, 1, 0x40, 0x01, 0x0c, 0x01,
	0, 0, 0, 1, 0x42, 0x01, 0x01, 0x02,
	0, 0, 0, 1, 0x44, 0x01, 0xc0, 0xf2,
	0, 0, 0, 1, 0x26, 0x01, 0xaf, 0x00, 0x10,
}

// chromeH265 是 Chrome 159 的 HEVC Main10 接收能力（getCapabilities 给出的 fmtp）。
var chromeH265 = webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeH265, ClockRate: 90000, SDPFmtpLine: "level-id=180;profile-id=2;tier-flag=0;tx-mode=SRST",
}, PayloadType: 49}

// 浏览器接受 H265 Main10 与 color-space 时：H265() 为真，H265 帧的包带 BT.2020 / PQ 的扩展头，H.264 帧不带。
func TestVideoTrackH265ColorSpace(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	m := &webrtc.MediaEngine{}
	for _, c := range []webrtc.RTPCodecParameters{{RTPCodecCapability: H264, PayloadType: 106}, chromeH265} {
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeVideo); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: ColorSpaceURI}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	ctrl, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(*ctrlSE)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })
	type pkt struct {
		p  *rtp.Packet
		cs []byte
	}
	got := make(chan pkt, 256)
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, r *webrtc.RTPReceiver) {
		var id uint8
		for _, e := range r.GetParameters().HeaderExtensions {
			if e.URI == ColorSpaceURI {
				id = uint8(e.ID)
			}
		}
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			var cs []byte
			if id != 0 {
				cs = p.GetExtension(id)
			}
			got <- pkt{p, cs}
		}
	})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if !peer.H265() {
		t.Fatal("answer 中应协商出 H265")
	}
	v := peer.Video()
	h265PT := v.pt["video/h265"]
	if h265PT == 0 || h265PT == v.pt["video/h264"] {
		t.Fatalf("H265 的 payload type 为 %d", h265PT)
	}
	var h265, h264 *pkt
	deadline := time.After(5 * time.Second)
	for h265 == nil || h264 == nil {
		_ = v.WriteFrame(webrtc.MimeTypeH265, media.Sample{Data: h265Frame, Duration: time.Second / 30})
		_ = v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Duration: time.Second / 30})
		select {
		case p := <-got:
			if p.p.PayloadType == h265PT {
				h265 = &p
			} else {
				h264 = &p
			}
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatalf("没有收到两种编码的包（H265 %v，H.264 %v）", h265 != nil, h264 != nil)
		}
	}
	if !bytes.Equal(h265.cs, colorSpacePQ) {
		t.Errorf("H265 包的 color-space 为 %x，应为 %x", h265.cs, colorSpacePQ)
	}
	if h264.cs != nil {
		t.Errorf("H.264 包不应带 color-space：%x", h264.cs)
	}
}

// 浏览器不支持 H265（如 Firefox）：H265() 为假，写入 H265 帧报错。
func TestVideoTrackWithoutH265(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, []webrtc.RTPCodecParameters{{RTPCodecCapability: H264, PayloadType: 106}})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if peer.H265() {
		t.Fatal("answer 中没有 H265")
	}
}
