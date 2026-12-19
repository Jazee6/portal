package desktop

import (
	"os"
	"sync"
	"time"
)

// 静止补清：画面停下后，把最近一帧按正常的码率控制再编码若干次（P 帧，只补残差），直到画面接近原图；画面一变化就停。
// 不改编码器的 QP 上限：2026-12-12 在 M4 Mac 上用合成画面实测（refine_darwin_test.go），VideoToolbox 中途把
// MaxAllowedFrameQP 降到 20 时单帧可达 250–500 KB，随后为了守住码率丢掉画面变化的帧；只重新编码、每帧之间留出按码率排空的时间，
// 8 Mbps 下约 1 秒内从 29 dB 补到 44 dB，之后的变化帧不丢。libwebrtc 屏幕共享在静止时也是重复最后一帧直到质量收敛。

var (
	// refineAfter 是画面静止多久后开始补清。
	refineAfter = 200 * time.Millisecond
	// refineWait 是等补清帧输出的最长时间：编码器丢掉的帧可能没有输出。
	refineWait = 100 * time.Millisecond
	// refineBackoff 是补清帧被编码器丢掉（码率预算还没恢复）后，到下一次尝试的间隔。
	refineBackoff = 100 * time.Millisecond
	// refineMaxDrain 是排空时间最多比现在晚多少（见 output）。
	refineMaxDrain = 2 * time.Second
	// refineOff 关闭静止补清（PORTAL_REFINE=0，对比用）。
	refineOff = os.Getenv("PORTAL_REFINE") == "0"
)

const (
	// refineMin 是判断收敛前至少补的帧数：编码器刚开始补时输出也小（码率控制还在攒预算）。
	refineMin = 6
	// refineMax 是一次静止最多尝试的次数（含被编码器丢掉的）。
	refineMax = 40
	// 连续 refineSettled 帧都小于每帧预算的 1/refineSmall 时，认为已经补不动了。
	refineSmall   = 4
	refineSettled = 3
)

// refiner 是一路采集的静止补清调度：平台实现在画面变化（或关键帧）编码时调用 changed，在 due 到时重新编码最近一帧并调用 refined，
// 每个编码输出都调用 output。各方法可在任意 goroutine 上调用。
type refiner struct {
	label string
	// wake 在下一次补清到时调用（在新的 goroutine 上）；为 nil 时由调用方自己按 due 轮询。
	wake func()
	// off：不补清（PORTAL_REFINE=0，或低延迟的一帧缓冲，见 newRefiner）。
	off bool

	mu           sync.Mutex
	bitRate, fps int
	// active：有一次静止要补；n 是已补的帧数，small 是连续的小帧数。
	active   bool
	n, small int
	// at 是下一帧最早的时间；waiting：最近的补清帧还没有输出，sentAt 是提交它的时间。
	at      time.Time
	waiting bool
	sentAt  time.Time
	// drain 是已输出的帧按当前码率发完的时间。
	drain time.Time
	// 记录用：这次补清开始的时间与补清帧的总字节数。
	began time.Time
	bytes int
	timer *time.Timer
	// 4:4:4 色度辅助（见 auxstream.go）：auxOn 时主码流补完后进入辅助阶段（aux），把色度辅助帧按同样的规则补若干次。
	// auxKey：辅助阶段的下一帧要求关键帧（每次静止都从关键帧开始，网页不用为辅助码流请求关键帧）。
	// mainDone：这次静止的主码流已经补完，之后再打开辅助时直接进入辅助阶段。
	auxOn, aux, auxKey, mainDone bool
}

// newRefiner 创建一路采集的补清调度。lowDelay（编码缓冲约一帧）时不补清：补清帧的大小不受码率控制的缓冲约束
// （2026-12-12 实测 VideoToolbox 的 DataRateLimits 设置成功但限不住，8 Mbps 下补清帧 100–160 KB、2 Mbps 下 215 KB；
// 补清期间临时调低 AverageBitRate 也压不住峰值，只是补得更少），画面变化时变化帧要排在一个补清帧后面，与低延迟冲突。
func newRefiner(label string, bitRate, fps int, lowDelay bool, wake func()) *refiner {
	return &refiner{label: label, bitRate: bitRate, fps: max(fps, 1), wake: wake, off: refineOff || lowDelay}
}

// setRate 更新当前码率与帧率（用于排空时间、每帧预算与补清间隔）。
func (r *refiner) setRate(bitRate, fps int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bitRate, r.fps = bitRate, max(fps, 1)
}

// changed 在按正常方式编码一帧（画面变化或关键帧请求）时调用：之前的补清作废，静止 refineAfter 后重新开始。
func (r *refiner) changed(now time.Time) {
	if r.off {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active, r.n, r.small, r.waiting, r.bytes = true, 0, 0, false, 0
	r.aux, r.mainDone = false, false
	r.at = now.Add(refineAfter)
	r.armLocked(now)
}

// setAux 打开或关闭色度辅助阶段。打开时这次静止的主码流已经补完，就马上开始补辅助帧；关闭时正在补的辅助阶段停下。
func (r *refiner) setAux(now time.Time, on bool) {
	if r.off {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if on == r.auxOn {
		return
	}
	r.auxOn = on
	switch {
	case !on && r.aux && r.active:
		r.stop(now, "aux off")
	case on && !r.active && r.mainDone:
		r.beginAux(now)
	}
	r.armLocked(now)
}

// beginAux 开始辅助阶段：第一帧是关键帧，仍要等已输出的帧按码率发完。
func (r *refiner) beginAux(now time.Time) {
	r.active, r.aux, r.auxKey = true, true, true
	r.n, r.small, r.waiting, r.bytes = 0, 0, false, 0
	r.at = now
}

// refined 在提交补清帧之前调用（编码器可能在提交的调用里就同步输出）；提交失败时调用 retry。
// aux 为真时这一帧是色度辅助帧，key 为真时要编成关键帧。
func (r *refiner) refined(now time.Time) (aux, key bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active {
		return false, false
	}
	aux, key = r.aux, r.aux && r.auxKey
	r.auxKey = false
	if r.n == 0 {
		r.began = now
	}
	r.n++
	r.waiting, r.sentAt = true, now
	r.at = now.Add(time.Second / time.Duration(r.fps))
	r.armLocked(now)
	return aux, key
}

// retry 撤回刚记下的补清帧（没能提交），到 t 再试。
func (r *refiner) retry(now, t time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active || !r.waiting {
		return
	}
	r.n--
	r.waiting = false
	if r.aux && r.n == 0 {
		r.auxKey = true
	}
	r.at = t
	r.armLocked(now)
}

// output 记下编码器输出的 n 字节（n 为 0 表示编码器丢掉了这一帧），返回这是不是补清帧的输出。
func (r *refiner) output(now time.Time, n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bitRate > 0 {
		// 封顶：画面持续变化、编码器长期超出码率时欠债会越积越多，静止后补清与辅助码流要等上几十秒。
		// 真正发不出去的部分由发送端的排队与拥塞控制处理，这里只需要不在刚发完大帧时立刻补清。
		d := later(r.drain, now).Add(time.Duration(int64(n) * 8 * int64(time.Second) / int64(r.bitRate)))
		if limit := now.Add(refineMaxDrain); d.After(limit) {
			d = limit
		}
		r.drain = d
	}
	if !r.active || !r.waiting {
		return false
	}
	// 静止时没有别的帧在编码，这就是补清帧的输出。
	r.waiting = false
	r.bytes += n
	if rateLog != nil {
		rateLog.Printf("refine display=%s aux=%v frame=%d bytes=%d after=%v", r.label, r.aux, r.n, n, now.Sub(r.sentAt).Round(time.Millisecond))
	}
	r.count(now, n)
	r.armLocked(now)
	return true
}

// count 记入一帧补清输出（n 为 0 表示被编码器丢掉），补够了就停下。
func (r *refiner) count(now time.Time, n int) {
	switch {
	case n == 0:
		// 编码器在还之前大帧的码率预算：过一会儿再试，不算补不动。
		r.at = later(r.at, now.Add(refineBackoff))
	case n*8*refineSmall < r.bitRate/r.fps:
		r.small++
	default:
		r.small = 0
	}
	switch {
	case r.n >= refineMin && r.small >= refineSettled:
		r.stop(now, "settled")
	case r.n >= refineMax:
		r.stop(now, "max")
	}
}

// stop 结束这一阶段。主码流补完后如果打开了色度辅助，接着进入辅助阶段。
func (r *refiner) stop(now time.Time, reason string) {
	r.active = false
	if rateLog != nil {
		rateLog.Printf("refine display=%s aux=%v frames=%d bytes=%d took=%v reason=%s", r.label, r.aux, r.n, r.bytes, now.Sub(r.began).Round(time.Millisecond), reason)
	}
	if r.aux {
		r.aux = false
		return
	}
	r.mainDone = true
	if r.auxOn {
		r.beginAux(now)
	}
}

// due 返回下一帧补清的时间；ok 为假表示不需要补清。返回的时间不早于 now 时还要等。
func (r *refiner) due(now time.Time) (t time.Time, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dueLocked(now)
}

func (r *refiner) dueLocked(now time.Time) (time.Time, bool) {
	if !r.active {
		return time.Time{}, false
	}
	if r.waiting {
		if now.Sub(r.sentAt) < refineWait {
			return r.sentAt.Add(refineWait), true
		}
		// 等不到输出：当作被编码器丢掉了。
		r.waiting = false
		r.count(now, 0)
		if !r.active {
			return time.Time{}, false
		}
	}
	return later(r.at, r.drain), true
}

// armLocked 按下一次补清的时间安排 wake。
func (r *refiner) armLocked(now time.Time) {
	if r.wake == nil {
		return
	}
	t, ok := r.dueLocked(now)
	if !ok {
		if r.timer != nil {
			r.timer.Stop()
		}
		return
	}
	d := max(t.Sub(now), 0)
	if r.timer == nil {
		r.timer = time.AfterFunc(d, r.wake)
		return
	}
	r.timer.Reset(d)
}

// close 停止 wake。
func (r *refiner) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = false
	if r.timer != nil {
		r.timer.Stop()
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
