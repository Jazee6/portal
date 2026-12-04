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
