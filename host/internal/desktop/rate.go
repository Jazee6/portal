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
	// probeStep：probing 中画面在动、估计在涨时，每隔这么久把码率翻一倍，直到档位上限（见 rateState.probe）。
	probeStep = time.Second
	// 没有证据时的上探（见 rateState.blindProbe）：流量不够、估计涨不动时，每隔 probeAfter 把码率翻一倍，最多到 blindMax；
	// 上探之后又因拥塞降下来，间隔从 probeAfter 起每次加倍，最多 blindWaitMax。
	blindWaitMax = 2 * time.Minute
	// probeStall：probing 中画面在动，估计这么久没涨、又不到实际发送的一半，就不再等估计下跌（见 rateState.probeStuck）。
	probeStall = 3 * time.Second
	// fpsUpAfter：帧率要升一档时，码率持续高出门槛 fpsUpMargin 这么久才升（降时立即按门槛）。
	// 估计在门槛附近来回时帧率不会跟着来回切，每次切都要改编码器帧率。
	fpsUpAfter = 3 * time.Second
	// 升帧率之后不到 fpsUpFail 就因为码率下降又降回来，说明这一档撑不住：下次升之前至少等 fpsBackoffMin，每次加倍，
	// 最多 fpsBackoffMax（见 rateState.pickFPS）。撑过 fpsUpFail 或带宽回到档位上限时清零。
	fpsUpFail     = 10 * time.Second
	fpsBackoffMin = 10 * time.Second
	fpsBackoffMax = 2 * time.Minute
	// sizeResetAfter：这么久没有画面变化帧，就清掉按帧大小限的帧率（见 rateState.frameCap）。
	sizeResetAfter = 3 * time.Second
	// 按帧大小限了帧率却没有用时（见 rateState.capWorks），这么久之内不再限，每次加倍。
	capBackoffMin = 10 * time.Second
	capBackoffMax = 2 * time.Minute
)

// 按帧大小限帧率（见 rateState.frameCap）：画面变化帧的码率连续 overWindows 个统计窗口超过编码码率的 overPercent% 时触发。
// 限出的帧率先不低于 sizeMinFPS：画面从静止转为变化时 GCC 常把估计塌到 1–2 Mbps（并没有拥塞），按它压到 5 fps 后
// 只发约 2 Mbps，估计要十几秒才爬回来（2026-12-19 局域网实测，这时估计每 2 秒涨约 17%）。
// 到了 sizeMinFPS 仍超标、且 overWindows 个窗口里估计涨得不到 deepRisePercent% 时，才降到 keepMinFPS：
// 真的带宽不够时丢包把估计压在最低（3 Mbps 限速下 68 kbps），15 fps 仍发约 6.7 Mbps；降到 5 fps 后丢包少 6–10 倍、
// 卡顿从 126 秒降到 32 秒，估计回到约 2.8 Mbps（同日实测）。
const (
	overPercent     = 130
	overWindows     = 2
	capDropPercent  = 75
	sizeMinFPS      = 15
	deepRisePercent = 10
)

// blindMax 是没有证据时上探的上限：够自动档升回清晰、开到 60 fps，再往上要等画面动起来、估计跟着涨。
const blindMax = autoUp

// movingRate：最近一个统计窗口里画面变化帧的码率不低于这么多（bps），就算画面在动（见 rateState.moving）。
// 用固定值而不是编码码率的比例：码率上调后编码器的输出常常不跟着涨（AMD 每帧有最小大小，15 fps 下动画一直约
// 0.35 Mbps），按比例算会在码率涨上去之后又被当成静止（2026-12-20 实测）。任务栏网速监视每 110 ms 重画一次
// 也算变化帧，但只有约 36 kbps。
const movingRate = 100_000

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
	// changeRate 是最近一个统计窗口里画面变化帧的码率（见 moving）。
	changeRate int
	// 同一窗口里画面变化帧（不含关键帧、辅助帧与补清帧，见 frame）的字节数与帧数；lastChange 是最近一个变化帧的时间。
	changeBytes, changeFrames int
	lastChange                time.Time
	// over 是变化帧码率连续超标的窗口数；capFrame 是触发时这些帧的平均大小（字节），非 0 时按它限帧率（见 frameCap）；
	// capFPS 是量 capFrame 时的帧率，capRatio 是那时变化帧码率与码率之比（%，0 表示不用再查，见 capWorks）。
	over, capFrame, capFPS, capRatio int
	// lowWindows、lowRatio：降帧率之后完整统计窗口的个数与比例之和（见 capWorks）。
	lowWindows, lowRatio int
	// capBlock 之前不按帧大小限帧率：上次限了没用（见 capWorks）；capBackoff 是下次的等待时间。
	capBlock   time.Time
	capBackoff time.Duration
	// prevRate、prevFPS 是上一个统计窗口结束时的码率与帧率。
	prevRate, prevFPS int
	// capTimer：已安排到时检查是否清掉 capFrame。
	capTimer bool
	// lastEst 是最近一次的带宽估计（不经 probing 的峰值处理）。在 sizeMinFPS 仍超标时，floorEst 是开始超标时的估计、
	// floorOver 是连续超标的窗口数；deep：估计一直不涨，按帧大小限的帧率可以降到 keepMinFPS（见 frameCap）。
	lastEst, floorEst, floorOver int
	deep                         bool
	// netLimited：编码码率由带宽估计决定（低于档位上限）。只有这时才按帧大小限帧率：
	// 码率是档位上限时超出只是比档位多发，带宽够（局域网清晰档的动画 8 Mbps 实发约 15 Mbps，估计 31 Mbps）。
	netLimited bool

	// est 是上一次的估计；dropAt 是上次因拥塞降码率的时间；activeAt 是最近一次在发送（见 active）的时间。
	est      int
	dropAt   time.Time
	activeAt time.Time
	// probing：码率已经上探到估计以上（见 probe、blindProbe），这时只在 GCC 降估计时才往下降。
	probing bool
	// probeRise 是 probing 开始或其间估计上一次创新高的时间（见 probeStuck）。
	probeRise time.Time
	// probeStepAt、probeStepEst：上一次定 probing 码率的时间与当时的估计（见 probe）。
	probeStepAt  time.Time
	probeStepEst int
	// blindWait 是下一次没有证据的上探要等的时间，0 表示 probeAfter（见 blindProbe）。
	blindWait time.Duration
	// probeTimer：已安排到时再检查 probe。
	probeTimer bool
	// fpsUpSince 是可以升帧率的条件开始成立的时间（见 pickFPS）；fpsTimer：已安排到时再检查。
	fpsUpSince time.Time
	fpsTimer   bool
	// fpsUpAt 是上次升帧率的时间（撑过 fpsUpFail 后清掉）；fpsBackoff 是升帧率失败后的等待时间（0 表示按 fpsUpAfter）。
	fpsUpAt    time.Time
	fpsBackoff time.Duration

	// 自动档
	low bool
	// since 是切换条件开始成立的时间。
	since  time.Time
	upWait time.Duration
	// upAt 是上次升回清晰的时间。
	upAt time.Time
}

// reset 返回换了 lead 之后的状态：只保留与 lead 无关的部分（交给 Stream 的值、发送统计、当前分辨率、已安排的定时器）。
func (r *rateState) reset() rateState {
	return rateState{
		bitRate: r.bitRate, fps: r.fps, fresh: r.fresh, prevRate: r.prevRate, prevFPS: r.prevFPS,
		sentBytes: r.sentBytes, sentSince: r.sentSince, sentRate: r.sentRate, changeRate: r.changeRate,
		changeBytes: r.changeBytes, changeFrames: r.changeFrames, lastChange: r.lastChange,
		capTimer: r.capTimer, probeTimer: r.probeTimer, fpsTimer: r.fpsTimer, low: r.low,
	}
}

// sent 记入 n 字节并返回实际发送码率。
func (r *rateState) sent(now time.Time, n int) int {
	if r.sentSince.IsZero() {
		r.sentSince = now
	}
	r.sentBytes += n
	if d := now.Sub(r.sentSince); d >= time.Second {
		r.sentRate = int(float64(r.sentBytes*8) / d.Seconds())
		change := int(float64(r.changeBytes*8) / d.Seconds())
		r.changeRate = change
		// 码率刚下调的窗口里编码器还按旧码率出帧（缓冲约 0.5 秒），按两个窗口里较高的码率比。
		limit := max(r.bitRate, r.prevRate)
		whole := r.prevFPS == r.fps
		r.prevRate, r.prevFPS = r.bitRate, r.fps
		if r.netLimited && whole && r.changeFrames > 0 && limit > 0 {
			r.capWorks(now, change*100/limit)
		}
		switch {
		case !r.netLimited:
			// 估计回到档位上限以上（带宽恢复了）：清掉，下次超标重新检测。capExpired 靠不住：
			// 任务栏上的网速监视每 110 ms 重画一次，也算画面变化帧，画面看着静止也不会清。
			r.capFrame, r.over, r.floorEst, r.floorOver, r.deep = 0, 0, 0, 0, false
			r.capBlock, r.capBackoff = time.Time{}, 0
		case r.bitRate <= 0 || r.changeFrames == 0 || change*100 <= limit*overPercent:
			r.over, r.floorEst, r.floorOver = 0, 0, 0
			// 不超标且帧变小了（画面变轻，比如从动画换成打字）：按新的帧大小放宽上限。
			if avg := r.changeBytes / max(r.changeFrames, 1); r.changeFrames > 0 && avg < r.capFrame {
				if limit >= avg*8*maxFPS {
					// 已经限不住帧率：清掉，画面再变重时重新检测（留着的话 raiseCap 不会在同一帧率下更新它）。
					r.capFrame, r.deep = 0, false
				} else {
					r.capFrame, r.capFPS, r.capRatio = avg, r.fps, 0
				}
			}
		case r.capFrame > 0 && r.fps <= sizeMinFPS && !r.deep:
			// 已经限到 sizeMinFPS 还超标：看估计在不在涨（见 sizeMinFPS 的说明）。
			if r.floorEst == 0 || r.lastEst*100 >= r.floorEst*(100+deepRisePercent) {
				r.floorEst, r.floorOver = r.lastEst, 0
			}
			// floorEst 记在第一个窗口，要再过 overWindows 个窗口才比较（局域网回升时每个窗口只涨约 8%）。
			if r.floorOver++; r.floorOver > overWindows {
				r.deep = true
			}
			r.raiseCap(change*100/limit, r.changeBytes/r.changeFrames)
		case now.Before(r.capBlock):
			r.over = 0
		default:
			if r.over++; r.over >= overWindows {
				// 编码器压不到码率（AMD 每帧有压不下去的最小大小，见 roadmap 实验 §5）：按这时的帧大小限帧率。
				// 限过之后仍超标（画面更复杂），按新的帧大小再降。
				r.raiseCap(change*100/limit, r.changeBytes/r.changeFrames)
				r.over = 0
			}
		}
		r.sentBytes, r.sentSince = 0, now
		r.changeBytes, r.changeFrames = 0, 0
	}
	return r.sentRate
}

// raiseCap 在超标的窗口里（变化帧码率与码率之比 ratio，%；平均帧大小 avg）更新 capFrame：只在还没限、
// 或帧率比量 capFrame 时更高时更新。已经按帧大小把帧率降下来之后，同一帧率和更低帧率下量到的帧不用：
// 降帧率时放大平均码率的编码器（AMD，见 mfEncoder.meanBitRate）每帧会用满 rate / fps，帧大小跟着码率涨，
// 用它重设 capFrame，帧率按它算就永远升不回来（2026-12-20 局域网实测：估计塌到 6.7 Mbps 后 capFrame 从 20 KB
// 涨到 87 KB，在 15 fps 停到估计超过档位上限）。限得对不对由 capWorks 看。
func (r *rateState) raiseCap(ratio, avg int) {
	if r.capFrame == 0 || r.fps > r.capFPS {
		r.capFrame, r.capFPS, r.capRatio = avg, r.fps, ratio
		r.lowWindows, r.lowRatio = 0, 0
	}
}

// capWorks 在按帧大小降了帧率之后，用 overWindows 个完整的统计窗口（变化帧码率与码率之比 ratio，%）检查降帧率
// 有没有用：每帧有最小大小时，帧率减半超标的比例也差不多减半（2026-12-20 限速 3 Mbps：30 fps 超出 1.4–1.9 倍，
// 15 fps 约 1.0 倍）；放大平均码率的编码器每帧用满预算，帧率降了比例不变（同日局域网：60、30、15 fps 都超出约 1.3 倍，
// 这部分由 GCC 降估计来消化）。比例没降到触发时的 capDropPercent% 以下就清掉，capBackoff 之内不再限
// （每次加倍，最多 capBackoffMax；带宽恢复时重置）。
func (r *rateState) capWorks(now time.Time, ratio int) {
	if r.capFrame <= 0 || r.capRatio <= 0 || r.fps >= r.capFPS {
		return
	}
	r.lowWindows++
	r.lowRatio += ratio
	if r.lowWindows < overWindows {
		return
	}
	if r.lowRatio/r.lowWindows*100 > r.capRatio*capDropPercent {
		r.capFrame, r.over, r.floorEst, r.floorOver, r.deep = 0, 0, 0, 0, false
		r.capBackoff = min(max(r.capBackoff*2, capBackoffMin), capBackoffMax)
		r.capBlock = now.Add(r.capBackoff)
	}
	r.capRatio = 0
}

// moving 报告画面是否在动：最近一个统计窗口里画面变化帧的码率不低于 movingRate。
// 不能只看实际发送：码率压到 1 Mbps 以下时编码器常常只出一半（3 Mbps 限速下 AMD HEVC 0.7 Mbps 只发 0.3–0.43 Mbps），
// 画面一直在动也会被当成静止（2026-12-20 实测）。
func (r *rateState) moving(now time.Time) bool {
	r.sent(now, 0)
	return r.changeRate >= movingRate
}

// active 报告是否真的在按编码码率发送：实际发送不低于码率一半（包括静止补清），或画面在动（见 moving）。
// 是的话记下时间，probe 要静止持续 probeAfter 才放回上限。
func (r *rateState) active(now time.Time) bool {
	if r.bitRate <= 0 || (r.sent(now, 0) < r.bitRate/2 && !r.moving(now)) {
		return false
	}
	r.activeAt = now
	return true
}

// frame 记入一个画面变化帧的 n 字节（在 sent 之前调用）。关键帧、辅助帧与补清帧不算：它们大，但不随帧率出。
func (r *rateState) frame(now time.Time, n int) {
	r.changeBytes += n
	r.changeFrames++
	r.lastChange = now
}

// frameCap 返回码率 rate 下按帧大小限的帧率（0 表示不限），取 maxFPS、30、sizeMinFPS 中不超过 rate / 帧大小的最大一档，
// 都不够时为 sizeMinFPS（deep 时为 keepMinFPS）。
// 编码器每帧有最小大小时，帧率越高超得越多；限了之后码率升高，上限按比例升回。没有限时返回 0。
func (r *rateState) frameCap(rate int) int {
	if r.capFrame <= 0 || !r.netLimited {
		return 0
	}
	fps := rate / (r.capFrame * 8)
	for _, t := range []int{maxFPS, 30, sizeMinFPS} {
		if fps >= t {
			return t
		}
	}
	if r.deep {
		return keepMinFPS
	}
	return sizeMinFPS
}

// capExpired 在 sizeResetAfter 没有画面变化帧时清掉 capFrame（画面静止过，之后的内容可能不一样），返回还要等多久再查（0 表示不用）。
func (r *rateState) capExpired(now time.Time) time.Duration {
	if r.capFrame <= 0 {
		return 0
	}
	if wait := sizeResetAfter - now.Sub(r.lastChange); wait > 0 {
		return wait
	}
	r.capFrame, r.over, r.floorEst, r.floorOver, r.deep = 0, 0, 0, 0, false
	return 0
}

// follow 按新的估计 est（0 表示没有）更新 target。limit 是当前档位的码率上限。
func (r *rateState) follow(now time.Time, est, limit int) {
	r.lastEst = est
	if est <= 0 {
		r.target, r.est, r.probing = 0, 0, false
		return
	}
	if r.probing && est > r.est {
		// 只认创新高：估计在低位来回抖动不算在涨，否则一直等不到 probeStuck。
		r.probeRise = now
	}
	// GCC 检测到拥塞（延迟增长或丢包）时把估计降到收到速率的 0.85 倍左右。
	peak := r.est
	dropping := peak > 0 && est < peak*95/100
	if r.probing && !dropping {
		// probing 时与期间的峰值比：估计一点点往下掉（每次不到 5%）也要能认出来，不能一直按上限灌。
		r.est = max(r.est, est)
	} else {
		r.est = est
	}
	t := max(int(float64(est)*rateHeadroom), minBitRate)
	if t >= blindMax {
		r.blindWait = 0
	}
	if r.probing && limit > 0 && t >= limit {
		// 估计已经够档位上限：带宽确实恢复了，回到正常跟随。
		r.target, r.probing = t, false
		return
	}
	if r.target > 0 && r.bitRate > 0 {
		sent := r.sent(now, 0)
		switch {
		case t < r.target && !r.active(now) && t*2 >= sent:
			// 画面静止时码流很小，GCC 可能因为几个延迟抖动就把估计压到实际码率附近。
			// 静止时（见 active）不跟着降，等真正跑起流量、出现拥塞再降。
			// 估计不到实际发送的一半就不是抖动：限速 3 Mbps 时 probing 中发着 2–3.7 Mbps（档位 8 Mbps 的一半以下），
			// 估计一路跌到 68 kbps，这里一直不跟，按上限发了约 1 分钟、丢了约 4.9 万包（2026-12-19 实测）。
			if r.probing {
				// 没有跟着降，峰值也不改：画面动起来之后仍要认得出估计已经跌了。
				r.est = max(peak, est)
			}
			return
		case t < r.target && r.probing && !dropping && !r.probeStuck(now, t, sent):
			// 静止期间的估计偏低（只涨到实际发送的 1.5 倍），刚动起来时还没追上；GCC 降估计才说明带宽不够。
			return
		case t > r.target:
			// 反过来，码流小时 GCC 的估计会一路涨（没有流量就测不出上限）。
			// 和 libwebrtc 一样，上涨不超过实际发送码率的 1.5 倍。画面在动时按编码码率算：
			// 编码器只出码率一半时，按实际发送算永远涨不上去，只能等 probe 一下子放回上限（2026-12-20 实测）。
			base := sent
			if r.moving(now) {
				base = max(sent, r.bitRate)
			}
			t = min(t, max(r.target, base*3/2))
		}
	}
	// 没有估计时用的是档位码率（r.bitRate；Stream 还没打开时是档位上限），第一次估计就低于它也算降，
	// 否则之后静止时 probe 不会把码率放回去。
	if t < r.target || (r.target == 0 && t < cmp.Or(r.bitRate, limit)) {
		if r.probing {
			// 上探失败：下次等久一点。
			r.blindWait = min(max(r.blindWait, probeAfter)*2, blindWaitMax)
		}
		r.dropAt, r.probing = now, false
	}
	r.target = t
}

// probeStuck 报告 probing 中是否该不等估计下跌就跟着降：画面在动，按上限发了 probeStall 估计也没涨，
// 跟随的码率 t 又不到实际发送的一半。GCC 的估计贴在下限时跌不下去，等不到“估计下跌”：3 Mbps 限速下估计停在 68 kbps，
// probing 按 8 Mbps 发了 60 秒，其间估计一次都没变、没有回调，丢了约 3.8 万包、画面一直停着（2026-12-20 实测）。
// 刚动起来时估计偏低但在涨（局域网上从塌下的估计往回爬），不算。
func (r *rateState) probeStuck(now time.Time, t, sent int) bool {
	return now.Sub(r.probeRise) >= probeStall && r.moving(now) && t*2 < sent
}

// pickFPS 按码率 rate 选帧率，f 是不带滞回的规则（frameRate）。降帧率立即生效；升帧率要码率高出门槛 fpsUpMargin
// 并持续 fpsUpAfter，否则保持当前帧率；升上去不到 fpsUpFail 又降回来时，下次要持续 fpsBackoff（见 fpsBackoffMin）。
// 新打开的 Stream（fresh）直接用 f 的结果。
// 返回帧率，以及还要等多久再检查（0 表示不用）。
func (r *rateState) pickFPS(now time.Time, rate int, f func(int) int) (int, time.Duration) {
	if !r.netLimited || (!r.fpsUpAt.IsZero() && now.Sub(r.fpsUpAt) >= fpsUpFail) {
		// 带宽回到档位上限，或升上去的帧率撑住了。
		r.fpsUpAt, r.fpsBackoff = time.Time{}, 0
	}
	want := f(rate)
	if r.fresh || r.fps == 0 || want <= r.fps {
		if want < r.fps && !r.fpsUpAt.IsZero() {
			// 刚升上去就降回来：3 Mbps 限速下估计一过门槛就升到 30 fps，AMD 实发 2.8–4 Mbps，超过链路，1–3 秒后估计塌掉、
			// 降回 15；不退避时约 10 秒来一次，60 秒里约 10 次突发丢包（2026-12-20 实测）。
			r.fpsBackoff = min(max(r.fpsBackoff*2, fpsBackoffMin), fpsBackoffMax)
			r.fpsUpAt = time.Time{}
		}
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
	if wait := max(fpsUpAfter, r.fpsBackoff) - now.Sub(r.fpsUpSince); wait > 0 {
		return r.fps, wait
	}
	r.fpsUpSince, r.fpsUpAt = time.Time{}, now
	return up, 0
}

// probe 处理拥塞过后画面一直静止的情况：没有流量，GCC 测不出带宽已经恢复（估计最多涨到实际发送的 1.5 倍），
// 码率和自动档的分辨率会一直停在低位。上次降码率之后、且连续静止超过 probeAfter，就假定带宽已经恢复，从估计的 2 倍起逐级上探；
// 只看最近一个统计窗口不够：卡顿时会有一两秒几乎发不出东西，这时上探只会把链路灌满（2026-12-20 实测）。
// 带宽其实不够时，一动起来 GCC 就会降估计，再跟着降（自动档来回切换时，升回的等待时间会加倍）。
// 返回还要等多久再检查，0 表示不用再查。probing 期间一直每 probeRecheck 查一次：估计不变时没有回调，
// 估计贴在下限时要靠这次检查让 follow 放弃 probing（见 probeStuck）。
func (r *rateState) probe(now time.Time) time.Duration {
	if r.probing {
		// 画面在动、编码器按目标在发、估计比上一步涨了（GCC 认为还有余量）：翻倍。估计不涨时不翻，
		// 免得 GCC 还没来得及反应就从 3 Mbps 翻到 6 Mbps；卡住时由 probeStuck 退出。
		switch {
		case !r.moving(now):
			// 静止时的估计变化不算：只看动起来之后估计涨没涨。
			r.probeStepEst = r.lastEst
		case r.target < MaxBitRate && now.Sub(r.probeStepAt) >= probeStep &&
			r.sent(now, 0)*2 >= min(r.target, max(r.bitRate, 1)) && r.lastEst > r.probeStepEst:
			r.target, r.probeStepAt, r.probeStepEst = min(r.target*2, MaxBitRate), now, r.lastEst
			return min(probeRecheck, probeStep)
		}
		r.blindProbe(now)
		return min(probeRecheck, probeStep)
	}
	if r.target <= 0 || r.bitRate <= 0 || r.dropAt.IsZero() || r.target >= MaxBitRate {
		return 0
	}
	if r.active(now) {
		// 还在发送：画面在动时估计会继续回调；但静止补清的流量停下之后不会再有回调，所以到时再查一次。
		// 发得比码率少得多（画面变化不大，或编码器用不满码率）时估计涨不动，也要上探。
		if r.sent(now, 0)*4 < r.bitRate*3 && now.Sub(r.dropAt) >= probeAfter {
			r.blindProbe(now)
		}
		return probeRecheck
	}
	quiet := r.dropAt
	if r.activeAt.After(quiet) {
		quiet = r.activeAt
	}
	if wait := probeAfter - now.Sub(quiet); wait > 0 {
		return wait
	}
	// 从当前估计的 2 倍起步，画面动起来后逐级翻倍（见上）：GCC 在静止时保持着动之前量到的估计（app-limited，见
	// host/third_party/README.md），直接放回档位上限会在弱网上一动就灌满链路（3 Mbps 限速下每次头 8 秒丢 2500–5700 包，
	// 2026-12-20 实测）。还没有估计时照旧放回上限。
	start := MaxBitRate
	if r.lastEst > 0 {
		// 静止时估计降了而码率没跟着降（见 follow），2 倍可能还不到当前的 target：上探不能反而调低。
		start = min(max(2*r.lastEst, r.target, minBitRate), MaxBitRate)
	}
	r.startProbe(now, start)
	return min(probeRecheck, probeStep)
}

// startProbe 进入 probing，码率定为 target。估计的峰值从现在算起。
func (r *rateState) startProbe(now time.Time, target int) {
	r.target, r.probing, r.probeRise, r.est = target, true, now, r.lastEst
	r.probeStepAt, r.probeStepEst = now, r.lastEst
}

// blindProbe 在流量不够、GCC 测不出余量时（发送不到估计的一半就保持不变，见 host/third_party/README.md）把码率翻一倍，
// 每 blindWait 一次，最多到 blindMax。不这样做的话，1 Mbps 的拥塞过后画面只是静止、打字或轻度变化，
// 或编码器只用到码率的一半，码率和分辨率就一直停在低位（见 TestLoopRecovers）。
// 画面本来就用不满码率，多出来的只在动起来时才会发出去；那时带宽不够的话 GCC 会降估计，blindWait 加倍。
func (r *rateState) blindProbe(now time.Time) {
	if r.target >= blindMax || now.Sub(r.probeStepAt) < max(r.blindWait, probeAfter) {
		return
	}
	r.startProbe(now, min(r.target*2, blindMax))
}
