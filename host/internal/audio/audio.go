// Package audio 采集并编码 System Audio：本机默认输出设备的系统混音，按需打开，一路 Opus 编码写给所有收听者的音频轨。
package audio

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thesyncim/gopus"
)

const (
	// SampleRate、Channels 是 Source 输出与 Opus 编码的格式：48 kHz 立体声。
	SampleRate = 48000
	Channels   = 2
	// FrameSamples 是一个 Opus 帧（20 ms）每个声道的样本数。
	FrameSamples = SampleRate / 50

	// idleClose 是最后一个收听者离开后保留采集的时间，便于快速恢复（如切换显示器、短暂静音）。
	idleClose = 3 * time.Second
	// resync：采集的样本位置比按真实时间算出的位置落后超过这么多时（采集停过、没有声音时 WASAPI 不出数据），
	// 补齐当前帧并跳到真实时间的位置，接收端把跳过的部分当作静音。
	resync = 100 * time.Millisecond
	// maxPacket 是一个 Opus 包的上限（RFC 6716 的 1275 字节）。
	maxPacket = 1275
)

// Source 是本机的系统音频采集。
type Source interface {
	// Open 开始采集默认输出设备的系统混音。out 在同一个 goroutine 上按顺序调用，pcm 是 48 kHz 立体声交错的 float32，
	// at 是 pcm 第一个样本的采集时刻。out 不能在 Open 返回之前调用；回调里不能保留 pcm。
	// fail 在采集中断、不会自己恢复时调用，在任意 goroutine 上；调用方随后仍会 Close 这次采集。
	Open(out func(pcm []float32, at time.Time), fail func(error)) (Capture, error)
}

// Capture 是一次采集。
type Capture interface {
	Close()
}

// Writer 是收听者的音频轨（*rtc.AudioTrack）。
type Writer interface {
	// WritePacket 发送一个 Opus 包，pos 是它第一个样本的位置（48 kHz 样本数）。可能阻塞；同一个收听者按顺序调用。
	WritePacket(pos uint64, payload []byte) error
}

// Status 是 Hub 的状态。
type Status struct {
	// Active：正在采集并转发。
	Active bool
	// Err 是最近一次打开采集失败或采集中断的错误，打开成功后清除。
	Err error
}

// 采集打开失败或中断后，仍有收听者时的重试间隔（可在测试中调整）。
var (
	retryMin = time.Second
	retryMax = 30 * time.Second
)

// retryReset：运行了这么久才中断的采集，重试间隔从头算。
const retryReset = 30 * time.Second

// Hub 管理采集与编码：至少有一个收听者时打开，最后一个收听者离开 idleClose 之后关闭。
type Hub struct {
	src    Source
	notify func(Status)
	epoch  time.Time

	// 锁的顺序：mu 在 encMu 之前。采集回调只取 encMu，收听者列表经 writers 读取。
	mu        sync.Mutex
	listeners []*sender
	writers   atomic.Pointer[[]*sender]
	capture   Capture
	// opening：正在后台打开采集（src.Open 可能要几秒，不能占着调用方，见 open）。
	opening bool
	closed  bool
	idle    *time.Timer
	// retry 是安排好的重新打开，retryWait 是上次的间隔；openedAt 是最近一次打开成功的时间。
	retry     *time.Timer
	retryWait time.Duration
	openedAt  time.Time
	ceiling   int
	est       int
	status    Status

	// enc 以下只在采集回调与 setRate 中使用，由 encMu 保护。
	encMu    sync.Mutex
	enc      *gopus.Encoder
	gen      int
	rate     int
	started  bool
	frame    []float32
	n        int
	framePos uint64
	next     uint64
	pkt      []byte
}

// DefaultCeiling 是没有设置过时的码率上限。
const DefaultCeiling = 96_000

// NewHub 返回一个 Hub。notify 在状态变化时调用（可能持有 Hub 的锁，不能回调 Hub），可为 nil。
func NewHub(src Source, notify func(Status)) *Hub {
	if notify == nil {
		notify = func(Status) {}
	}
	return &Hub{
		src: src, notify: notify, epoch: time.Now(), ceiling: DefaultCeiling,
		frame: make([]float32, FrameSamples*Channels), pkt: make([]byte, maxPacket),
	}
}

// SetListening 加入或移除一个收听者。
func (h *Hub) SetListening(w Writer, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.listeners, func(l *sender) bool { return l.w == w })
	switch {
	case on && i < 0:
		h.listeners = append(h.listeners, &sender{w: w})
	case !on && i >= 0:
		h.listeners[i].close()
		h.listeners = append(h.listeners[:i], h.listeners[i+1:]...)
	default:
		return
	}
	ws := slices.Clone(h.listeners)
	h.writers.Store(&ws)
	if len(h.listeners) > 0 {
		if h.idle != nil {
			h.idle.Stop()
			h.idle = nil
		}
		h.open()
		return
	}
	h.stopRetry()
	if (h.capture != nil || h.opening) && h.idle == nil {
		h.idle = time.AfterFunc(idleClose, h.closeIdle)
	}
}

// Listening 报告 w 是否在收听。
func (h *Hub) Listening(w Writer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.listeners, func(l *sender) bool { return l.w == w })
}

func (h *Hub) closeIdle() {
	h.mu.Lock()
	if len(h.listeners) > 0 || h.idle == nil {
		h.mu.Unlock()
		return
	}
	h.idle = nil
	c := h.stop()
	h.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// open 在没有采集时开始打开采集；调用方持有 h.mu。src.Open 在后台 goroutine 上执行
// （macOS 上要列出可共享内容、启动 SCStream，锁屏时可能等到超时），完成时如果已经没有收听者就直接关掉。
func (h *Hub) open() {
	if h.capture != nil || h.opening || h.closed {
		return
	}
	h.stopRetry()
	enc, err := newEncoder(h.currentRate())
	if err != nil {
		h.setStatus(Status{Err: err})
		return
	}
	h.encMu.Lock()
	h.gen++
	gen := h.gen
	h.enc, h.rate, h.started, h.n = enc, h.currentRate(), false, 0
	h.encMu.Unlock()
	h.opening = true
	go h.opened(gen, h.src.Open)
}

// scheduleRetry 在仍有收听者时退避后重新打开采集；调用方持有 h.mu。
func (h *Hub) scheduleRetry() {
	if h.closed || len(h.listeners) == 0 || h.retry != nil {
		return
	}
	h.retryWait = min(max(h.retryWait*2, retryMin), retryMax)
	var t *time.Timer
	t = time.AfterFunc(h.retryWait, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.retry != t {
			return
		}
		h.retry = nil
		if len(h.listeners) > 0 {
			h.open()
		}
	})
	h.retry = t
}

func (h *Hub) stopRetry() {
	if h.retry != nil {
		h.retry.Stop()
		h.retry = nil
	}
}

// failed 处理运行中断的采集：关掉它，仍有收听者时退避后重新打开。
func (h *Hub) failed(gen int, err error) {
	h.mu.Lock()
	h.encMu.Lock()
	current := gen == h.gen
	if current && h.opening {
		// 打开还没返回就中断了：作废，由 opened 关掉并重试。
		h.gen++
		h.enc = nil
	}
	h.encMu.Unlock()
	if !current || h.capture == nil {
		h.mu.Unlock()
		return
	}
	c := h.stop()
	h.setStatus(Status{Err: err})
	if time.Since(h.openedAt) >= retryReset {
		h.retryWait = 0
	}
	h.scheduleRetry()
	h.mu.Unlock()
	c.Close()
}

func (h *Hub) opened(gen int, open func(func([]float32, time.Time), func(error)) (Capture, error)) {
	c, err := open(func(pcm []float32, at time.Time) { h.onPCM(gen, pcm, at) }, func(err error) { go h.failed(gen, err) })
	h.mu.Lock()
	h.opening = false
	h.encMu.Lock()
	current := gen == h.gen
	h.encMu.Unlock()
	switch {
	case err != nil:
		if current {
			h.encMu.Lock()
			h.gen++
			h.enc = nil
			h.encMu.Unlock()
		}
		h.setStatus(Status{Err: err})
		h.scheduleRetry()
		h.mu.Unlock()
		return
	case !current || h.closed || len(h.listeners) == 0:
		// 打开期间收听者都走了、采集已经中断（或 Hub 已关闭）：不保留。
		if current {
			h.encMu.Lock()
			h.gen++
			h.enc = nil
			h.encMu.Unlock()
		}
		if h.idle != nil {
			h.idle.Stop()
			h.idle = nil
		}
		h.scheduleRetry()
		h.mu.Unlock()
		c.Close()
		return
	}
	h.capture, h.openedAt = c, time.Now()
	h.setStatus(Status{Active: true})
	h.mu.Unlock()
}

// stop 停止编码并取下采集，由调用方在释放 h.mu 之后关闭（Close 可能要几秒）；调用方持有 h.mu。
func (h *Hub) stop() Capture {
	c := h.capture
	if c == nil {
		return nil
	}
	h.capture = nil
	h.encMu.Lock()
	h.gen++
	h.enc = nil
	h.encMu.Unlock()
	h.setStatus(Status{})
	return c
}

func (h *Hub) setStatus(s Status) {
	// 重试时每次都是新的错误值，内容相同就不再通知。
	if s == h.status || (s.Err != nil && h.status.Err != nil && s.Err.Error() == h.status.Err.Error()) {
		return
	}
	h.status = s
	h.notify(s)
}

// Status 返回当前状态。
func (h *Hub) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

// Close 关闭采集，之后不再打开。正在后台打开的采集在打开完成后关闭。
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	for _, l := range h.listeners {
		l.close()
	}
	h.listeners = nil
	h.writers.Store(nil)
	if h.idle != nil {
		h.idle.Stop()
		h.idle = nil
	}
	h.stopRetry()
	c := h.stop()
	h.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// SetCeiling 修改码率上限（bit/s）。
func (h *Hub) SetCeiling(bps int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ceiling = bps
	h.setRate(h.currentRate())
}

// Ceiling 返回码率上限。
func (h *Hub) Ceiling() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ceiling
}

// SetEstimate 设置码率跟随的带宽估计（Driver 的，bit/s）；0 表示没有估计，按上限编码。
func (h *Hub) SetEstimate(bps int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.est = bps
	h.setRate(h.currentRate())
}

// Rate 返回正在采集时的编码码率（bit/s），没有采集时为 0。视频的码率预算要先扣掉它。
func (h *Hub) Rate() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.capture == nil {
		return 0
	}
	return h.currentRate()
}

func (h *Hub) currentRate() int { return RateFor(h.ceiling, h.est) }

func (h *Hub) setRate(bps int) {
	h.encMu.Lock()
	defer h.encMu.Unlock()
	if h.enc == nil || bps == h.rate {
		return
	}
	if h.enc.SetBitrate(bps) == nil {
		h.rate = bps
	}
}

// minRate 是跟随带宽估计时的下限：低于它立体声音乐明显失真，而 GCC 的估计最低也有 100 kbps。
const minRate = 32_000

// RateFor 返回音频的编码码率：没有估计时取上限，否则取估计的 1/16，限制在 [minRate, ceiling] 之间
// （上限低于 minRate 时取上限）。1.5 Mbps 以上就是 96 kbps 的上限，视频仍拿到绝大部分带宽。
func RateFor(ceiling, est int) int {
	if est <= 0 {
		return ceiling
	}
	return min(ceiling, max(minRate, est/16))
}

func newEncoder(bps int) (*gopus.Encoder, error) {
	// RestrictedCelt：只用 CELT，低延迟、适合音乐和各种系统声音；只能在创建时指定。码率模式默认是 CVBR，能贴住目标码率。
	e, err := gopus.NewEncoder(gopus.EncoderConfig{SampleRate: SampleRate, Channels: Channels, Application: gopus.ApplicationRestrictedCelt})
	if err != nil {
		return nil, err
	}
	if err := e.SetBitrate(bps); err != nil {
		return nil, err
	}
	if err := e.SetComplexity(9); err != nil {
		return nil, err
	}
	e.SetDTX(true)
	return e, nil
}

// posAt 把时刻换成从 epoch 起的样本位置。
func (h *Hub) posAt(at time.Time) uint64 {
	d := at.Sub(h.epoch)
	if d < 0 {
		return 0
	}
	return uint64(d.Microseconds()) * SampleRate / 1_000_000
}

const resyncSamples = uint64(resync / time.Millisecond * SampleRate / 1000)

func (h *Hub) onPCM(gen int, pcm []float32, at time.Time) {
	h.encMu.Lock()
	defer h.encMu.Unlock()
	if gen != h.gen || h.enc == nil {
		return
	}
	start := h.posAt(at)
	if !h.started || start > h.next+resyncSamples {
		// 第一次、或者采集停过：补齐当前帧，之后从真实时间的位置继续（只往前跳，位置必须递增）。
		if h.started && h.n > 0 {
			clear(h.frame[h.n:])
			h.encodeFrame()
		}
		h.framePos, h.next, h.n, h.started = start, start, 0, true
	}
	h.next += uint64(len(pcm) / Channels)
	for len(pcm) > 0 {
		c := copy(h.frame[h.n:], pcm)
		h.n += c
		pcm = pcm[c:]
		if h.n == len(h.frame) {
			h.encodeFrame()
		}
	}
}

// encodeFrame 编码 h.frame 并排给所有收听者（见 sender）；调用方持有 encMu。
func (h *Hub) encodeFrame() {
	pos := h.framePos
	h.framePos += FrameSamples
	h.n = 0
	n, err := h.enc.Encode(h.frame, h.pkt)
	if err != nil {
		return
	}
	if ws := h.writers.Load(); ws != nil && len(*ws) > 0 {
		data := slices.Clone(h.pkt[:n])
		for _, w := range *ws {
			w.push(pos, data)
		}
	}
}
