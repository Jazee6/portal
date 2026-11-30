// Package desktop 是 Desktop 的采集编码管线：平台实现（Source）输出 H.264，Hub 按显示器把同一份码流写给所有观看者。
package desktop

import (
	"errors"
	"sync"
	"time"

	"github.com/pion/webrtc/v4/pkg/media"
)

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

// Sample 是编码后的一帧：Annex B 格式的 H.264，关键帧前带 SPS / PPS。
type Sample struct {
	Data     []byte
	Keyframe bool
}

// Source 是平台的采集编码实现。
type Source interface {
	Displays() ([]Display, error)
	// Open 开始采集并编码一个显示器。out 在任意 goroutine 上按顺序调用，不能在 Open 返回之前调用。
	Open(displayID string, out func(Sample)) (Stream, error)
}

// Stream 是一个显示器的采集编码。
type Stream interface {
	// Keyframe 请求尽快输出关键帧（画面静止时也要输出）。
	Keyframe()
	Close()
}

// Writer 是观看者的视频轨（*webrtc.TrackLocalStaticSample）。
type Writer interface {
	WriteSample(media.Sample) error
}

const (
	// keyframeGap 是两次关键帧请求之间的最短间隔，多个观看者同时请求时合并。
	keyframeGap = 250 * time.Millisecond
	// idleClose 是最后一个观看者离开后保留采集的时间，便于快速切回。
	idleClose = 3 * time.Second
)

// Hub 按显示器共享采集编码：每个显示器一个 Stream，编码结果写给所有观看该显示器的 Writer。
type Hub struct {
	src Source

	mu      sync.Mutex
	streams map[string]*stream
	closed  bool
}

type stream struct {
	s       Stream
	viewers map[Writer]*viewer
	// gen 在观看者增减时递增，用来作废延迟关闭。
	gen      int
	keyAsked time.Time
	// keyPending：间隔内的请求已合并到一次延后的请求中。
	keyPending bool
}

type viewer struct {
	last time.Time
	// waitKey：刚接入的观看者从关键帧开始接收，避免解码出花屏。
	waitKey bool
}

// NewHub 创建 Hub。
func NewHub(src Source) *Hub {
	return &Hub{src: src, streams: map[string]*stream{}}
}

// Displays 返回显示器列表。
func (h *Hub) Displays() ([]Display, error) { return h.src.Displays() }

// Attach 让 w 开始接收某个显示器的码流；必要时开始采集，并请求关键帧。
func (h *Hub) Attach(displayID string, w Writer) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errors.New("desktop: hub closed")
	}
	st, ok := h.streams[displayID]
	if !ok {
		st = &stream{viewers: map[Writer]*viewer{}}
		s, err := h.src.Open(displayID, func(smp Sample) { h.write(st, smp) })
		if err != nil {
			return err
		}
		st.s = s
		h.streams[displayID] = st
	}
	st.viewers[w] = &viewer{waitKey: true}
	st.gen++
	h.keyframe(st)
	return nil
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
	if len(st.viewers) > 0 {
		return
	}
	gen := st.gen
	time.AfterFunc(idleClose, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.streams[displayID] == st && st.gen == gen {
			delete(h.streams, displayID)
			go st.s.Close()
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
		if !h.closed {
			st.keyAsked = time.Now()
			go st.s.Keyframe()
		}
	})
}

// write 把一帧写给所有观看者。时间戳按各自的实际间隔推进（画面不变时不出帧）。
func (h *Hub) write(st *stream, smp Sample) {
	type out struct {
		w Writer
		d time.Duration
	}
	h.mu.Lock()
	now := time.Now()
	outs := make([]out, 0, len(st.viewers))
	for w, v := range st.viewers {
		if v.waitKey && !smp.Keyframe {
			continue
		}
		d := now.Sub(v.last)
		if v.last.IsZero() || d <= 0 {
			d = time.Second / 60
		}
		v.last, v.waitKey = now, false
		outs = append(outs, out{w, d})
	}
	h.mu.Unlock()
	for _, o := range outs {
		_ = o.w.WriteSample(media.Sample{Data: smp.Data, Duration: o.d})
	}
}

// Close 停止所有采集。
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	all := h.streams
	h.streams = map[string]*stream{}
	h.mu.Unlock()
	for _, st := range all {
		st.s.Close()
	}
}
