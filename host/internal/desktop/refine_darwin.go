//go:build darwin

package desktop

import "time"

// arm 按下一次补清的时间重新安排 wake（wake 到时发现还不该补时调用）。
func (r *refiner) arm(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armLocked(now)
}
