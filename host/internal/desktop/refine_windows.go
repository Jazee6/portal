//go:build windows

package desktop

import "time"

// Windows 的采集循环按 due 轮询（AcquireNextFrame 不能被编码输出唤醒），另外用到下面两个方法。

// awaiting 报告是否在等最近一帧补清帧的输出。
func (r *refiner) awaiting() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active && r.waiting
}

// inAux 报告下一帧补清是不是色度辅助帧。
func (r *refiner) inAux() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active && r.aux
}

// delay 把下一次补清推迟到 t（如编码器还没取走上一帧）。
func (r *refiner) delay(now, t time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at = t
	r.armLocked(now)
}
