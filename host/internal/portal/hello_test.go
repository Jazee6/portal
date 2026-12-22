package portal

import (
	"testing"
	"time"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// 连上之后一直不发有效 Hello 的连接到时被踢掉，已进入的 Controller 不受影响。
func TestHelloTimeout(t *testing.T) {
	h := start(t, func(c *Config) { c.HelloTimeout = 300 * time.Millisecond })
	ok := h.hub.connect()
	ok.enter(h.link(), "alice")
	idle := h.hub.connect()
	garbage := h.hub.connect()
	garbage.send(portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO, []byte("not a hello"))
	for _, c := range []*sim{idle, garbage} {
		if r := c.mustNext().GetDisconnected().GetReason(); r != portalv1.DisconnectReason_DISCONNECT_REASON_KICKED {
			t.Fatalf("reason = %v", r)
		}
	}
	time.Sleep(400 * time.Millisecond)
	if n := h.hub.countFrames(func(f *portalv1.HostFrame) bool { return f.GetKick() != nil }); n != 2 {
		t.Fatalf("踢出 %d 次，应为 2 次", n)
	}
	if h.hub.get(ok.id) == nil {
		t.Fatal("已进入的 Controller 被踢掉了")
	}
}
