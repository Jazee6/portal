package desktop

import (
	"time"

	"github.com/pion/webrtc/v4/pkg/media"
)

// maxQueued 是排队等待写给一个观看者的帧数上限（60 fps 时约半秒）。平时写一帧远不到 1 毫秒，队列是空的；
// 连接正在 ICE restart、TURN 又拥塞时，Pion 的写入会卡住几秒到几十秒。
const maxQueued = 30

// outFrame 是排队等待写给一个观看者的一帧。
type outFrame struct {
	w     Writer
	codec Codec
	smp   media.Sample
	// encoded 是编码器输出的时刻，用来算 viewer.send；色度辅助帧为零，不统计。
	encoded time.Time
}

// makeRoom 在队列满时丢掉整个队列，之后从下一个关键帧接着发（辅助码流同样）。调用方持有 h.mu。
func (v *viewer) makeRoom() {
	if len(v.queue) < maxQueued {
		return
	}
	v.queue, v.waitKey, v.auxWaitKey, v.dropped = nil, true, true, true
}

// enqueue 把一帧排进 v 的队列，由 v 自己的 goroutine 写出：一个观看者写不动时，采集和其他观看者照常。
// 调用方持有 h.mu。
func (h *Hub) enqueue(st *stream, w Writer, v *viewer, f outFrame) {
	v.queue = append(v.queue, f)
	if !v.sending {
		v.sending = true
		go h.send(st, w, v)
	}
}

// send 按顺序写出 v 的队列，写完就结束。v 已经离开（或换了显示器）时丢掉剩下的帧。
func (h *Hub) send(st *stream, w Writer, v *viewer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(v.queue) > 0 && st.viewers[w] == v && !h.closed {
		f := v.queue[0]
		v.queue[0] = outFrame{}
		v.queue = v.queue[1:]
		h.mu.Unlock()
		_ = f.w.WriteFrame(string(f.codec), f.smp)
		done := time.Now()
		h.mu.Lock()
		if !f.encoded.IsZero() {
			v.send.add(done.Sub(f.encoded))
		}
		if v.dropped {
			// 又写得动了。卡住期间不请求关键帧：反正发不出去，还会让其他观看者的画面变糊。
			v.dropped = false
			if v.waitKey && st.viewers[w] == v {
				h.keyframe(st)
			}
		}
	}
	v.queue, v.sending = nil, false
}
