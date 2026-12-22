// Package desktop 是 Desktop 的采集编码管线：平台实现（Source）输出 H.264，Hub 按显示器把同一份码流写给所有观看者。
package desktop

import (
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/pion/webrtc/v4/pkg/media"
)

// rateLog 记录码率控制的每一步（Windows 上还有采集管线的建立与出错，如零拷贝回落），设置 PORTAL_RATE_LOG=<文件> 时开启
// （终端被 TUI 占用，只能写文件）。调试弱网与真机诊断用。
var rateLog = func() *log.Logger {
	path := os.Getenv("PORTAL_RATE_LOG")
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil
	}
	return log.New(f, "", log.Ltime|log.Lmicroseconds)
}()

// ErrUnsupported 表示本平台或本机环境不支持 Desktop。
var ErrUnsupported = errors.New("desktop: unsupported")

// Display 是一个显示器。
type Display struct {
	ID   string
	Name string
	// Width、Height 是物理像素尺寸。
	Width, Height int
	Primary       bool
}

// Codec 是视频编码，取值为 WebRTC 中的 MIME 类型。
type Codec string

const (
	// CodecH264 是保底编码：Constrained Baseline。
	CodecH264 Codec = "video/H264"
	// CodecAV1 只在 Host 有硬件 AV1 编码器、且显示器的所有观看者都能接收时使用（见 ADR-0008）。
	CodecAV1 Codec = "video/AV1"
	// CodecHEVC 是 SDR 的 HEVC：Main（8 bit 4:2:0），只在 Host 有硬件 HEVC 编码器、且显示器的所有观看者都能接收时使用（见 ADR-0012）。
	// 取值是 rtc.MimeH265Main（MIME 类型加 profile-id，与 HDR 的 Main10 区分）。
	CodecHEVC Codec = "video/H265;profile-id=1"
	// CodecHEVC10 是 HDR：HEVC Main10，BT.2020 PQ（见 ADR-0010）。只在打开了 HDR、Host 显示器是 HDR、
	// 且显示器的所有观看者都能接收时使用。取值是 rtc.MimeH265Main10。
	CodecHEVC10 Codec = "video/H265;profile-id=2"
)

// hevc 报告 c 是不是 HEVC（Main 或 Main10）。
func (c Codec) hevc() bool { return c == CodecHEVC || c == CodecHEVC10 }

// Sample 是编码后的一帧。H.264 为 Annex B，关键帧前带 SPS / PPS；HEVC 为 Annex B，关键帧前带 VPS / SPS / PPS；AV1 为带 obu_size 的 OBU 序列，关键帧前带 sequence header。
type Sample struct {
	Data     []byte
	Keyframe bool
	// 延迟测量（见 Hub.Timing）：Captured 是画面的采集时刻（画面静止时重新编码的帧为重新编码的时刻），同一路严格递增；
	// Submitted 是交给编码器的时刻，Encoded 是编码器输出的时刻。取不到时为零。
	Captured, Submitted, Encoded time.Time
	// Fed 是异步编码器真正取走这一帧的时刻（Windows 异步 MFT 发出 NeedInput 后 ProcessInput；在这之前帧在 pending 里等），
	// 用来把 Submitted→Encoded 拆成“等编码器要输入”与“编码器处理”两段。取不到时为零。
	Fed time.Time
	// Aux：4:4:4 的色度辅助帧（见 auxstream.go），只写给打开了辅助轨的观看者；Captured 是编码它的时刻，晚于它对应的主码流帧。
	Aux bool
	// Refine：静止补清重新编码的帧（见 refiner.output），不算画面变化（见 rateState.frame）。
	Refine bool
}

// StreamConfig 是打开采集时的设置。
type StreamConfig struct {
	Quality Quality
	// FPS 是帧率上限（见 fpsCap），SetRate 交下的帧率不会超过它；0 表示 maxFPS。
	FPS int
	// Buffer 是编码器码率控制的缓冲（约一帧时按当前帧率算，码率变化时跟着改）。
	Buffer EncodeBuffer
	// HighBitRate：码率上限翻倍（见 encodeSize），编码尺寸不变。
	HighBitRate bool
	// Codec 是编码。只有实现了 AV1Source 且 AV1() 为真的 Source 才会收到 CodecAV1；HEVCSource 同理收到 CodecHEVC，
	// HDRSource 同理收到 CodecHEVC10（这时 Source 输出 BT.2020 PQ 的 10 bit 画面，码流的 VUI 也按此标记）。
	Codec Codec
	// Fail 在运行中出错、无法继续时调用（至多一次），在任意 goroutine 上，可以为 nil。标了 errCapture 的是采集中断，
	// 其余是编码器出错：H.264 以外的编码不再使用，H.264 重新打开。Windows 的采集循环自己恢复，H.264 出错时不调用。
	Fail func(error)
	// Cursor 在光标的形状、位置或是否隐藏变化时调用，在任意 goroutine 上按顺序调用，不能在 Open 返回之前调用。
	// 为 nil 时光标画进画面（macOS 打开 showsCursor）；取不到光标的平台也不调用。
	Cursor func(Cursor)
}

// Source 是平台的采集编码实现。
type Source interface {
	Displays() ([]Display, error)
	// Open 按 cfg 开始采集并编码一个显示器。out 在任意 goroutine 上按顺序调用，不能在 Open 返回之前调用。
	Open(displayID string, cfg StreamConfig, out func(Sample)) (Stream, error)
}

// AuxSource 由能编 4:4:4 色度辅助码流的 Source 实现（目前只有 Windows）。
type AuxSource interface {
	// Aux 报告是否支持色度辅助码流（StreamSettings.Chroma444）。
	Aux() bool
}

// AuxStream 由 AuxSource 打开的 Stream 实现。
type AuxStream interface {
	// SetAux 打开或关闭色度辅助码流：打开时画面静止、主码流补完后输出 Aux 的 Sample。编码尺寸放不下辅助帧时不输出。
	// 调用方可能持有锁，实现不能阻塞。
	SetAux(on bool)
}

// AV1Source 由可能有硬件 AV1 编码器的 Source 实现。
type AV1Source interface {
	// AV1 报告本机是否有可用的硬件 AV1 编码器。
	AV1() bool
}

// HEVCSource 由可能有 HEVC Main（8 bit）硬件编码器的 Source 实现。
type HEVCSource interface {
	// HEVC 报告本机是否有可用的硬件 HEVC Main 编码器（SDR，见 ADR-0012）。
	HEVC() bool
}

// HDRSource 由可能有 HEVC Main10 硬件编码器的 Source 实现。
type HDRSource interface {
	// HDR 报告本机是否有可用的 HEVC Main10 硬件编码器（StreamSettings.HDR）。
	HDR() bool
	// HDRDisplay 报告显示器现在是否开着 HDR。调用方持有锁，实现不能阻塞太久。
	HDRDisplay(displayID string) bool
}

// Stream 是一个显示器的采集编码。
type Stream interface {
	// Keyframe 请求尽快输出关键帧（画面静止时也要输出）。
	Keyframe()
	// SetRate 修改编码码率（bit/s）与帧率上限，不中断码流。调用方可能持有锁，实现不能阻塞。
	SetRate(bitRate, fps int)
	Close()
}

// Writer 是观看者的视频轨（*rtc.VideoTrack）。
type Writer interface {
	// WriteFrame 发送一帧，mime 是 Codec 的取值。
	WriteFrame(mime string, s media.Sample) error
}

const (
	// keyframeGap 是两次关键帧请求之间的最短间隔，多个观看者同时请求时合并。
	keyframeGap = 250 * time.Millisecond
	// idleClose 是最后一个观看者离开后保留采集的时间，便于快速切回。
	idleClose = 3 * time.Second
)

// 采集打开失败后的重试间隔（可在测试中调整）。
var (
	openRetryMin = time.Second
	openRetryMax = 10 * time.Second
)

// retryReset：运行了这么久才中断的采集，重新打开的间隔从头算。
const retryReset = 30 * time.Second

// Hub 按显示器共享采集编码：每个显示器一个 Stream，编码结果写给所有观看该显示器的 Writer。
type Hub struct {
	src Source

	mu      sync.Mutex
	streams map[string]*stream
	quality Quality
	// settings 是编码侧单项（模式）。
	settings StreamSettings
	closed   bool
	// lead 是码率跟随的观看者（Driver），estimates 是各观看者的带宽估计。
	lead      Writer
	estimates map[Writer]int
	// accept 是各观看者除 H.264 之外能接收的编码（SetCodecs），prefer 是它的偏好（只有 lead 的起作用）；
	// off 是出过错、之后不再用的编码。
	accept map[Writer]map[Codec]bool
	prefer map[Writer]Codec
	off    map[Codec]bool
	// aux 是打开了色度辅助的观看者 → 它的辅助轨（见 SetAux）。
	aux        map[Writer]Writer
	onFallback func(Codec, error)
	onCursor   func(displayID string, c Cursor)
}

type stream struct {
	// s 在采集打开之前为 nil（打开可能耗时数秒，不阻塞调用方）。
	s Stream
	// dead：已从 Hub 移除，打开完成后立即关闭。
	dead bool
	// keyWanted：打开之前收到的关键帧请求。
	keyWanted bool
	// retry 是打开失败或运行中断后的重试间隔；openedAt 是最近一次打开成功的时间。
	retry    time.Duration
	openedAt time.Time
	// broken：打开还没返回，采集就已报告中断（见 streamFailed），打开完成后要重来。
	broken  bool
	viewers map[Writer]*viewer
	// gen 在观看者增减时递增，用来作废延迟关闭。
	gen      int
	keyAsked time.Time
	// keyPending：间隔内的请求已合并到一次延后的请求中。
	keyPending bool
	// epoch 在画质变化时递增：旧画质的 Stream 打开完成后直接关闭，它的输出也被丢弃。
	epoch int
	// width、height 是显示器的物理像素尺寸，用来算码率上限。
	width, height int
	rate          rateState
	// codec 是当前（或正在打开的）采集的编码。
	codec Codec
	// timing 是 Host 内各段耗时（延迟测量）。
	timing streamTiming
	// auxOn：已经让 s 编色度辅助码流（见 reaux）。
	auxOn bool
}

type viewer struct {
	last time.Time
	// waitKey：刚接入的观看者从关键帧开始接收，避免解码出花屏。
	waitKey bool
	// send 是编码器输出到写进这个观看者 RTP 层的耗时。
	send durRing
}

// NewHub 创建 Hub。
func NewHub(src Source) *Hub {
	return &Hub{src: src, streams: map[string]*stream{}, estimates: map[Writer]int{}, accept: map[Writer]map[Codec]bool{}, prefer: map[Writer]Codec{}, off: map[Codec]bool{}, aux: map[Writer]Writer{}}
}

// OnFallback 设置 H.264 以外的编码器打不开或运行中出错、不再使用这种编码时的回调（在新的 goroutine 上调用），codec 是停用的编码。
func (h *Hub) OnFallback(f func(codec Codec, err error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onFallback = f
}

// OnCursor 设置光标变化时的回调（在采集的 goroutine 上按顺序调用，不持有 Hub 的锁）。只有推送光标的平台才会调用。
func (h *Hub) OnCursor(f func(displayID string, c Cursor)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onCursor = f
}

// Displays 返回显示器列表。
func (h *Hub) Displays() ([]Display, error) { return h.src.Displays() }

// Attach 让 w 开始接收某个显示器的码流；必要时在后台开始采集，并请求关键帧。
func (h *Hub) Attach(displayID string, w Writer) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errors.New("desktop: hub closed")
	}
	st, ok := h.streams[displayID]
	if !ok {
		d, err := h.findDisplay(displayID)
		if err != nil {
			return err
		}
		st = &stream{viewers: map[Writer]*viewer{}, width: d.Width, height: d.Height}
		h.streams[displayID] = st
		// open 要等这里释放锁才开始，那时观看者和编码都已确定。
		go h.open(displayID, st)
	}
	st.viewers[w] = &viewer{waitKey: true}
	st.gen++
	if ok {
		h.recodec(displayID, st)
	} else {
		st.codec = h.wantCodec(displayID, st)
	}
	h.reaux(st)
	h.keyframe(st)
	if w == h.lead {
		h.retarget(displayID, st)
	}
	return nil
}

func (h *Hub) findDisplay(displayID string) (Display, error) {
	ds, err := h.src.Displays()
	if err != nil {
		return Display{}, err
	}
	for _, d := range ds {
		if d.ID == displayID {
			return d, nil
		}
	}
	return Display{}, fmt.Errorf("desktop: display %q not found", displayID)
}

// open 在后台按当前画质打开采集。失败时（如屏幕录制权限被撤销）只要还有观看者就按退避重试，否则移除，下次 Attach 重新打开。
func (h *Hub) open(displayID string, st *stream) {
	h.mu.Lock()
	epoch, q, codec := st.epoch, h.encodeQuality(st), st.codec
	fps, set := h.fpsCap(st), h.settings
	h.mu.Unlock()
	cfg := StreamConfig{Quality: q, FPS: fps, Buffer: set.Buffer, HighBitRate: set.HighBitRate, Codec: codec, Fail: func(err error) { h.streamFailed(displayID, st, epoch, err) },
		Cursor: func(c Cursor) { h.cursor(displayID, st, epoch, c) }}
	s, err := h.src.Open(displayID, cfg, func(smp Sample) { h.write(st, epoch, codec, smp) })
	h.mu.Lock()
	defer h.mu.Unlock()
	broken := st.broken
	st.broken = false
	if err != nil {
		if h.streams[displayID] != st || st.dead || h.closed {
			return
		}
		if st.epoch != epoch {
			// 打开期间画质、设置或编码变了：这次失败说明不了新的配置（不能因此停用 AV1 / HEVC），按新配置重开。
			go h.open(displayID, st)
			return
		}
		encoder := codec != CodecH264 && !errors.Is(err, errCapture)
		if encoder {
			// AV1 / HEVC 编码器打不开：之后不再用这种编码。
			h.disable(codec, err)
		}
		if len(st.viewers) == 0 {
			// 没有观看者时 recodec 不会改编码，不能马上按原编码重开（会空转）：移除，下次 Attach 重新打开。
			delete(h.streams, displayID)
			return
		}
		if encoder {
			// 已经改用其他编码（recodec），马上重新打开，不等退避。
			go h.open(displayID, st)
			return
		}
		h.retryOpen(displayID, st)
		return
	}
	if st.dead || h.closed {
		go s.Close()
		return
	}
	if st.epoch != epoch {
		// 打开期间画质变了：关掉再按新画质打开。
		go func() {
			s.Close()
			h.open(displayID, st)
		}()
		return
	}
	if broken {
		go s.Close()
		h.retryOpen(displayID, st)
		return
	}
	st.s, st.openedAt = s, time.Now()
	// 新的编码器按档位码率创建，交一次当前的码率与帧率；按帧大小限的帧率作废（尺寸或编码器变了）。
	st.rate.fresh, st.rate.capFrame, st.rate.over, st.rate.floorEst, st.rate.floorOver, st.rate.deep = true, 0, 0, 0, 0, false
	h.retarget(displayID, st)
	st.auxOn = false
	h.reaux(st)
	if st.keyWanted {
		st.keyWanted = false
		h.keyframe(st)
	}
}

// retryOpen 退避后重新打开采集；那时已经没有观看者时移除，下次 Attach 重新打开。调用方持有 h.mu，st.s 为 nil。
func (h *Hub) retryOpen(displayID string, st *stream) {
	st.retry = min(max(st.retry*2, openRetryMin), openRetryMax)
	time.AfterFunc(st.retry, func() {
		h.mu.Lock()
		again := h.streams[displayID] == st && !st.dead && !h.closed
		if again && len(st.viewers) == 0 {
			delete(h.streams, displayID)
			again = false
		}
		h.mu.Unlock()
		if again {
			h.open(displayID, st)
		}
	})
}

// Detach 让 w 停止接收；最后一个观看者离开 idleClose 之后停止采集。
func (h *Hub) Detach(displayID string, w Writer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.streams[displayID]
	if !ok || st.viewers[w] == nil {
		return
	}
	delete(st.viewers, w)
	st.gen++
	if !h.attached(w) {
		delete(h.estimates, w)
	}
	if w == h.lead {
		h.retarget(displayID, st)
	}
	h.reaux(st)
	if len(st.viewers) > 0 {
		h.recodec(displayID, st)
		return
	}
	gen := st.gen
	time.AfterFunc(idleClose, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.streams[displayID] == st && st.gen == gen {
			delete(h.streams, displayID)
			st.dead = true
			if st.s != nil {
				go st.s.Close()
			}
		}
	})
}

// Keyframe 请求某个显示器尽快输出关键帧。
func (h *Hub) Keyframe(displayID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.streams[displayID]; ok {
		h.keyframe(st)
	}
}

// keyframe 请求关键帧；距上次请求不足 keyframeGap 时合并为一次延后的请求（不能丢弃：新观看者在等关键帧）。
func (h *Hub) keyframe(st *stream) {
	if st.s == nil {
		st.keyWanted = true
		return
	}
	if st.keyPending {
		return
	}
	wait := keyframeGap - time.Since(st.keyAsked)
	if wait <= 0 {
		st.keyAsked = time.Now()
		go st.s.Keyframe()
		return
	}
	st.keyPending = true
	time.AfterFunc(wait, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		st.keyPending = false
		if h.closed || st.dead {
			return
		}
		if st.s == nil {
			// 正在按新画质重新打开：打开完成后再请求。
			st.keyWanted = true
			return
		}
		st.keyAsked = time.Now()
		go st.s.Keyframe()
	})
}

// write 把一帧写给所有观看者。时间戳按各自的实际间隔推进（画面不变时不出帧）。
func (h *Hub) write(st *stream, epoch int, codec Codec, smp Sample) {
	type out struct {
		w Writer
		d time.Duration
	}
	h.mu.Lock()
	if st.epoch != epoch {
		h.mu.Unlock()
		return
	}
	now := time.Now()
	if !smp.Aux && !smp.Keyframe && !smp.Refine {
		st.rate.frame(now, len(smp.Data))
	}
	st.rate.sent(now, len(smp.Data))
	if smp.Aux {
		h.writeAux(st, codec, smp)
		return
	}
	st.timing.frame(smp)
	if smp.Encoded.IsZero() {
		smp.Encoded = now
	}
	// RTP 时间戳由采集时刻算出（见 rtc.VideoTrack），取不到时按现在。
	captured := smp.Captured
	if captured.IsZero() {
		captured = now
	}
	outs := make([]out, 0, len(st.viewers))
	for w, v := range st.viewers {
		if v.waitKey && !smp.Keyframe {
			continue
		}
		d := now.Sub(v.last)
		if v.last.IsZero() || d <= 0 {
			d = time.Second / maxFPS
		}
		v.last, v.waitKey = now, false
		outs = append(outs, out{w, d})
	}
	h.mu.Unlock()
	// 每个观看者：编码器输出到 Hub 收到，加上写给自己的时间（不含写给排在前面的观看者的时间）。
	wait := now.Sub(smp.Encoded)
	sent := make([]time.Duration, len(outs))
	for i, o := range outs {
		t0 := time.Now()
		_ = o.w.WriteFrame(string(codec), media.Sample{Data: smp.Data, Duration: o.d, Timestamp: captured})
		sent[i] = wait + time.Since(t0)
	}
	h.mu.Lock()
	for i, o := range outs {
		if v := st.viewers[o.w]; v != nil {
			v.send.add(sent[i])
		}
	}
	h.mu.Unlock()
}

// writeAux 把色度辅助帧写给打开了辅助轨的观看者，调用时持有 h.mu，返回时已释放。
func (h *Hub) writeAux(st *stream, codec Codec, smp Sample) {
	var outs []Writer
	for w := range st.viewers {
		if a := h.aux[w]; a != nil {
			outs = append(outs, a)
		}
	}
	h.mu.Unlock()
	for _, a := range outs {
		_ = a.WriteFrame(string(codec), media.Sample{Data: smp.Data, Timestamp: smp.Captured})
	}
}

// Timing 返回 w 正在观看的显示器的 Host 内各段耗时；没有在观看时 ok 为假。
func (h *Hub) Timing(w Writer) (t Timing, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, st := range h.streams {
		if v := st.viewers[w]; v != nil {
			return Timing{Queue: st.timing.queue.percentiles(), Encode: st.timing.encode.percentiles(), Send: v.send.percentiles()}, true
		}
	}
	return Timing{}, false
}

// cursor 转发光标变化；已经关闭或被新画质取代的采集不再转发。
func (h *Hub) cursor(displayID string, st *stream, epoch int, c Cursor) {
	h.mu.Lock()
	f := h.onCursor
	stale := h.closed || st.dead || st.epoch != epoch
	h.mu.Unlock()
	if f != nil && !stale {
		f(displayID, c)
	}
}

// Quality 返回当前画质。
func (h *Hub) Quality() Quality {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.quality
}

// SetQuality 修改画质，正在采集的显示器关掉后按新画质重新打开。期间画面停住，观看者从新码流的关键帧开始接收。
func (h *Hub) SetQuality(q Quality) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if q == h.quality || h.closed {
		return
	}
	h.quality = q
	h.reopenAll()
}

// Settings 返回编码侧单项。
func (h *Hub) Settings() StreamSettings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settings
}

// SetSettings 修改编码侧单项，正在采集的显示器关掉后按新的设置重新打开（同 SetQuality）。
func (h *Hub) SetSettings(s StreamSettings) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s == h.settings || h.closed {
		return
	}
	h.settings = s
	h.reopenAll()
}

// reopenAll 让所有显示器按新的画质或设置重新打开（编码按新设置重新判断），自动档从清晰重新开始。
func (h *Hub) reopenAll() {
	for id, st := range h.streams {
		st.rate.low, st.rate.since, st.rate.upAt, st.rate.upWait = false, time.Time{}, time.Time{}, 0
		if len(st.viewers) > 0 {
			st.codec = h.wantCodec(id, st)
		}
		h.reaux(st)
		h.reopen(id, st)
	}
}

// reopen 关掉显示器的采集，按当前画质重新打开。期间画面停住，观看者从新码流的关键帧开始接收。
func (h *Hub) reopen(id string, st *stream) {
	st.epoch++
	for _, v := range st.viewers {
		v.waitKey = true
	}
	st.keyWanted = true
	old := st.s
	if old == nil {
		// 正在打开或等待重试：完成后按新画质处理（见 open）。
		return
	}
	st.s = nil
	// 先关旧的再打开：Desktop Duplication 等接口不一定允许同一显示器同时采集两次。
	go func() {
		old.Close()
		h.open(id, st)
	}()
}

// SetCodecs 记录观看者 w 除 H.264 之外能接收的编码（上报了、协商出了、没有选“仅 H.264”）和它的偏好
// （CodecAV1 或 CodecHEVC，空表示自动；只在 w 是 lead 时起作用）。w 正在看的显示器按需切换编码。
// 观看者离开 Portal 时应以 nil 调用，释放记录。
func (h *Hub) SetCodecs(w Writer, codecs []Codec, prefer Codec) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(codecs) == 0 {
		delete(h.accept, w)
	} else {
		set := map[Codec]bool{}
		for _, c := range codecs {
			set[c] = true
		}
		h.accept[w] = set
	}
	if prefer == "" {
		delete(h.prefer, w)
	} else {
		h.prefer[w] = prefer
	}
	for id, st := range h.streams {
		if st.viewers[w] != nil {
			h.recodec(id, st)
		}
	}
}

// HDRSupported 报告 Host 能否编 HDR（StreamSettings.HDR）：有 HEVC Main10 硬件编码器，且没有出过错。
func (h *Hub) HDRSupported() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hdrSupported()
}

func (h *Hub) hdrSupported() bool {
	s, ok := h.src.(HDRSource)
	return ok && s.HDR() && !h.off[CodecHEVC10]
}

// AuxSupported 报告 Host 能否编 4:4:4 的色度辅助码流（StreamSettings.Chroma444）。
func (h *Hub) AuxSupported() bool {
	a, ok := h.src.(AuxSource)
	return ok && a.Aux()
}

// SetAux 设置观看者 w 的色度辅助轨（aux 为 nil 表示关闭）。只有走接收路径 B、协商出了辅助视频段的观看者才打开。
// 观看者离开 Portal 时应以 nil 调用，释放记录。
func (h *Hub) SetAux(w, aux Writer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if aux == nil {
		delete(h.aux, w)
	} else {
		h.aux[w] = aux
	}
	for _, st := range h.streams {
		if st.viewers[w] != nil {
			h.reaux(st)
		}
	}
}

// reaux 按设置与观看者重新判断显示器要不要编色度辅助码流：打开了 4:4:4、没有走 HDR，并且至少一个观看者打开了辅助轨。
func (h *Hub) reaux(st *stream) {
	on := h.settings.Chroma444 && h.AuxSupported() && st.codec != CodecHEVC10
	if on {
		on = false
		for w := range st.viewers {
			if h.aux[w] != nil {
				on = true
				break
			}
		}
	}
	a, ok := st.s.(AuxStream)
	if !ok || on == st.auxOn {
		return
	}
	st.auxOn = on
	a.SetAux(on)
}

// Codec 返回显示器当前的编码；没有在采集时返回空串。
func (h *Hub) Codec(displayID string) Codec {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.streams[displayID]; ok {
		return st.codec
	}
	return ""
}

// wantCodec 返回显示器应该用的编码（见 ADR-0012）：打开了 HDR、Host 能编 HEVC Main10、显示器开着 HDR，并且所有观看者都能接收时
// 用 HEVC Main10；否则在 Host 有硬件编码器、没出过错，并且所有观看者都能接收的 SDR 编码里按顺序取第一个（默认 AV1、HEVC；
// lead 也在看这个显示器时把它偏好的编码排到最前），都没有时用 H.264。
func (h *Hub) wantCodec(id string, st *stream) Codec {
	if len(st.viewers) == 0 {
		return CodecH264
	}
	if h.settings.HDR && h.hdrSupported() && h.all(st, CodecHEVC10) && h.src.(HDRSource).HDRDisplay(id) {
		return CodecHEVC10
	}
	order := []Codec{CodecAV1, CodecHEVC}
	if st.viewers[h.lead] != nil && h.prefer[h.lead] == CodecHEVC {
		order = []Codec{CodecHEVC, CodecAV1}
	}
	for _, c := range order {
		if h.encodes(c) && h.all(st, c) {
			return c
		}
	}
	return CodecH264
}

// encodes 报告 Host 有 c 的硬件编码器（SDR 的 AV1 或 HEVC），并且没有出过错。
func (h *Hub) encodes(c Codec) bool {
	if h.off[c] {
		return false
	}
	switch c {
	case CodecAV1:
		s, ok := h.src.(AV1Source)
		return ok && s.AV1()
	case CodecHEVC:
		s, ok := h.src.(HEVCSource)
		return ok && s.HEVC()
	}
	return false
}

// all 报告显示器的观看者是否都能接收 c。
func (h *Hub) all(st *stream, c Codec) bool {
	for w := range st.viewers {
		if !h.accept[w][c] {
			return false
		}
	}
	return true
}

// recodec 在观看者变化后重新判断编码，需要切换时重新打开采集（观看者从新码流的关键帧开始接收）。
func (h *Hub) recodec(id string, st *stream) {
	if h.closed || st.dead || len(st.viewers) == 0 {
		return
	}
	if c := h.wantCodec(id, st); c != st.codec {
		st.codec = c
		h.reaux(st)
		h.reopen(id, st)
	}
}

// streamFailed 处理运行中出错的采集，只处理仍在使用的那一路。H.264 以外的编码器出错时停用这种编码；
// 采集中断（errCapture）或 H.264 出错时退避后按原来的编码重新打开，期间画面停住。
func (h *Hub) streamFailed(displayID string, st *stream, epoch int, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || st.dead || st.epoch != epoch {
		return
	}
	if st.codec != CodecH264 && !errors.Is(err, errCapture) {
		h.disable(st.codec, err)
		return
	}
	if rateLog != nil {
		rateLog.Printf("display %s: %v, reopening", displayID, err)
	}
	old := st.s
	if old == nil {
		st.broken = true
		return
	}
	st.epoch++
	st.s, st.keyWanted = nil, true
	for _, v := range st.viewers {
		v.waitKey = true
	}
	if time.Since(st.openedAt) >= retryReset {
		st.retry = 0
	}
	go func() {
		old.Close()
		h.mu.Lock()
		defer h.mu.Unlock()
		h.retryOpen(displayID, st)
	}()
}

// disable 停用 AV1、HEVC 或 HEVC Main10（各自独立），把正在用它的显示器改为其他编码。
func (h *Hub) disable(codec Codec, err error) {
	if h.off[codec] {
		return
	}
	h.off[codec] = true
	if f := h.onFallback; f != nil {
		// 回调可能要等调用方的事件循环，而事件循环可能正等着 h.mu。
		go f(codec, err)
	}
	for id, st := range h.streams {
		h.recodec(id, st)
	}
}

// encodeQuality 返回显示器实际编码用的档位：自动档按当前状态取清晰或流畅。
func (h *Hub) encodeQuality(st *stream) Quality {
	if h.quality != QualityAuto {
		return h.quality
	}
	if st.rate.low {
		return QualitySmooth
	}
	return QualityClear
}

// fpsCap 返回显示器按当前档位与设置的帧率上限。
func (h *Hub) fpsCap(st *stream) int {
	w, ht, _ := encodeSize(h.encodeQuality(st), h.settings.HighBitRate, st.width, st.height)
	return fpsCap(h.settings.HighFrameRate, w, ht)
}

// SetLead 设置码率跟随的观看者（Driver 的视频轨，nil 表示没有）。其他观看者共享同一码流，不影响码率。
func (h *Hub) SetLead(w Writer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if w == h.lead {
		return
	}
	h.lead = w
	for id, st := range h.streams {
		// 换了人，之前的估计与由它得出的状态（上探与升档的退避、按帧大小限的帧率）都不再适用；
		// 分辨率先不动，由 autoSwitch 按新的估计决定（没有 lead 时升回清晰）。
		st.rate = st.rate.reset()
		h.retarget(id, st)
		// 编码的顺序跟随 lead 的偏好（见 wantCodec）。
		h.recodec(id, st)
	}
}

// SetEstimate 记录观看者 w 的带宽估计（bit/s）。w 是 lead 时，它正在看的显示器跟着调整码率。
func (h *Hub) SetEstimate(w Writer, bps int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.attached(w) {
		return
	}
	h.estimates[w] = bps
	if w != h.lead {
		return
	}
	for id, st := range h.streams {
		if st.viewers[w] != nil {
			h.retarget(id, st)
		}
	}
}

func (h *Hub) attached(w Writer) bool {
	for _, st := range h.streams {
		if st.viewers[w] != nil {
			return true
		}
	}
	return false
}

// retarget 按 lead 的估计重新计算显示器的码率与帧率，必要时切换自动档的分辨率。
func (h *Hub) retarget(id string, st *stream) {
	if h.closed || st.dead {
		return
	}
	now := time.Now()
	est := 0
	if h.lead != nil && st.viewers[h.lead] != nil {
		est = h.estimates[h.lead]
	}
	_, _, curLimit := encodeSize(h.encodeQuality(st), h.settings.HighBitRate, st.width, st.height)
	st.rate.follow(now, est, curLimit)
	if wait := st.rate.probe(now); wait > 0 && !st.rate.probeTimer {
		// 画面静止时没有新的估计回调，到时间再检查一次。
		st.rate.probeTimer = true
		time.AfterFunc(wait, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			st.rate.probeTimer = false
			if h.streams[id] == st {
				h.retarget(id, st)
			}
		})
	}
	if h.autoSwitch(id, st, now) {
		return
	}
	ew, eh, limit := encodeSize(h.encodeQuality(st), h.settings.HighBitRate, st.width, st.height)
	rate := limit
	if st.rate.target > 0 {
		rate = min(st.rate.target, limit)
	}
	fpsCap, keep := h.fpsCap(st), h.settings.KeepResolution
	st.rate.netLimited = st.rate.target > 0 && st.rate.target < limit
	if wait := st.rate.capExpired(now); wait > 0 && !st.rate.capTimer {
		// 画面静止时没有新的估计回调，到时间再检查一次，帧率才能升回。
		st.rate.capTimer = true
		time.AfterFunc(wait, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			st.rate.capTimer = false
			if h.streams[id] == st {
				h.retarget(id, st)
			}
		})
	}
	fps, wait := st.rate.pickFPS(now, rate, func(b int) int {
		f := frameRate(b, fpsCap, ew, eh, keep)
		if c := st.rate.frameCap(b); c > 0 {
			f = min(f, c)
		}
		return f
	})
	if wait > 0 && !st.rate.fpsTimer {
		// 估计不再变化时没有新的回调，到时间再检查一次。
		st.rate.fpsTimer = true
		time.AfterFunc(wait, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			st.rate.fpsTimer = false
			if h.streams[id] == st {
				h.retarget(id, st)
			}
		})
	}
	if rateLog != nil {
		r := &st.rate
		rateLog.Printf("display=%s est=%d target=%d sent=%d change=%d rate=%d fps=%d capFrame=%d deep=%v quality=%v low=%v probing=%v", id, est, r.target, r.sentRate, r.changeRate, rate, fps, r.capFrame, r.deep, h.encodeQuality(st), r.low, r.probing)
	}
	if st.s != nil && (st.rate.fresh || rate != st.rate.bitRate || fps != st.rate.fps) {
		st.rate.bitRate, st.rate.fps, st.rate.fresh = rate, fps, false
		st.s.SetRate(rate, fps)
	}
}

// autoSwitch 在自动档的切换条件持续成立足够久后切换分辨率并重新打开采集，返回是否切换了。
// 不降分辨率（KeepResolution）时不切换：改设置时 reopenAll 已经让自动档回到清晰。
func (h *Hub) autoSwitch(id string, st *stream, now time.Time) bool {
	r := &st.rate
	// target 为 0：没有 lead，或它不在看这个显示器，没有理由再压低其他观看者的分辨率。
	noLead := r.low && r.target <= 0
	want := h.quality == QualityAuto && !h.settings.KeepResolution &&
		(noLead || (!r.low && r.target > 0 && r.target < autoDown) || (r.low && r.target >= autoUp))
	if !want {
		r.since = time.Time{}
		return false
	}
	wait := autoDownAfter
	if r.low && !noLead {
		wait = max(r.upWait, autoUpAfter)
	}
	if r.since.IsZero() {
		r.since = now
		// 估计不再变化时没有新的回调，到时间再检查一次。
		time.AfterFunc(wait, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.streams[id] == st {
				h.retarget(id, st)
			}
		})
		return false
	}
	if now.Sub(r.since) < wait {
		return false
	}
	r.since = time.Time{}
	if noLead {
		r.low, r.upAt, r.upWait = false, time.Time{}, 0
	} else if r.low {
		r.low, r.upAt = false, now
	} else {
		r.low = true
		if !r.upAt.IsZero() && now.Sub(r.upAt) < autoFlap {
			r.upWait = min(max(r.upWait, autoUpAfter)*2, autoUpMax)
		} else {
			r.upWait = 0
		}
	}
	h.reopen(id, st)
	return true
}

// Close 停止所有采集。
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	var open []Stream
	for _, st := range h.streams {
		st.dead = true
		if st.s != nil {
			open = append(open, st.s)
		}
	}
	h.streams = map[string]*stream{}
	h.mu.Unlock()
	// 仍在打开的采集由 open 在完成后关闭。
	for _, s := range open {
		s.Close()
	}
}
