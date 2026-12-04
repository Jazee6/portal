package rtc

import (
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// fakeContext 是只给出编码与扩展头的 TrackLocalContext，写出的包记在 headers 里。
type fakeContext struct {
	exts    []webrtc.RTPHeaderExtensionParameter
	headers []rtp.Header
}

func (c *fakeContext) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: H264, PayloadType: 106}}
}
func (c *fakeContext) HeaderExtensions() []webrtc.RTPHeaderExtensionParameter { return c.exts }
func (c *fakeContext) SSRC() webrtc.SSRC                                      { return 1 }
func (c *fakeContext) SSRCRetransmission() webrtc.SSRC                        { return 0 }
func (c *fakeContext) SSRCForwardErrorCorrection() webrtc.SSRC                { return 0 }
func (c *fakeContext) WriteStream() webrtc.TrackLocalWriter                   { return c }
func (c *fakeContext) ID() string                                             { return "test" }
func (c *fakeContext) RTCPReader() interceptor.RTCPReader                     { return nil }

func (c *fakeContext) WriteRTP(h *rtp.Header, _ []byte) (int, error) {
	c.headers = append(c.headers, *h)
	return 0, nil
}
func (c *fakeContext) Write([]byte) (int, error) { return 0, nil }

// 开启低延迟抖动缓冲后每个包带 playout-delay；关闭后带回默认值；没有协商出这个扩展时不带。
func TestVideoTrackPlayoutDelay(t *testing.T) {
	ctx := &fakeContext{exts: []webrtc.RTPHeaderExtensionParameter{{URI: PlayoutDelayURI, ID: 5}}}
	v := newVideoTrack()
	if _, err := v.Bind(ctx); err != nil {
		t.Fatal(err)
	}
	last := func() (rtp.PlayoutDelayExtension, bool) {
		h := ctx.headers[len(ctx.headers)-1]
		b := h.GetExtension(5)
		if b == nil {
			return rtp.PlayoutDelayExtension{}, false
		}
		var e rtp.PlayoutDelayExtension
		if err := e.Unmarshal(b); err != nil {
			t.Fatal(err)
		}
		return e, true
	}
	write := func() {
		if err := v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Duration: time.Second / 30}); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if _, ok := last(); ok {
		t.Fatal("没开启时不应带扩展头")
	}
	v.SetLowDelay(true)
	write()
	if e, ok := last(); !ok || e != playoutLow {
		t.Fatalf("开启后应带 %+v，实际 %+v（%v）", playoutLow, e, ok)
	}
	v.SetLowDelay(false)
	write()
	if e, ok := last(); !ok || e != playoutDefault {
		t.Fatalf("关闭后应带回默认值 %+v，实际 %+v（%v）", playoutDefault, e, ok)
	}

	ctx2 := &fakeContext{}
	v2 := newVideoTrack()
	if _, err := v2.Bind(ctx2); err != nil {
		t.Fatal(err)
	}
	v2.SetLowDelay(true)
	if err := v2.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Duration: time.Second / 30}); err != nil {
		t.Fatal(err)
	}
	if h := ctx2.headers[0]; h.Extension {
		t.Fatalf("没有协商出扩展时不应带扩展头：%+v", h)
	}
}

// 真实协商：浏览器一侧接受 playout-delay 时，Bind 拿到协商出的 ID，开启后收到的包带上扩展头。
func TestVideoTrackPlayoutDelayNegotiated(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: PlayoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	ctrl, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(*ctrlSE)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })
	got := make(chan []byte, 64)
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, r *webrtc.RTPReceiver) {
		var id uint8
		for _, e := range r.GetParameters().HeaderExtensions {
			if e.URI == PlayoutDelayURI {
				id = uint8(e.ID)
			}
		}
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if id == 0 {
				got <- nil
				continue
			}
			got <- p.GetExtension(id)
		}
	})
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	v := peer.Video()
	v.SetLowDelay(true)
	deadline := time.After(5 * time.Second)
	for {
		if err := v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Duration: time.Second / 30}); err != nil {
			t.Fatal(err)
		}
		select {
		case b := <-got:
			if b == nil {
				t.Fatal("没有协商出 playout-delay，或包里没有扩展头")
			}
			var e rtp.PlayoutDelayExtension
			if err := e.Unmarshal(b); err != nil || e != playoutLow {
				t.Fatalf("扩展头 %+v（%v），期望 %+v", e, err, playoutLow)
			}
			return
		case <-deadline:
			t.Fatal("没有收到 RTP")
		case <-time.After(50 * time.Millisecond):
		}
	}
}
