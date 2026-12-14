package desktop

import (
	"cmp"
	"time"
)

// 码率控制：编码码率跟随 Driver 的带宽估计（GCC），档位只给分辨率和码率上限；帧率随码率降低。
// 自动档在估计持续偏低时降到流畅的分辨率，持续够用时再升回清晰。

const (
	// minBitRate 是码率下限。
	minBitRate = 300_000
	// keepMinFPS 是不降分辨率（KeepResolution）时的最低帧率。
	keepMinFPS = 5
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
	// probeAfter：拥塞降码率后画面静止这么久，就假定带宽已经恢复（见 rateState.probe）。
	probeAfter = 10 * time.Second
	// probeRecheck：还在发送（如静止补清）时，过这么久再查一次是否静止了（静止时没有新的估计回调）。
	probeRecheck = 2 * time.Second
	// fpsUpAfter：帧率要升一档时，码率持续高出门槛 fpsUpMargin 这么久才升（降时立即按门槛）。
	// 估计在门槛附近来回时帧率不会跟着来回切，每次切都要改编码器帧率。
	fpsUpAfter = 3 * time.Second
)

// fpsUpMargin 是升帧率时码率要高出门槛的比例（百分比）。
const fpsUpMargin = 15

// frameRate 返回编码尺寸 w×h、码率 bitRate 下的帧率：码率低时少出帧，每帧更清楚。limit 是帧率上限（见 fpsCap）。
// 高帧率要求码率不低于 highRateMin（见 highRate），再往下先降到 60，再按原来的规则降到 30、15；
// 自动档在 2.5 Mbps 以下才降分辨率，所以先降帧率、再降分辨率。
// keep（不降分辨率）时分辨率一直不变，门槛按编码像素数从 1920×1080 的 2 / 0.8 / 0.4 Mbps 缩放（不低于这三个值），
// 依次降到 30、15，最低 keepMinFPS：每像素每帧的比特数与原来的规则在流畅分辨率下相同。
func frameRate(bitRate, limit, w, h int, keep bool) int {
	if limit > maxFPS && bitRate >= highRate(w, h) {
		return limit
	}
	if keep {
		s := max(float64(w)*float64(h)/(1920*1080), 1)
		switch b := float64(bitRate); {
		case b >= 2_000_000*s:
			return maxFPS
		case b >= 800_000*s:
			return 30
		case b >= 400_000*s:
			return 15
		default:
			return keepMinFPS
		}
	}
	switch {
	case bitRate >= 2_000_000:
		return maxFPS
	case bitRate >= 800_000:
		return 30
	default:
		return 15
	}
}

// highRate 返回编码尺寸 w×h 下开到高帧率所需的最低码率：按像素数从 2560×1600 的 4 Mbps 缩放
// （每像素每帧的比特数与 2560×1600 在 60 fps、2 Mbps 时相同），最低 2 Mbps，不低于 60 fps 一档的门槛。
// 例如 2560×1440 为 3.6 Mbps，1920×1080 约 2 Mbps；固定 4 Mbps 时流畅档（上限正好 4 Mbps）几乎开不到 120。
func highRate(w, h int) int {
	return max(int(int64(4_000_000)*int64(w*h)/(2560*1600)), 2_000_000)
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

	// est 是上一次的估计；dropAt 是上次因拥塞降码率的时间。
	est    int
	dropAt time.Time
	// probing：静止后已假定带宽恢复、码率放回上限（见 probe），这时只在 GCC 降估计时才往下降。
	probing bool
	// probeTimer：已安排到时再检查 probe。
	probeTimer bool
	// fpsUpSince 是可以升帧率的条件开始成立的时间（见 pickFPS）；fpsTimer：已安排到时再检查。
	fpsUpSince time.Time
	fpsTimer   bool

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

// follow 按新的估计 est（0 表示没有）更新 target。limit 是当前档位的码率上限。
func (r *rateState) follow(now time.Time, est, limit int) {
	if est <= 0 {
		r.target, r.est, r.probing = 0, 0, false
		return
	}
	// GCC 检测到拥塞（延迟增长或丢包）时把估计降到收到速率的 0.85 倍左右。
	dropping := r.est > 0 && est < r.est*95/100
	if r.probing && !dropping {
		// probing 时与期间的峰值比：估计一点点往下掉（每次不到 5%）也要能认出来，不能一直按上限灌。
		r.est = max(r.est, est)
	} else {
		r.est = est
	}
	t := max(int(float64(est)*rateHeadroom), minBitRate)
	if r.probing && limit > 0 && t >= limit {
		// 估计已经够档位上限：带宽确实恢复了，回到正常跟随。
		r.target, r.probing = t, false
		return
	}
	if r.target > 0 && r.bitRate > 0 {
		sent := r.sent(now, 0)
		switch {
		case t < r.target && sent < r.bitRate/2:
			// 画面静止时码流很小，GCC 可能因为几个延迟抖动就把估计压到实际码率附近。
			// 实际发送不到当前码率一半时不跟着降，等真正跑起流量、出现拥塞再降。
			return
		case t < r.target && r.probing && !dropping:
			// 静止期间的估计偏低（只涨到实际发送的 1.5 倍），刚动起来时还没追上；GCC 降估计才说明带宽不够。
			return
		case t > r.target:
			// 反过来，码流小时 GCC 的估计会一路涨（没有流量就测不出上限）。
			// 和 libwebrtc 一样，上涨不超过实际发送码率的 1.5 倍。
			t = min(t, max(r.target, sent*3/2))
		}
	}
	// 没有估计时用的是档位码率（r.bitRate；Stream 还没打开时是档位上限），第一次估计就低于它也算降，
	// 否则之后静止时 probe 不会把码率放回去。
	if t < r.target || (r.target == 0 && t < cmp.Or(r.bitRate, limit)) {
		r.dropAt, r.probing = now, false
	}
	r.target = t
}

// pickFPS 按码率 rate 选帧率，f 是不带滞回的规则（frameRate）。降帧率立即生效；升帧率要码率高出门槛 fpsUpMargin
// 并持续 fpsUpAfter，否则保持当前帧率。新打开的 Stream（fresh）直接用 f 的结果。
// 返回帧率，以及还要等多久再检查（0 表示不用）。
func (r *rateState) pickFPS(now time.Time, rate int, f func(int) int) (int, time.Duration) {
	want := f(rate)
	if r.fresh || r.fps == 0 || want <= r.fps {
		r.fpsUpSince = time.Time{}
		return want, 0
	}
	up := f(rate * 100 / (100 + fpsUpMargin))
	if up <= r.fps {
		r.fpsUpSince = time.Time{}
		return r.fps, 0
	}
	if r.fpsUpSince.IsZero() {
		r.fpsUpSince = now
	}
	if wait := fpsUpAfter - now.Sub(r.fpsUpSince); wait > 0 {
		return r.fps, wait
	}
	r.fpsUpSince = time.Time{}
	return up, 0
}

// probe 处理拥塞过后画面一直静止的情况：没有流量，GCC 测不出带宽已经恢复（估计最多涨到实际发送的 1.5 倍），
// 码率和自动档的分辨率会一直停在低位。上次降码率之后静止超过 probeAfter，就假定带宽已经恢复，把码率放回档位上限；
// 带宽其实不够时，一动起来 GCC 就会降估计，再跟着降（自动档来回切换时，升回的等待时间会加倍）。
// 返回还要等多久再检查，0 表示不用再查。
func (r *rateState) probe(now time.Time) time.Duration {
	if r.probing || r.target <= 0 || r.bitRate <= 0 || r.dropAt.IsZero() || r.target >= MaxBitRate {
		return 0
	}
	if r.sent(now, 0) >= r.bitRate/2 {
		// 还在发送：画面在动时估计会继续回调；但静止补清的流量停下之后不会再有回调，所以到时再查一次。
		return probeRecheck
	}
	if wait := probeAfter - now.Sub(r.dropAt); wait > 0 {
		return wait
	}
	r.target, r.probing = MaxBitRate, true
	return 0
}
