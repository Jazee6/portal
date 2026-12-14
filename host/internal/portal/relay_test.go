package portal

import (
	"strings"
	"testing"
	"time"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
)

// onLoop 在 Portal 的 goroutine 上执行 f 并等它完成。
func (h *host) onLoop(f func()) {
	h.t.Helper()
	done := make(chan struct{})
	h.p.post(func() {
		f()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		h.t.Fatal("Portal 没有执行")
	}
}

func iceUfrag(sdp string) string {
	for _, l := range strings.Split(sdp, "\r\n") {
		if u, ok := strings.CutPrefix(l, "a=ice-ufrag:"); ok {
			return u
		}
	}
	return ""
}

// 经中继连上后到时做 ICE restart，用完 upgradeAfter 就不再试；换成直连时取消。
func TestRelayUpgrade(t *testing.T) {
	defer func(d []time.Duration) { upgradeAfter = d }(upgradeAfter)
	upgradeAfter = []time.Duration{50 * time.Millisecond}
	h := start(t, nil)
	s := h.connected("Alice")
	first := iceUfrag(s.pc.RemoteDescription().SDP)

	// 本地回环只能直连：假装这个连接走的是中继。
	h.onLoop(func() {
		c := h.p.controllers[s.id]
		c.route = rtc.RouteTURN
		h.p.scheduleUpgrade(c)
	})
	var offer *portalv1.SessionDescription
	deadline := time.After(5 * time.Second)
	for offer == nil {
		select {
		case f := <-s.inbox:
			if f.GetEnvelope() == nil {
				continue
			}
			if d := s.decrypt(f).GetDescription(); d != nil {
				offer = d
			}
		case <-deadline:
			t.Fatal("没有发出 ICE restart 的 offer")
		}
	}
	if offer.GetType() != portalv1.SdpType_SDP_TYPE_OFFER || iceUfrag(offer.GetSdp()) == first {
		t.Fatalf("不是 ICE restart 的 offer（ufrag %q → %q）", first, iceUfrag(offer.GetSdp()))
	}
	h.onLoop(func() {
		c := h.p.controllers[s.id]
		if c.upgrades != 1 {
			t.Errorf("upgrades = %d", c.upgrades)
		}
		// 次数用完：不再安排。
		h.p.scheduleUpgrade(c)
		if c.upgrade != nil {
			t.Error("用完次数后不应再安排 restart")
		}
		// 换成直连：取消已安排的。
		c.upgrades = 0
		h.p.scheduleUpgrade(c)
		c.route = rtc.RouteDirect
		h.p.scheduleUpgrade(c)
		if c.upgrade != nil {
			t.Error("直连后应取消")
		}
	})
}

// 信令断着时不做 ICE restart（新的 offer 送不到，只会打断正在用的中继），不计次数，恢复后再做。
func TestRelayUpgradeWaitsForSignaling(t *testing.T) {
	defer func(d []time.Duration) { upgradeAfter = d }(upgradeAfter)
	upgradeAfter = []time.Duration{50 * time.Millisecond}
	h := start(t, nil)
	s := h.connected("Alice")
	h.onLoop(func() {
		c := h.p.controllers[s.id]
		c.route = rtc.RouteTURN
		c.wsOnline = false
		h.p.scheduleUpgrade(c)
	})
	time.Sleep(300 * time.Millisecond)
	h.onLoop(func() {
		c := h.p.controllers[s.id]
		if c.upgrades != 0 {
			t.Errorf("信令离线时做了 restart（upgrades = %d）", c.upgrades)
		}
		if c.upgrade == nil {
			t.Error("应继续安排下一次")
		}
		c.wsOnline = true
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		done := false
		h.onLoop(func() { done = h.p.controllers[s.id].upgrades == 1 })
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("信令恢复后没有做 restart")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
