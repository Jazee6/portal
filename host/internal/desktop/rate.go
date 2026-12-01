package desktop

import "time"

// 码率控制：编码码率跟随 Driver 的带宽估计（GCC），档位只给分辨率和码率上限；帧率随码率降低。
// 自动档在估计持续偏低时降到流畅的分辨率，持续够用时再升回清晰。

const (
	// minBitRate 是码率下限。
	minBitRate = 300_000
	// rateHeadroom 给 RTP 头和 NACK 重传留出余量。
	rateHeadroom = 0.9
	// 自动档：目标码率持续低于 autoDown 时降到流畅，持续不低于 autoUp 时升回清晰。
	autoDown = 2_500_000
	autoUp   = 5_000_000
)

// 自动档的切换等待时间（可在测试中调整）。
var (
	autoDownAfter = 5 * time.Second
	// autoUpAfter 是升回清晰前的等待时间；升回后不到 autoFlap 又降下来时加倍，最多 autoUpMax。
	autoUpAfter = 10 * time.Second
	autoUpMax   = 2 * time.Minute
	autoFlap    = time.Minute
)

// frameRate 返回码率 bitRate 下的帧率上限：码率低时少出帧，每帧更清楚。
func frameRate(bitRate int) int {
	switch {
	case bitRate >= 2_000_000:
		return maxFPS
	case bitRate >= 800_000:
		return 30
	default:
		return 15
	}
}

// rateState 是一个显示器的码率控制状态。
type rateState struct {
	// target 是由带宽估计得出的码率（未按档位截断）；0 表示没有估计，用档位的码率。
	target int
	// bitRate、fps 是已交给 Stream 的值；0 表示还没交过。fresh：Stream 是新打开的，要再交一次。
	bitRate, fps int
	fresh        bool

	// 最近一个统计窗口（至少 1 秒）里实际发出的码率。
	sentBytes int
	sentSince time.Time
	sentRate  int

	// 自动档
	low bool
	// since 是切换条件开始成立的时间。
	since  time.Time
	upWait time.Duration
	// upAt 是上次升回清晰的时间。
	upAt time.Time
}

// sent 记入 n 字节并返回实际发送码率。
func (r *rateState) sent(now time.Time, n int) int {
	if r.sentSince.IsZero() {
		r.sentSince = now
	}
	r.sentBytes += n
	if d := now.Sub(r.sentSince); d >= time.Second {
		r.sentRate = int(float64(r.sentBytes*8) / d.Seconds())
		r.sentBytes, r.sentSince = 0, now
	}
	return r.sentRate
}

// follow 按新的估计 est（0 表示没有）更新 target。
func (r *rateState) follow(now time.Time, est int) {
	if est <= 0 {
		r.target = 0
		return
	}
	t := max(int(float64(est)*rateHeadroom), minBitRate)
	if r.target > 0 && r.bitRate > 0 {
		sent := r.sent(now, 0)
		switch {
		case t < r.target && sent < r.bitRate/2:
			// 画面静止时码流很小，GCC 可能因为几个延迟抖动就把估计压到实际码率附近。
			// 实际发送不到当前码率一半时不跟着降，等真正跑起流量、出现拥塞再降。
			return
		case t > r.target:
			// 反过来，码流小时 GCC 的估计会一路涨（没有流量就测不出上限）。
			// 和 libwebrtc 一样，上涨不超过实际发送码率的 1.5 倍。
			t = min(t, max(r.target, sent*3/2))
		}
	}
	r.target = t
}
