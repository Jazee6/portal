package rtc

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// videoMTU 与 Pion 的 TrackLocalStaticSample 相同（只算 RTP 负载与固定头；扩展头另加十几个字节，1200 本身留足了余量）。
const videoMTU = 1200

// ErrCodecNotNegotiated 表示对端没有协商这种编码。
var ErrCodecNotNegotiated = errors.New("rtc: codec not negotiated")

// VideoTrack 是 Desktop 的视频轨。只有一个 SSRC，RTP 序号与时间戳连续；每帧按自己的编码选择 payloader，
// 并写上协商出的 payload type。所以在 H.264、AV1、HEVC 之间切换不需要重新协商，也不换轨（见 ADR-0008）。
type VideoTrack struct {
	// wmu 让各帧按顺序写出，在 mu 之前取。写 RTP 时只持有它：写入可能卡住很久（ICE restart 期间 TURN 拥塞），
	// 不能让取 mu 的 SetLowDelay、Clock、Unbind 跟着等（它们在 Portal 的 goroutine 上调用）。
	wmu sync.Mutex
	mu  sync.Mutex
	w   webrtc.TrackLocalWriter
	// ssrc 与 pt 在 Bind 时取得；pt 的键是 codecKey（小写的 MIME 类型，H265 另加 profile-id），payloader 的键是小写的 MIME 类型。
	ssrc      uint32
	pt        map[string]uint8
	payloader map[string]rtp.Payloader
	seq       rtp.Sequencer
	ts        uint32
	// rem 是不足一个时钟周期的余数（单位：1/90000 纳秒）。
	rem int64
	// anchorTS、anchorAt：带采集时刻的帧按 anchorTS + 90 kHz ×（采集时刻 − anchorAt）直接算出时间戳，与采集时刻严格线性。
	anchorTS uint32
	anchorAt time.Time
	// sentTS 是最近写出的一帧的时间戳；sentAt 是它的采集时刻（没有时为零）。
	sentTS uint32
	sentAt time.Time
	wrote  bool
	// playoutID 是协商出的 playout-delay 扩展头 ID（0 表示没有协商出）；lowDelay：低延迟抖动缓冲（见 SetLowDelay）。
	// playoutSent：开启过，之后一直带扩展头（关闭时带回默认值，浏览器会沿用最后一次收到的值）。
	playoutID   uint8
	lowDelay    bool
	playoutSent bool
	// colorSpaceID 是协商出的 color-space 扩展头 ID（0 表示没有协商出）。
	colorSpaceID uint8
	// id、streamID 是轨道 ID 与 msid 的流 ID（辅助轨单独一个流：同一个流里的两条视频轨会被浏览器放进同一个 MediaStream，
	// 交给 <video> 的就会多一条轨）；clock 不为 nil 时（色度辅助轨）带采集时刻的帧按 clock 的锚点算时间戳，
	// 网页可以直接比较两条轨上的时间戳（见 protocol.md §7 4:4:4）。
	id, streamID string
	clock        *VideoTrack
}

// PlayoutDelayURI 是 playout-delay RTP 扩展头。
const PlayoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// ColorSpaceURI 是 libwebrtc 的 color-space RTP 扩展头：HEVC Main10（HDR）帧的每个包都带 BT.2020 / PQ / BT.2020 NCL / 有限范围，
// Chrome 据此把解出的帧当成 HDR 显示（没有时按 BT.709 SDR）。不带 HDR 元数据（4 字节的形式），所以用一字节扩展头即可。
// 取值同 ITU-T H.273；最后一字节为 range << 4 | 水平色度位置 << 2 | 垂直色度位置（range：1 有限，色度位置：0 未指定）。
const ColorSpaceURI = "http://www.webrtc.org/experiments/rtp-hdrext/color-space"

var colorSpacePQ = []byte{9, 16, 9, 1 << 4}

// 低延迟抖动缓冲的 playout-delay（单位 10 ms）：min 0、max 100 ms，避开 0/0（有报告称会导致丢帧和不停的 PLI）。
// 关闭时发 libwebrtc 的默认上限 10 秒。max 不超过 500 ms 时 Chrome 走低延迟渲染。
var (
	playoutLow     = rtp.PlayoutDelayExtension{MinDelay: 0, MaxDelay: 10}
	playoutDefault = rtp.PlayoutDelayExtension{MinDelay: 0, MaxDelay: 1000}
)

// SetLowDelay 开关这个观看者的低延迟抖动缓冲：之后写出的每个包带上 playout-delay 扩展头。浏览器没有协商这个扩展时不起作用。
func (t *VideoTrack) SetLowDelay(on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lowDelay = on
}

func newVideoTrack() *VideoTrack {
	return &VideoTrack{
		id:       "desktop",
		streamID: "portal",
		seq:      rtp.NewRandomSequencer(),
		ts:       rand.Uint32(), //nolint:gosec // RTP 时间戳的初值只要求不可预测，不用于安全目的
		payloader: map[string]rtp.Payloader{
			strings.ToLower(webrtc.MimeTypeH264): &codecs.H264Payloader{},
			strings.ToLower(webrtc.MimeTypeAV1):  &codecs.AV1Payloader{},
			strings.ToLower(webrtc.MimeTypeH265): &codecs.H265Payloader{},
		},
	}
}

// newAuxTrack 返回与 main 共用时间戳时钟的色度辅助轨。
func newAuxTrack(main *VideoTrack) *VideoTrack {
	t := newVideoTrack()
	t.id, t.streamID, t.clock = "desktop-aux", "portal-aux", main
	return t
}

// tsAt 按锚点换算 at 的时间戳；还没有锚点时 ok 为假。
func (t *VideoTrack) tsAt(at time.Time) (ts uint32, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.anchorAt.IsZero() {
		return 0, false
	}
	return t.anchorTS + rtpTicks(at.Sub(t.anchorAt)), true
}

// codecKey 是 payload type 表的键：小写的 MIME 类型；H265 加上 fmtp 的 profile-id（没有时按 1），与 MimeH265Main10、MimeH265Main 一致。
func codecKey(c webrtc.RTPCodecParameters) string {
	m := strings.ToLower(c.MimeType)
	if m == strings.ToLower(webrtc.MimeTypeH265) {
		return m + ";profile-id=" + fmtpValue(c.SDPFmtpLine, "profile-id", "1")
	}
	return m
}

// Bind 记下协商出的各编码的 payload type，返回 H.264（没有时返回 AV1）作为这条轨的“主”编码。
// 几种编码都是 90 kHz、RTCP 反馈相同，interceptor 按哪一个处理都一样。只协商出 H265 时不能用（SDR 总要有 H.264 或 AV1）。
func (t *VideoTrack) Bind(ctx webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	pt := map[string]uint8{}
	chosen := map[string]webrtc.RTPCodecParameters{}
	for _, c := range ctx.CodecParameters() {
		if _, ok := t.payloader[strings.ToLower(c.MimeType)]; !ok {
			continue
		}
		m := codecKey(c)
		if prev, seen := chosen[m]; seen && !preferH264(m, prev, c) {
			continue
		}
		chosen[m] = c
		pt[m] = uint8(c.PayloadType)
	}
	main, ok := chosen[strings.ToLower(webrtc.MimeTypeH264)]
	if !ok {
		if main, ok = chosen[strings.ToLower(webrtc.MimeTypeAV1)]; !ok {
			return webrtc.RTPCodecParameters{}, webrtc.ErrUnsupportedCodec
		}
	}
	t.w, t.ssrc, t.pt = ctx.WriteStream(), uint32(ctx.SSRC()), pt
	t.playoutID, t.colorSpaceID = 0, 0
	for _, e := range ctx.HeaderExtensions() {
		switch e.URI {
		case PlayoutDelayURI:
			t.playoutID = uint8(e.ID)
		case ColorSpaceURI:
			t.colorSpaceID = uint8(e.ID)
		}
	}
	return main, nil
}

// preferH264 报告 c 是否比已选的 prev 更合适：H.264 有两个条目，优先 Constrained Baseline（42e01f），与编码器的输出一致。
func preferH264(mime string, prev, c webrtc.RTPCodecParameters) bool {
	const constrained = "42e01f"
	return mime == strings.ToLower(webrtc.MimeTypeH264) &&
		!strings.Contains(prev.SDPFmtpLine, constrained) && strings.Contains(c.SDPFmtpLine, constrained)
}

// Unbind 在轨道停止时调用。
func (t *VideoTrack) Unbind(webrtc.TrackLocalContext) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.w = nil
	return nil
}

// rtpReanchor 是重新取锚点的帧间隔，远小于 32 位 90 kHz 时间戳有符号差的上限（约 6.6 小时）。
const rtpReanchor = time.Hour

// rtpTicks 把时长换成 90 kHz 时钟周期（按微秒计算，不会溢出），可以为负。
func rtpTicks(d time.Duration) uint32 {
	return uint32(d.Microseconds() * 9 / 100)
}

// Clock 返回最近写出的一帧的 RTP 时间戳与采集时刻；还没有写出过带采集时刻的帧时 ok 为假。
func (t *VideoTrack) Clock() (ts uint32, captured time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.wrote || t.sentAt.IsZero() {
		return 0, time.Time{}, false
	}
	return t.sentTS, t.sentAt, true
}

func (t *VideoTrack) ID() string                { return t.id }
func (t *VideoTrack) RID() string               { return "" }
func (t *VideoTrack) StreamID() string          { return t.streamID }
func (t *VideoTrack) Kind() webrtc.RTPCodecType { return webrtc.RTPCodecTypeVideo }

// WriteFrame 发送一帧。mime 是这一帧的编码（webrtc.MimeTypeH264、MimeTypeAV1、MimeH265Main 或 MimeH265Main10）：H.264 与 H265 为 Annex B，
// AV1 为带 obu_size 的 OBU 序列。HEVC Main10 帧的每个包带 color-space 扩展头（见 ColorSpaceURI）。s.Timestamp（采集时刻）不为零时，时间戳由它直接算出（与采集时刻线性，严格递增）；
// 为零时按 s.Duration 推进。绑定之前写入的帧被丢弃。色度辅助轨按主轨的锚点算，主轨还没有写出过带采集时刻的帧时丢弃。
func (t *VideoTrack) WriteFrame(mime string, s media.Sample) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	w, pkts, err := t.packetize(mime, s)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range pkts {
		if _, err := w.WriteRTP(&p.Header, p.Payload); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// packetize 把一帧拆成 RTP 包，返回要写入的 writer；这一帧应丢弃时没有包。调用方持有 wmu。
func (t *VideoTrack) packetize(mime string, s media.Sample) (webrtc.TrackLocalWriter, []rtp.Packet, error) {
	var clockTS uint32
	if t.clock != nil {
		// 先取主轨的锁再取自己的：主轨从不反过来取辅助轨的锁。
		var ok bool
		if s.Timestamp.IsZero() {
			return nil, nil, nil
		}
		if clockTS, ok = t.clock.tsAt(s.Timestamp); !ok {
			return nil, nil, nil
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.w == nil {
		return nil, nil, nil
	}
	m := strings.ToLower(mime)
	pt, ok := t.pt[m]
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s", ErrCodecNotNegotiated, mime)
	}
	var frameTS uint32
	switch {
	case t.clock != nil:
		frameTS = clockTS
		if t.wrote && int32(frameTS-t.sentTS) <= 0 {
			frameTS = t.sentTS + 1
		}
		t.sentAt = s.Timestamp
	case s.Timestamp.IsZero():
		total := int64(s.Duration)*90000 + t.rem
		frameTS = t.ts
		t.ts += uint32(total / int64(time.Second))
		t.rem = total % int64(time.Second)
		t.anchorAt, t.sentAt = time.Time{}, time.Time{}
	default:
		switch {
		case t.anchorAt.IsZero():
			t.anchorTS, t.anchorAt = t.ts, s.Timestamp
		case t.wrote && s.Timestamp.Sub(t.sentAt) > rtpReanchor:
			// 间隔太久（如长时间没有观看）：32 位时间戳的有符号差会变成负数，从上一帧之后 1 秒重新取锚点。
			t.anchorTS, t.anchorAt = t.sentTS+rtpTicks(time.Second), s.Timestamp
		}
		frameTS = t.anchorTS + rtpTicks(s.Timestamp.Sub(t.anchorAt))
		if t.wrote && int32(frameTS-t.sentTS) <= 0 {
			// 时间戳必须严格递增（重新编码同一时刻、或采集时刻倒退时）。
			frameTS = t.sentTS + 1
		}
		t.ts, t.sentAt = frameTS+1, s.Timestamp
	}
	t.sentTS, t.wrote = frameTS, true
	var playout []byte
	if t.playoutID != 0 && (t.lowDelay || t.playoutSent) {
		ext := playoutDefault
		if t.lowDelay {
			ext = playoutLow
		}
		playout, _ = ext.Marshal()
		t.playoutSent = true
	}
	hdr := t.colorSpaceID != 0 && m == strings.ToLower(MimeH265Main10)
	base, _, _ := strings.Cut(m, ";")
	payloads := t.payloader[base].Payload(videoMTU-12, s.Data)
	pkts := make([]rtp.Packet, len(payloads))
	for i, p := range payloads {
		h := rtp.Header{
			Version: 2, Marker: i == len(payloads)-1, PayloadType: pt,
			SequenceNumber: t.seq.NextSequenceNumber(), Timestamp: frameTS, SSRC: t.ssrc,
		}
		if playout != nil {
			_ = h.SetExtension(t.playoutID, playout)
		}
		if hdr {
			_ = h.SetExtension(t.colorSpaceID, colorSpacePQ)
		}
		pkts[i] = rtp.Packet{Header: h, Payload: p}
	}
	return t.w, pkts, nil
}
