package rtc

import (
	"maps"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// pacingFactor 是实验开关 PORTAL_PACING（如 2.5）：大于 0 时给大帧做短时 pacing，按带宽估计的这么多倍把
// 超出突发额度的包摊开发送；没设置时不做 pacing（见 newAPI）。用来在浅队列的限速下对比丢包与卡顿，再决定要不要默认打开。
var pacingFactor = func() float64 {
	f, err := strconv.ParseFloat(os.Getenv("PORTAL_PACING"), 64)
	if err != nil || f <= 0 {
		return 0
	}
	return f
}()

const (
	// pacerBurst：突发额度是按 pacing 速率这么长时间能发的字节数，至少 pacerMinBurst。
	// 小帧（静止补清、光标附近的变化）一次发完，不多出延迟；只有大帧（关键帧、大面积变化）超出的部分排队。
	pacerBurst    = 10 * time.Millisecond
	pacerMinBurst = 16 * 1200
	// pacerMinRate：带宽估计为 0 或负数时按这个算，速率为 0 时排队的包永远攒不够令牌。
	pacerMinRate = 100_000
	// pacerMaxDelay：排队超过按 pacing 速率这么长时间能发的字节数时，最早的包不再等、直接写出，
	// 弱网或 ICE 中断时队列不会无限增长，也不会在恢复后再多出数秒延迟。
	pacerMaxDelay = 250 * time.Millisecond
	// pacerMinWait：要等令牌时至少等这么久，浮点截断算出 0 时不空转。
	pacerMinWait = time.Millisecond
)

// burstPacer 是挂在 interceptor 链最外层的令牌桶：令牌够、前面没有排队时直接写出，否则排队、按速率写出。
// 在最外层，TWCC 序号和发送时间记在真正写出的时刻；NACK 重传在内层，不经过它。
type burstPacer struct {
	interceptor.NoOp
	factor float64

	mu sync.Mutex
	// est 是带宽估计，floor 是 Host 当前的编码码率（见 SetFloor），都是 bps；pacing 按两者中较大的算。
	est, floor int
	rate       float64 // 字节/秒
	burst      float64
	tokens     float64
	last       time.Time
	queue      []pacedPacket
	queueBytes int // queue 中的字节数
	timer      *time.Timer
	closed     bool
	now        func() time.Time
}

type pacedPacket struct {
	w       interceptor.RTPWriter
	h       rtp.Header
	payload []byte
	attr    interceptor.Attributes
}

func newBurstPacer(factor float64, startBitRate int) *burstPacer {
	p := &burstPacer{factor: factor, now: time.Now}
	p.SetRate(startBitRate)
	p.tokens = p.burst
	return p
}

// SetRate 按带宽估计 bps 设定 pacing 速率（估计与编码码率中较大者的 factor 倍）。
func (p *burstPacer) SetRate(bps int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.est = bps
	p.retune()
}

// SetFloor 设定 Host 当前的编码码率 bps，pacing 速率不低于它的 factor 倍。画面静止时 GCC 的估计会塌到实际发送量附近
// （发得少，一次延迟超标就降到接收速率的 0.85 倍），Host 这时不跟着降（见 desktop.rateState.follow），
// 画面一变化就按编码码率发；pacing 若仍按塌掉的估计算，包会排到 pacerMaxDelay，延迟多出几百毫秒。
func (p *burstPacer) SetFloor(bps int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if bps == p.floor {
		return
	}
	p.floor = bps
	p.retune()
}

// retune 按 est 与 floor 重算速率与突发额度；调用方持有 mu。
func (p *burstPacer) retune() {
	p.refill(p.now())
	p.rate = float64(max(p.est, p.floor, pacerMinRate)) * p.factor / 8
	p.burst = max(p.rate*pacerBurst.Seconds(), pacerMinBurst)
	p.tokens = min(p.tokens, p.burst)
}

func (p *burstPacer) refill(now time.Time) {
	if !p.last.IsZero() {
		p.tokens = min(p.tokens+now.Sub(p.last).Seconds()*p.rate, p.burst)
	}
	p.last = now
}

// BindLocalStream 实现 interceptor.Interceptor。
// 音频不经过 pacing：包小、码率低，排在大帧后面只会多出延迟。
func (p *burstPacer) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if strings.HasPrefix(strings.ToLower(info.MimeType), "audio/") {
		return w
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, attr interceptor.Attributes) (int, error) {
		n := h.MarshalSize() + len(payload)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.closed {
			return w.Write(h, payload, attr)
		}
		p.refill(p.now())
		if len(p.queue) == 0 && p.tokens >= float64(n) {
			p.tokens -= float64(n)
			return w.Write(h, payload, attr)
		}
		// 调用方会复用缓冲：排队时复制一份。
		p.queue = append(p.queue, pacedPacket{w: w, h: h.Clone(), payload: append([]byte(nil), payload...), attr: maps.Clone(attr)})
		p.queueBytes += n
		p.trim()
		p.schedule()
		return n, nil
	})
}

// schedule 安排在队首的包攒够令牌时写出；调用方持有 mu。
func (p *burstPacer) schedule() {
	if p.timer != nil || len(p.queue) == 0 {
		return
	}
	need := float64(p.queue[0].h.MarshalSize()+len(p.queue[0].payload)) - p.tokens
	wait := time.Duration(0)
	if need > 0 {
		wait = max(time.Duration(math.Ceil(need/p.rate*float64(time.Second))), pacerMinWait)
	}
	p.timer = time.AfterFunc(wait, p.drain)
}

// trim 在排队字节超过 pacerMaxDelay 对应的量时直接写出最早的包（令牌透支到 0）；调用方持有 mu。
func (p *burstPacer) trim() {
	limit := int(max(p.rate*pacerMaxDelay.Seconds(), 4*p.burst))
	for p.queueBytes > limit && len(p.queue) > 0 {
		p.pop()
		p.tokens = min(p.tokens, 0)
	}
}

// pop 写出队首的包；调用方持有 mu。
func (p *burstPacer) pop() {
	q := p.queue[0]
	n := q.h.MarshalSize() + len(q.payload)
	p.tokens -= float64(n)
	p.queueBytes -= n
	p.queue[0] = pacedPacket{}
	p.queue = p.queue[1:]
	_, _ = q.w.Write(&q.h, q.payload, q.attr)
}

func (p *burstPacer) drain() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.timer = nil
	if p.closed {
		return
	}
	p.refill(p.now())
	for len(p.queue) > 0 {
		q := p.queue[0]
		n := float64(q.h.MarshalSize() + len(q.payload))
		// 一个包比整个突发额度还大时也要发出去（令牌可以透支）。
		if p.tokens < n && p.tokens < p.burst {
			break
		}
		p.pop()
	}
	p.schedule()
}

// queued 返回排队中的包数。
func (p *burstPacer) queued() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}

// Close 实现 interceptor.Interceptor：丢掉还在排队的包。
func (p *burstPacer) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.queue, p.queueBytes = nil, 0
	return nil
}

// pacerFactory 让一个 API 的 PeerConnection 用上同一个 burstPacer（每个 Peer 单独建 API）。
type pacerFactory struct{ p *burstPacer }

func (f pacerFactory) NewInterceptor(string) (interceptor.Interceptor, error) { return f.p, nil }
