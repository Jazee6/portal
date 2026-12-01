package rtc

import (
	"errors"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// browser 返回模拟浏览器的 PeerConnection：codecs 为 nil 时注册 Pion 的默认编码（含 H.264 与 AV1）。
func browser(t *testing.T, se *webrtc.SettingEngine, codecs []webrtc.RTPCodecParameters) *webrtc.PeerConnection {
	t.Helper()
	m := &webrtc.MediaEngine{}
	if codecs == nil {
		if err := m.RegisterDefaultCodecs(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range codecs {
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeVideo); err != nil {
			t.Fatal(err)
		}
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(*se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

func waitConnected(t *testing.T, peer *Peer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for peer.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		if time.Now().After(deadline) {
			t.Fatal("连接超时")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// av1Frame 是一个最小的 AV1 时间单元：temporal delimiter、sequence header 与 frame OBU，都带 obu_size。
var av1Frame = []byte{0x12, 0x00, 0x0a, 0x03, 0x00, 0x00, 0x00, 0x32, 0x04, 0x10, 0x20, 0x30, 0x40}

// h264Frame 是一个 IDR NALU。
var h264Frame = []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x33}

// 同一条轨上先发 H.264、再发 AV1、再切回 H.264：SSRC 不变、序号连续、时间戳按帧间隔推进，payload type 随编码改变。
func TestVideoTrackSwitchesCodec(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	got := make(chan *rtp.Packet, 64)
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			got <- p
		}
	})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if !peer.AV1() {
		t.Fatal("answer 中应协商出 AV1")
	}
	v := peer.Video()
	frames := []string{webrtc.MimeTypeH264, webrtc.MimeTypeH264, webrtc.MimeTypeAV1, webrtc.MimeTypeAV1, webrtc.MimeTypeH264}
	// 第一个包可能在接收端建好轨道之前到达；多发几轮，只检查最后一轮。
	var pkts []*rtp.Packet
	for range 3 {
		pkts = pkts[:0]
		for _, mime := range frames {
			data := h264Frame
			if mime == webrtc.MimeTypeAV1 {
				data = av1Frame
			}
			if err := v.WriteFrame(mime, media.Sample{Data: data, Duration: time.Second / 30}); err != nil {
				t.Fatal(err)
			}
		}
		timeout := time.After(2 * time.Second)
	collect:
		for {
			select {
			case p := <-got:
				pkts = append(pkts, p)
				if len(pkts) == len(frames) {
					break collect
				}
			case <-timeout:
				break collect
			}
		}
		if len(pkts) == len(frames) {
			break
		}
		for len(got) > 0 {
			<-got
		}
	}
	if len(pkts) != len(frames) {
		t.Fatalf("收到 %d 个包，应为 %d 个", len(pkts), len(frames))
	}
	h264PT, av1PT := v.pt["video/h264"], v.pt["video/av1"]
	if h264PT == av1PT {
		t.Fatalf("H.264 与 AV1 的 payload type 相同：%d", h264PT)
	}
	for i, p := range pkts {
		want := h264PT
		if frames[i] == webrtc.MimeTypeAV1 {
			want = av1PT
		}
		if p.PayloadType != want {
			t.Errorf("第 %d 帧的 payload type 为 %d，应为 %d", i, p.PayloadType, want)
		}
		if i == 0 {
			continue
		}
		prev := pkts[i-1]
		if p.SSRC != prev.SSRC {
			t.Errorf("第 %d 帧换了 SSRC", i)
		}
		if p.SequenceNumber != prev.SequenceNumber+1 {
			t.Errorf("第 %d 帧的序号 %d 不接续 %d", i, p.SequenceNumber, prev.SequenceNumber)
		}
		// time.Second / 30 不是整数个时钟周期，增量在 2999 与 3000 之间。
		if d := p.Timestamp - prev.Timestamp; d < 2999 || d > 3000 {
			t.Errorf("第 %d 帧的时间戳增量为 %d，应约为 3000", i, d)
		}
	}
	// AV1 包的聚合头：Z=0、Y=0、W=2（两个 OBU，temporal delimiter 已去掉），N=1（带 sequence header）。
	if h := pkts[2].Payload[0]; h != 0x28 {
		t.Errorf("AV1 聚合头为 %#02x，应为 0x28", h)
	}
}

// 浏览器不支持 AV1 时只发 H.264：AV1() 为 false，写入 AV1 帧报错。
func TestVideoTrackWithoutAV1(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, []webrtc.RTPCodecParameters{{RTPCodecCapability: H264, PayloadType: 106}})
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
		}
	})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if peer.AV1() {
		t.Fatal("answer 中没有 AV1")
	}
	v := peer.Video()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v.mu.Lock()
		bound := v.w != nil
		v.mu.Unlock()
		if bound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("视频轨没有绑定")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Duration: time.Second / 30}); err != nil {
		t.Fatal(err)
	}
	if err := v.WriteFrame(webrtc.MimeTypeAV1, media.Sample{Data: av1Frame, Duration: time.Second / 30}); !errors.Is(err, ErrCodecNotNegotiated) {
		t.Fatalf("写入 AV1 应返回 ErrCodecNotNegotiated，得到 %v", err)
	}
}
