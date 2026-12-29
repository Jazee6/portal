package rtc

import (
	"math/rand/v2"
	"strings"
	"sync"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Opus 是 System Audio 的编码：48 kHz 立体声。stereo=1 只是 Host 作为接收方的偏好，浏览器按自己 answer 里的 stereo 决定
// 是否按立体声解码，所以网页要在 answer 里加上它（见 protocol.md §7 音频）。
var Opus = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2,
	SDPFmtpLine: "minptime=10;useinbandfec=1;stereo=1;sprop-stereo=1",
}

// AudioTrack 是 System Audio 的音频轨。不用 TrackLocalStaticSample：它按写入次数推进时间戳，跳过的帧（DTX、采集间隔）
// 会让 RTP 时间落后于真实时间；这里的时间戳由样本位置直接算出，序号保持连续。
type AudioTrack struct {
	// wmu 让各包按顺序写出，在 mu 之前取；写 RTP 时只持有它（见 VideoTrack.wmu）。
	wmu  sync.Mutex
	mu   sync.Mutex
	w    webrtc.TrackLocalWriter
	ssrc uint32
	pt   uint8
	seq  rtp.Sequencer
	// base 是随机的时间戳初值；last 是最近写出的样本位置，wrote 表示写出过。
	base  uint32
	last  uint64
	wrote bool
	// gap：上一个包之后有没发送的帧，下一个包带 marker（一段声音的开始）。
	gap bool
}

func newAudioTrack() *AudioTrack {
	//nolint:gosec // RTP 时间戳的初值只要求不可预测，不用于安全目的
	return &AudioTrack{seq: rtp.NewRandomSequencer(), base: rand.Uint32(), gap: true}
}

// Bind 选出协商出的 Opus。
func (t *AudioTrack) Bind(ctx webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range ctx.CodecParameters() {
		if strings.EqualFold(c.MimeType, webrtc.MimeTypeOpus) {
			t.w, t.ssrc, t.pt = ctx.WriteStream(), uint32(ctx.SSRC()), uint8(c.PayloadType)
			return c, nil
		}
	}
	return webrtc.RTPCodecParameters{}, webrtc.ErrUnsupportedCodec
}

// Unbind 在轨道停止时调用。
func (t *AudioTrack) Unbind(webrtc.TrackLocalContext) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.w = nil
	return nil
}

func (t *AudioTrack) ID() string                { return "audio" }
func (t *AudioTrack) RID() string               { return "" }
func (t *AudioTrack) StreamID() string          { return "portal-audio" }
func (t *AudioTrack) Kind() webrtc.RTPCodecType { return webrtc.RTPCodecTypeAudio }

// dtxMax：不超过这个字节数的 Opus 包是 DTX 帧（只有 TOC），不发送，接收端按静音处理。
const dtxMax = 2

// WritePacket 发送一个 Opus 包。pos 是这个包第一个样本的位置（48 kHz 样本数），必须递增；不递增的包被丢弃。
// 跳过的位置在接收端表现为静音。DTX 帧不发送，之后的第一个包带 marker。绑定之前写入的包被丢弃。
func (t *AudioTrack) WritePacket(pos uint64, payload []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	w, h := t.next(pos, payload)
	if w == nil {
		return nil
	}
	_, err := w.WriteRTP(&h, payload)
	return err
}

// next 返回位置 pos 的包的 RTP 头与要写入的 writer；这个包不发送时 writer 为 nil。
func (t *AudioTrack) next(pos uint64, payload []byte) (webrtc.TrackLocalWriter, rtp.Header) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.wrote && pos <= t.last {
		return nil, rtp.Header{}
	}
	if len(payload) <= dtxMax || t.w == nil {
		if t.wrote {
			t.last = pos
		}
		t.gap = true
		return nil, rtp.Header{}
	}
	h := rtp.Header{
		Version: 2, Marker: t.gap, PayloadType: t.pt,
		SequenceNumber: t.seq.NextSequenceNumber(), Timestamp: t.base + uint32(pos), SSRC: t.ssrc,
	}
	t.last, t.wrote, t.gap = pos, true, false
	return t.w, h
}
