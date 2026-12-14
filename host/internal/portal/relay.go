package portal

import (
	"time"

	"portal.vuiki.com/host/internal/rtc"
)

// upgradeAfter：连接经 TURN 中继连上后，过这么久做一次 ICE restart，试着换成直连（如 Windows 防火墙刚放行）。
// 每次 restart 之后又落到中继时用下一项，用完就不再试：Pion 的 restart 会先清掉选中的候选对，
// 失败时画面停约 2–3 秒，纯中继的网络下不能一直试。
var upgradeAfter = []time.Duration{15 * time.Second, 45 * time.Second}

// scheduleUpgrade 在连接状态变化后调用：经中继连上时安排下一次 restart，否则取消。在 Portal 的 goroutine 上调用。
func (p *Portal) scheduleUpgrade(c *controller) {
	if c.state != rtc.Connected || c.route != rtc.RouteTURN {
		if c.upgrade != nil {
			c.upgrade.Stop()
			c.upgrade = nil
		}
		return
	}
	if c.upgrade != nil || c.upgrades >= len(upgradeAfter) {
		return
	}
	peer := c.peer
	var t *time.Timer
	t = time.AfterFunc(upgradeAfter[c.upgrades], func() {
		p.post(func() {
			if p.controllers[c.id] != c || c.upgrade != t {
				return
			}
			c.upgrade = nil
			if c.peer != peer || c.state != rtc.Connected || c.route != rtc.RouteTURN {
				return
			}
			if !p.online || !c.wsOnline {
				// 新的 offer 要经 Beacon 送达：信令断着时 restart 只会打断正在用的中继，等下一轮再试（不计次数）。
				p.scheduleUpgrade(c)
				return
			}
			c.upgrades++
			if err := peer.RestartICE(); err != nil {
				p.publish(&Notice{Kind: NoticeError, Err: err, Controller: c.view()})
			}
		})
	})
	c.upgrade = t
}
