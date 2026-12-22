package portal

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/beacon"
	"portal.vuiki.com/host/internal/crypto"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
)

const testPortalID = "0123456789"

type host struct {
	t   *testing.T
	p   *Portal
	hub *hub

	mu      sync.Mutex
	view    View
	notices []Notice
	done    chan error

	stopOnce sync.Once
	cancel   context.CancelFunc
	runErr   error
}

// stop 关闭 Portal 并返回 Run 的结果。可重复调用。
func (h *host) stop() error {
	h.stopOnce.Do(func() {
		h.cancel()
		h.runErr = <-h.done
	})
	return h.runErr
}

func start(t *testing.T, mod func(*Config)) *host {
	t.Helper()
	h := &host{t: t, hub: newHub(t), done: make(chan error, 1)}
	cfg := Config{
		Beacon:       h.hub,
		PortalID:     testPortalID,
		Link:         func(id, f string) string { return "https://beacon.test/p/" + id + "#" + f },
		HostVersion:  "test",
		Capabilities: []portalv1.Capability{portalv1.Capability_CAPABILITY_FILES},
		JoinCode:     true,
	}
	if mod != nil {
		mod(&cfg)
	}
	h.p = New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- h.p.Run(ctx) }()
	go func() {
		for u := range h.p.Updates() {
			h.mu.Lock()
			h.view = u.View
			if u.Notice != nil {
				h.notices = append(h.notices, *u.Notice)
			}
			h.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		if err := h.stop(); err == nil {
			t.Error("Run 结束时应返回原因")
		}
	})
	h.hub.events <- beacon.Online{}
	h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_ControllerRoster{ControllerRoster: &portalv1.ControllerRoster{}}}
	return h
}

// wait 轮询直到 cond 对当前 View 成立。
func (h *host) wait(what string, cond func(View) bool) View {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		v := h.view
		h.mu.Unlock()
		if cond(v) {
			return v
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("等待超时：%s", what)
	return View{}
}

func (h *host) link() string {
	return h.wait("链接", func(v View) bool { return v.Link != "" }).Link
}

func (h *host) joinCode() (string, string) {
	code := h.wait("Join Code", func(v View) bool { return v.Join == JoinActive }).JoinCode
	for i := range code {
		if code[i] == '-' {
			return code[:i], code[i+1:]
		}
	}
	h.t.Fatalf("Join Code 格式错误：%s", code)
	return "", ""
}

func (h *host) hasNotice(kind NoticeKind) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range h.notices {
		if n.Kind == kind {
			return true
		}
	}
	return false
}

func TestLinkEntryAndWebRTC(t *testing.T) {
	h := start(t, nil)
	c := h.hub.connect()
	adm := c.enter(h.link(), "Alice\x1b[31m")
	if adm.GetAccessLevel() != portalv1.AccessLevel_ACCESS_LEVEL_FULL || len(adm.GetResumeToken()) != 32 || adm.GetResumed() {
		t.Fatalf("Admitted: %v", adm)
	}
	if h.hub.countFrames(func(f *portalv1.HostFrame) bool { return f.GetAdmit().GetControllerId() == c.id }) != 1 {
		t.Fatal("Beacon 没有收到 Admit")
	}
	v := h.wait("列表出现 Alice", func(v View) bool { return len(v.Controllers) == 1 })
	if got := v.Controllers[0]; got.Name != "Alice[31m" || got.Country != "JP" {
		t.Fatalf("Controller: %+v（显示名应去掉控制字符）", got)
	}

	c.connectRTC()
	h.wait("P2P 已连接", func(v View) bool { return len(v.Controllers) == 1 && v.Controllers[0].Connected })

	// Shell 未开放：control 请求返回 CAPABILITY_DISABLED。
	r := c.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ListShellSessions{ListShellSessions: &portalv1.ListShellSessions{}}})
	if r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_CAPABILITY_DISABLED {
		t.Fatalf("control 响应：%v", r)
	}

	// 已建立 P2P 的 Controller 与 Beacon 断开后仍保留。
	h.hub.leave(c.id)
	time.Sleep(200 * time.Millisecond)
	if v := h.wait("", func(View) bool { return true }); len(v.Controllers) != 1 {
		t.Fatal("P2P 已建立的 Controller 不应因 Beacon 断开而移除")
	}
	// PeerConnection 关闭后移除。
	_ = c.pc.Close()
	h.wait("PeerConnection 关闭后移除", func(v View) bool { return len(v.Controllers) == 0 })
}

func TestHelloWithoutKeyIsDropped(t *testing.T) {
	h := start(t, nil)
	h.link()
	c := h.hub.connect()
	c.sendHello(crypto.NewPortalKey(), "Mallory", nil)
	c.expectSilence()

	// 篡改过的 Hello 也一样。
	c2 := h.hub.connect()
	c2.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_Envelope{Envelope: &portalv1.Envelope{
		From: c2.id, To: "host", Kind: portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO, Payload: bytes.Repeat([]byte{1}, 64),
	}}}
	c2.expectSilence()
}

func TestHelloReplayIsIgnored(t *testing.T) {
	h := start(t, nil)
	key := linkKey(t, h.link())
	a := h.hub.connect()
	a.sendHello(key, "Alice", nil)
	env := a.mustNext().GetEnvelope()
	if env.GetKind() != portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO {
		t.Fatalf("期望 HelloReply：%v", env)
	}
	// Beacon 把截获的 Hello 原样以另一个 controllerId 投递：AAD 不同，解不开。
	m := h.hub.connect()
	m.send(portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO, lastHelloPayload(t, h.hub, a.id))
	m.expectSilence()
	// 持有 portalKey 的一方重放同一临时公钥：同一公钥只接受一次。
	hello, _ := proto.Marshal(&portalv1.Hello{Protocol: &portalv1.ProtocolVersion{Major: 1}, DisplayName: "Alice", PublicKey: pubOf(t, a.helloPriv)})
	kind := portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO
	r := h.hub.connect()
	r.send(kind, crypto.Seal(crypto.HelloKey(key), hello, crypto.AAD(kind, r.id, crypto.HostID)))
	r.expectSilence()
}

func TestProtocolIncompatible(t *testing.T) {
	h := start(t, nil)
	key := linkKey(t, h.link())
	c := h.hub.connect()
	priv := crypto.NewEphemeral()
	b, _ := proto.Marshal(&portalv1.Hello{Protocol: &portalv1.ProtocolVersion{Major: 2}, PublicKey: priv.PublicKey().Bytes()})
	kind := portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO
	c.send(kind, crypto.Seal(crypto.HelloKey(key), b, crypto.AAD(kind, c.id, crypto.HostID)))
	env := c.mustNext().GetEnvelope()
	pt, err := crypto.Open(crypto.HelloKey(key), env.GetPayload(), crypto.AAD(kind, crypto.HostID, c.id))
	if err != nil {
		t.Fatal(err)
	}
	r := &portalv1.HelloReply{}
	_ = proto.Unmarshal(pt, r)
	if r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_PROTOCOL_INCOMPATIBLE || r.GetReject().GetProtocol().GetMajor() != 1 {
		t.Fatalf("HelloReply: %v", r)
	}
}

func TestRotationAndResume(t *testing.T) {
	h := start(t, nil)
	oldLink := h.link()
	a := h.hub.connect()
	adm := a.enter(oldLink, "Alice")

	h.p.Rotate()
	newLink := h.wait("新链接", func(v View) bool { return v.Link != oldLink }).Link

	// 旧链接不能再进入。
	b := h.hub.connect()
	if r := b.hello(linkKey(t, oldLink), "Bob", nil); r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_LINK_ROTATED {
		t.Fatalf("旧链接：%v", r)
	}
	// 新链接可以。
	h.hub.connect().enter(newLink, "Carol")

	// Alice 刷新页面：旧 portalKey + resumeToken 续连，取代原来的条目。
	a2 := h.hub.connect()
	if r := a2.hello(linkKey(t, oldLink), "Alice", adm.GetResumeToken()); r.GetAck() == nil {
		t.Fatalf("续连：%v", r)
	}
	re := a2.admitted()
	if !re.GetResumed() || !bytes.Equal(re.GetResumeToken(), adm.GetResumeToken()) {
		t.Fatalf("续连 Admitted：%v", re)
	}
	v := h.wait("续连后仍是两人", func(v View) bool {
		return len(v.Controllers) == 2 && v.Controllers[0].Name == "Carol" && v.Controllers[1].ID == a2.id
	})
	_ = v

	// 无效 resumeToken。
	if r := h.hub.connect().hello(linkKey(t, newLink), "Eve", bytes.Repeat([]byte{9}, 32)); r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_RESUME_INVALID {
		t.Fatalf("无效 resumeToken：%v", r)
	}
}

func TestKickRevokesResume(t *testing.T) {
	h := start(t, nil)
	link := h.link()
	a := h.hub.connect()
	adm := a.enter(link, "Alice")
	h.p.Kick(a.id)
	if a.signal().GetKicked() == nil {
		t.Fatal("应收到 Kicked")
	}
	if a.mustNext().GetDisconnected().GetReason() != portalv1.DisconnectReason_DISCONNECT_REASON_KICKED {
		t.Fatal("Beacon 应断开被踢的 Controller")
	}
	h.wait("列表清空", func(v View) bool { return len(v.Controllers) == 0 })
	if r := h.hub.connect().hello(linkKey(t, link), "Alice", adm.GetResumeToken()); r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_RESUME_INVALID {
		t.Fatalf("被踢后续连：%v", r)
	}
}

func TestKickAll(t *testing.T) {
	h := start(t, nil)
	link := h.link()
	for _, n := range []string{"A", "B", "C"} {
		h.hub.connect().enter(link, n)
	}
	h.wait("三人", func(v View) bool { return len(v.Controllers) == 3 })
	h.p.KickAll()
	h.wait("清空", func(v View) bool { return len(v.Controllers) == 0 })
}

// 已断开、还在续连窗口里的 Controller 不在列表中：KickAll 之后也不能再续连，Driver 的保留期一并作废。
func TestKickAllRevokesOfflineResume(t *testing.T) {
	h := start(t, nil)
	link := h.link()
	a := h.hub.connect()
	adm := a.enter(link, "Alice")
	h.hub.connect().enter(link, "Bob")
	h.wait("两人", func(v View) bool { return len(v.Controllers) == 2 })
	h.hub.leave(a.id)
	h.wait("Alice 断开", func(v View) bool { return len(v.Controllers) == 1 })
	h.p.KickAll()
	h.wait("清空", func(v View) bool { return len(v.Controllers) == 0 })
	if r := h.hub.connect().hello(linkKey(t, link), "Alice", adm.GetResumeToken()); r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_RESUME_INVALID {
		t.Fatalf("KickAll 后续连：%v", r)
	}
}

func TestResumeTokenExpires(t *testing.T) {
	h := start(t, func(c *Config) { c.ResumeGrace = time.Second })
	link := h.link()
	a := h.hub.connect()
	adm := a.enter(link, "Alice")
	h.hub.leave(a.id)
	h.wait("断开", func(v View) bool { return len(v.Controllers) == 0 })
	// 窗口内可以续连；再次断开后重新计时，超时作废。
	a2 := h.hub.connect()
	if r := a2.hello(linkKey(t, link), "Alice", adm.GetResumeToken()); r.GetAck() == nil {
		t.Fatalf("窗口内续连：%v", r)
	}
	a2.admitted()
	time.Sleep(1500 * time.Millisecond)
	h.hub.leave(a2.id)
	h.wait("再次断开", func(v View) bool { return len(v.Controllers) == 0 })
	time.Sleep(2 * time.Second)
	if r := h.hub.connect().hello(linkKey(t, link), "Alice", adm.GetResumeToken()); r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_RESUME_INVALID {
		t.Fatalf("过期后续连：%v", r)
	}
}

func TestOneTime(t *testing.T) {
	h := start(t, func(c *Config) { c.OneTime = true })
	link := h.link()
	h.hub.connect().enter(link, "Alice")
	h.wait("自动 Rotation", func(v View) bool { return v.Link != link })
	if r := h.hub.connect().hello(linkKey(t, link), "Bob", nil); r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_LINK_ROTATED {
		t.Fatalf("同一链接第二人：%v", r)
	}
}

func TestApproval(t *testing.T) {
	h := start(t, func(c *Config) { c.Approve = true })
	link := h.link()
	c := h.hub.connect()
	if r := c.hello(linkKey(t, link), "Alice", nil); r.GetAck() == nil {
		t.Fatal(r)
	}
	if c.signal().GetApprovalPending().GetTimeoutSeconds() != 60 {
		t.Fatal("应先收到 ApprovalPending")
	}
	v := h.wait("Approval 弹出", func(v View) bool { return len(v.Approvals) == 1 })
	if v.Approvals[0].VerificationCode != c.session.VerificationCode {
		t.Fatalf("Verification Code 不一致：%s vs %s", v.Approvals[0].VerificationCode, c.session.VerificationCode)
	}
	// 接纳之前 Beacon 不会收到 Admit（Controller 拿不到 ICE）。
	if h.hub.countFrames(func(f *portalv1.HostFrame) bool { return f.GetAdmit() != nil }) != 0 {
		t.Fatal("Approval 之前不应 Admit")
	}
	h.p.Decide(c.id, portalv1.AccessLevel_ACCESS_LEVEL_FULL)
	if c.admitted().GetAccessLevel() != portalv1.AccessLevel_ACCESS_LEVEL_FULL {
		t.Fatal("Access Level 应为 Full")
	}

	d := h.hub.connect()
	d.hello(linkKey(t, link), "Mallory", nil)
	d.signal()
	h.wait("第二个 Approval", func(v View) bool { return len(v.Approvals) == 1 })
	h.p.Decide(d.id, portalv1.AccessLevel_ACCESS_LEVEL_UNSPECIFIED)
	if d.signal().GetRejected().GetCode() != portalv1.ErrorCode_ERROR_CODE_APPROVAL_DENIED {
		t.Fatal("应收到 APPROVAL_DENIED")
	}
}

func TestApprovalTimeout(t *testing.T) {
	h := start(t, func(c *Config) { c.Approve = true; c.ApprovalTimeout = 200 * time.Millisecond })
	c := h.hub.connect()
	c.hello(linkKey(t, h.link()), "Alice", nil)
	c.signal()
	if c.signal().GetRejected().GetCode() != portalv1.ErrorCode_ERROR_CODE_APPROVAL_TIMEOUT {
		t.Fatal("应超时拒绝")
	}
	h.wait("Approval 清空", func(v View) bool { return len(v.Approvals) == 0 })
	if !h.hasNotice(NoticeApprovalTimeout) {
		t.Fatal("应有超时通知")
	}
}

func TestTamperedSignalIsIgnored(t *testing.T) {
	h := start(t, nil)
	c := h.hub.connect()
	c.enter(h.link(), "Alice")
	// 用错误的密钥加密的 answer 被丢弃，不影响后续。
	good := c.session
	c.session = &crypto.Session{C2H: crypto.NewPortalKey(), H2C: good.H2C}
	c.sendSignal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Description{Description: &portalv1.SessionDescription{
		Type: portalv1.SdpType_SDP_TYPE_ANSWER, Sdp: "garbage",
	}}})
	c.session = good
	c.connectRTC()
}

func TestNotAdmittedGetsNoOffer(t *testing.T) {
	h := start(t, func(c *Config) { c.Approve = true })
	c := h.hub.connect()
	c.hello(linkKey(t, h.link()), "Alice", nil)
	c.signal() // ApprovalPending
	// 未接纳：没有 offer、没有 ICE 候选。
	c.expectSilence()
}

func TestJoinCode(t *testing.T) {
	h := start(t, nil)
	nameplate, password := h.joinCode()
	c := h.hub.connect()
	key, failed := c.join(testPortalID, nameplate, password)
	if failed != nil || key == nil {
		t.Fatalf("Join：%v", failed)
	}
	if !bytes.Equal(key, linkKey(t, h.link())) {
		t.Fatal("JoinGrant 中应为当前 portalKey")
	}
	// 码已作废，终端换了新码。
	h.wait("换新码", func(v View) bool { return v.Join == JoinActive && v.JoinCode != nameplate+"-"+password })
	if r := c.hello(key, "Alice", nil); r.GetAck() == nil {
		t.Fatal(r)
	}
	c.admitted()

	// 同一个码不能再用。
	d := h.hub.connect()
	if _, failed := d.join(testPortalID, nameplate, password); failed.GetCode() != portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_INVALID {
		t.Fatalf("重复使用：%v", failed)
	}
}

func TestJoinCodeResolvedBeforeRequest(t *testing.T) {
	h := start(t, nil)
	nameplate, password := h.joinCode()
	// Beacon 先通知编号被解析，再转发 JoinRequest。
	h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_NameplateResolved{NameplateResolved: &portalv1.NameplateResolved{Nameplate: nameplate}}}
	h.wait("换新码", func(v View) bool { return v.Join == JoinActive && v.JoinCode != nameplate+"-"+password })
	key, failed := h.hub.connect().join(testPortalID, nameplate, password)
	if failed != nil || key == nil {
		t.Fatalf("Join：%v", failed)
	}
}

func TestTurnQuotaExceeded(t *testing.T) {
	h := start(t, nil)
	f := &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_TurnQuotaExceeded{TurnQuotaExceeded: &portalv1.TurnQuotaExceeded{QuotaBytes: 1 << 31}}}
	h.hub.events <- f
	h.wait("配额提示", func(v View) bool { return v.TurnQuotaExceeded })
}

func TestIceRenewed(t *testing.T) {
	ice := func(exp int64) *portalv1.IceServers { return &portalv1.IceServers{ExpiresAtUnixMs: exp} }
	for _, c := range []struct {
		name     string
		old, ice *portalv1.IceServers
		want     bool
	}{
		{"第一次收到", nil, ice(100), false},
		{"接纳时重发同一份", ice(100), ice(100), false},
		{"续期", ice(100), ice(200), true},
		{"超额后只有 STUN", ice(100), ice(0), false},
	} {
		if got := iceRenewed(c.old, c.ice); got != c.want {
			t.Errorf("%s：得到 %v", c.name, got)
		}
	}
}

// 续期时直连的 Controller 只换配置，不做 ICE restart（不发新的 offer）。
func TestIceRenewalSkipsDirectPeers(t *testing.T) {
	h := start(t, nil)
	s := h.connected("Alice")
	h.wait("直连", func(v View) bool {
		return len(v.Controllers) == 1 && v.Controllers[0].Route == rtc.RouteDirect
	})
	exp := time.Now().Add(time.Hour).UnixMilli()
	h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_IceServers{IceServers: &portalv1.IceServers{ExpiresAtUnixMs: exp}}}
	deadline := time.After(500 * time.Millisecond)
	for {
		select {
		case f := <-s.inbox:
			if f.GetEnvelope() != nil && s.decrypt(f).GetDescription() != nil {
				t.Fatal("直连不应 restart")
			}
		case <-deadline:
			return
		}
	}
}

func TestJoinCodePausesAfterFailures(t *testing.T) {
	h := start(t, func(c *Config) { c.JoinTimeout = 100 * time.Millisecond })
	for i := range MaxJoinFailures {
		nameplate, password := h.joinCode()
		wrong := "000000"
		if password == wrong {
			wrong = "111111"
		}
		c := h.hub.connect()
		if key, _ := c.join(testPortalID, nameplate, wrong); key != nil {
			t.Fatal("密码错误不应解开 JoinGrant")
		}
		if i < MaxJoinFailures-1 {
			h.wait("失败计数", func(v View) bool { return v.JoinFailures == i+1 })
		}
	}
	h.wait("暂停", func(v View) bool { return v.Join == JoinPaused })
	if h.hub.countFrames(func(f *portalv1.HostFrame) bool { return f.GetReleaseNameplate() != nil }) != 1 {
		t.Fatal("暂停时应回收编号")
	}
	c := h.hub.connect()
	if _, failed := c.join(testPortalID, "1", "123456"); failed.GetCode() != portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_PAUSED {
		t.Fatalf("暂停期间：%v", failed)
	}
	h.p.ResumeJoinCode()
	v := h.wait("恢复", func(v View) bool { return v.Join == JoinActive })
	if v.JoinFailures != 0 {
		t.Fatal("恢复后失败计数应清零")
	}
}

// 拿着 Rotation 之前的链接猜 Join Code：猜错后用旧 portalKey 发 Hello，不能抵消这次失败。
func TestJoinFailureNotClearedByOldKeyHello(t *testing.T) {
	h := start(t, func(c *Config) { c.JoinTimeout = time.Minute })
	oldLink := h.link()
	h.p.Rotate()
	h.wait("新链接", func(v View) bool { return v.Link != oldLink })
	nameplate, password := h.joinCode()
	wrong := "000000"
	if password == wrong {
		wrong = "111111"
	}
	c := h.hub.connect()
	if key, _ := c.join(testPortalID, nameplate, wrong); key != nil {
		t.Fatal("密码错误不应解开 JoinGrant")
	}
	if r := c.hello(linkKey(t, oldLink), "Mallory", nil); r.GetReject().GetCode() != portalv1.ErrorCode_ERROR_CODE_LINK_ROTATED {
		t.Fatalf("旧链接：%v", r)
	}
	h.wait("计为失败", func(v View) bool { return v.JoinFailures == 1 })
}

// 同时开多条连接猜：还没有结果的尝试也占失败名额。
func TestJoinConcurrentGuessesLimited(t *testing.T) {
	h := start(t, func(c *Config) { c.JoinTimeout = time.Minute })
	for range MaxJoinFailures {
		nameplate, password := h.joinCode()
		wrong := "000000"
		if password == wrong {
			wrong = "111111"
		}
		if _, failed := h.hub.connect().join(testPortalID, nameplate, wrong); failed != nil {
			t.Fatalf("名额内：%v", failed)
		}
	}
	nameplate, password := h.joinCode()
	if _, failed := h.hub.connect().join(testPortalID, nameplate, password); failed.GetCode() != portalv1.ErrorCode_ERROR_CODE_RATE_LIMITED {
		t.Fatalf("超出名额：%v", failed)
	}
	// 被拒的请求不消耗 Join Code。
	if v := h.wait("Join Code", func(v View) bool { return v.Join == JoinActive }); v.JoinCode != nameplate+"-"+password {
		t.Fatalf("Join Code 变成了 %s", v.JoinCode)
	}
}

func TestJoinSuccessResetsFailures(t *testing.T) {
	h := start(t, func(c *Config) { c.JoinTimeout = 100 * time.Millisecond })
	nameplate, _ := h.joinCode()
	h.hub.connect().join(testPortalID, nameplate, "x")
	h.wait("失败一次", func(v View) bool { return v.JoinFailures == 1 })
	nameplate, password := h.joinCode()
	c := h.hub.connect()
	key, _ := c.join(testPortalID, nameplate, password)
	c.hello(key, "Alice", nil)
	h.wait("成功后清零", func(v View) bool { return v.JoinFailures == 0 })
}

func TestRotationInvalidatesJoinCode(t *testing.T) {
	h := start(t, nil)
	nameplate, password := h.joinCode()
	h.p.Rotate()
	h.wait("新码", func(v View) bool { return v.Join == JoinActive && v.JoinCode != nameplate+"-"+password })
	if _, failed := h.hub.connect().join(testPortalID, nameplate, password); failed.GetCode() != portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_INVALID {
		t.Fatalf("Rotation 之后旧码：%v", failed)
	}
}

func TestNoJoinCode(t *testing.T) {
	h := start(t, func(c *Config) { c.JoinCode = false })
	h.link()
	time.Sleep(100 * time.Millisecond)
	if h.hub.countFrames(func(f *portalv1.HostFrame) bool { return f.GetAllocateNameplate() != nil }) != 0 {
		t.Fatal("--no-join-code 不应申请编号")
	}
	if _, failed := h.hub.connect().join(testPortalID, "1", "123456"); failed.GetCode() != portalv1.ErrorCode_ERROR_CODE_JOIN_CODE_INVALID {
		t.Fatalf("%v", failed)
	}
}

func TestRosterReplacesList(t *testing.T) {
	h := start(t, nil)
	link := h.link()
	a := h.hub.connect()
	a.enter(link, "Alice")
	b := h.hub.connect()
	b.enter(link, "Bob")
	h.wait("两人", func(v View) bool { return len(v.Controllers) == 2 })
	// Host 重连：名单里只剩 Bob（Alice 尚未建立 P2P，随之移除）。
	h.hub.events <- beacon.Offline{}
	h.hub.events <- beacon.Online{}
	h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_ControllerRoster{ControllerRoster: &portalv1.ControllerRoster{
		Controllers: []*portalv1.ControllerJoined{{ControllerId: b.id}},
	}}}
	v := h.wait("只剩 Bob", func(v View) bool { return len(v.Controllers) == 1 })
	if v.Controllers[0].ID != b.id {
		t.Fatal(v.Controllers)
	}
}

func TestShutdownSendsClose(t *testing.T) {
	h := start(t, nil)
	c := h.hub.connect()
	c.enter(h.link(), "Alice")
	if err := h.stop(); err != ErrClosedByHost {
		t.Fatalf("Run: %v", err)
	}
	if h.hub.countFrames(func(f *portalv1.HostFrame) bool { return f.GetClose() != nil }) != 1 {
		t.Fatal("关闭 Portal 时应向 Beacon 发送 Close")
	}
	for {
		f := c.mustNext()
		if d := f.GetDisconnected(); d != nil {
			if d.GetReason() != portalv1.DisconnectReason_DISCONNECT_REASON_PORTAL_CLOSED {
				t.Fatal(d)
			}
			return
		}
	}
}

func TestBeaconClosedEndsRun(t *testing.T) {
	h := start(t, nil)
	h.link()
	h.hub.events <- beacon.Closed{Reason: portalv1.DisconnectReason_DISCONNECT_REASON_REPLACED}
	select {
	case err := <-h.done:
		ce, ok := err.(*ClosedError)
		if !ok || ce.Reason != portalv1.DisconnectReason_DISCONNECT_REASON_REPLACED {
			t.Fatalf("Run 返回 %v", err)
		}
		h.done <- err
	case <-time.After(5 * time.Second):
		t.Fatal("Run 没有结束")
	}
}

func pubOf(t *testing.T, priv []byte) []byte {
	t.Helper()
	k, err := ecdhPriv(priv)
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey().Bytes()
}

// TestPostKeepsOrder：事件循环忙时大量投递也按顺序全部执行，不丢弃。
func TestPostKeepsOrder(t *testing.T) {
	h := start(t, nil)
	release := make(chan struct{})
	h.p.post(func() { <-release })
	const workers, each = 8, 200
	var mu sync.Mutex
	got := make([][]int, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				h.p.post(func() {
					mu.Lock()
					got[w] = append(got[w], i)
					mu.Unlock()
				})
			}
		}()
	}
	wg.Wait()
	close(release)
	done := make(chan struct{})
	h.p.post(func() { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("投递没有执行")
	}
	mu.Lock()
	defer mu.Unlock()
	for w, seq := range got {
		if len(seq) != each {
			t.Fatalf("worker %d 执行了 %d 个", w, len(seq))
		}
		for i, v := range seq {
			if v != i {
				t.Fatalf("worker %d 顺序错乱：%v", w, seq[:i+1])
			}
		}
	}
}

// stalledBeacon 的 Send 在 gate 关闭之前一直阻塞（半开的 TCP 连接）。
type stalledBeacon struct {
	*hub
	gate chan struct{}
}

func (b *stalledBeacon) Send(ctx context.Context, f *portalv1.HostFrame) error {
	if _, ok := f.GetFrame().(*portalv1.HostFrame_Envelope); ok {
		select {
		case <-b.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return b.hub.Send(ctx, f)
}

// TestStalledBeaconDoesNotBlockLoop：Beacon 写卡住时事件循环照常运行。
func TestStalledBeaconDoesNotBlockLoop(t *testing.T) {
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	h := start(t, func(c *Config) { c.Beacon = &stalledBeacon{hub: c.Beacon.(*hub), gate: gate} })
	env := &portalv1.HostFrame{Frame: &portalv1.HostFrame_Envelope{Envelope: &portalv1.Envelope{To: "c0123456789ab"}}}
	for range 3 {
		h.p.post(func() { h.p.send(env) })
	}
	done := make(chan struct{})
	h.p.post(func() { close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Beacon 写卡住了事件循环")
	}
}

// TestUnreadUpdatesDoNotBlockLoop：界面不读 Updates 时事件循环照常运行，Run 也能结束。
func TestUnreadUpdatesDoNotBlockLoop(t *testing.T) {
	hb := newHub(t)
	p := New(Config{
		Beacon:       hb,
		PortalID:     testPortalID,
		Link:         func(id, f string) string { return "https://beacon.test/p/" + id + "#" + f },
		HostVersion:  "test",
		Capabilities: []portalv1.Capability{portalv1.Capability_CAPABILITY_FILES},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	hb.events <- beacon.Online{}
	for range 500 {
		p.post(func() { p.publish(&Notice{Kind: NoticeOpenH264}) })
	}
	ok := make(chan struct{})
	p.post(func() { close(ok) })
	select {
	case <-ok:
	case <-time.After(3 * time.Second):
		t.Fatal("没人读 Updates 时事件循环卡住了")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Run 结束时应返回原因")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run 没有结束")
	}
	n := 0
	for u := range p.Updates() {
		if u.Notice != nil {
			n++
		}
	}
	if n == 0 || n > maxPendingNotices+64 {
		t.Fatalf("收到 %d 条 Notice", n)
	}
}

// TestJoinCodeReusedNameplate：Beacon 复用了仍在 pending 里的编号，再次解析时要换码，并按新密码接受 Join。
func TestJoinCodeReusedNameplate(t *testing.T) {
	h := start(t, nil)
	n1, p1 := h.joinCode()
	resolved := func(n string) {
		h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_NameplateResolved{NameplateResolved: &portalv1.NameplateResolved{Nameplate: n}}}
	}
	resolved(n1)
	h.wait("换新码", func(v View) bool { return v.Join == JoinActive && v.JoinCode != "" && v.JoinCode != n1+"-"+p1 })
	// Beacon 把刚释放的编号再分给这个 Host。
	h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_NameplateAllocated{NameplateAllocated: &portalv1.NameplateAllocated{Nameplate: n1}}}
	v := h.wait("复用编号", func(v View) bool { return strings.HasPrefix(v.JoinCode, n1+"-") })
	p3 := strings.TrimPrefix(v.JoinCode, n1+"-")
	resolved(n1)
	h.wait("再次换码", func(v View) bool { return v.JoinCode != "" && !strings.HasPrefix(v.JoinCode, n1+"-") })
	key, failed := h.hub.connect().join(testPortalID, n1, p3)
	if failed != nil || key == nil {
		t.Fatalf("Join：%v", failed)
	}
}

func TestRejectsInvalidControllerID(t *testing.T) {
	for id, want := range map[string]bool{
		"c0123456789ab": true, "A_b-9": true,
		"": false, "host": false, "x|host": false, "host|x": false, "é": false, strings.Repeat("a", 65): false,
	} {
		if got := validControllerID(id); got != want {
			t.Errorf("validControllerID(%q) = %v", id, got)
		}
	}
	h := start(t, nil)
	h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_ControllerJoined{ControllerJoined: &portalv1.ControllerJoined{ControllerId: "host"}}}
	done := make(chan int)
	h.p.post(func() { done <- len(h.p.controllers) })
	if n := <-done; n != 0 {
		t.Fatalf("接受了非法 controllerId，共 %d 个 Controller", n)
	}
}

// 重连后 Beacon 记录的编号与终端显示的不同：NameplateResolved 丢了，换新码，旧密码仍能用一次。
func TestRosterDetectsLostResolve(t *testing.T) {
	h := start(t, nil)
	nameplate, password := h.joinCode()
	roster := func(n *string) {
		h.hub.events <- beacon.Offline{}
		h.hub.events <- beacon.Online{}
		h.hub.events <- &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_ControllerRoster{ControllerRoster: &portalv1.ControllerRoster{Nameplate: n}}}
	}
	roster(nil) // 旧版 Beacon 不带编号
	roster(&nameplate)
	time.Sleep(100 * time.Millisecond)
	if n, p := h.joinCode(); n != nameplate || p != password {
		t.Fatalf("编号一致时不应换码：%s-%s", n, p)
	}
	empty := ""
	roster(&empty)
	h.wait("换新码", func(v View) bool {
		return v.Join == JoinActive && v.JoinCode != "" && v.JoinCode != nameplate+"-"+password
	})
	key, failed := h.hub.connect().join(testPortalID, nameplate, password)
	if failed != nil || key == nil {
		t.Fatalf("旧密码应再留一次：%v", failed)
	}
}

// 申请编号没有得到回复时重新申请。
func TestAllocateNameplateRetries(t *testing.T) {
	old := allocateRetry
	allocateRetry = 50 * time.Millisecond
	t.Cleanup(func() { allocateRetry = old })
	h := start(t, func(c *Config) {
		c.Beacon.(*hub).dropAllocates = 2
	})
	h.joinCode()
	if n := h.hub.countFrames(func(f *portalv1.HostFrame) bool { return f.GetAllocateNameplate() != nil }); n != 3 {
		t.Fatalf("申请了 %d 次，期望 3", n)
	}
}

// 复制标签页后用同一个 resumeToken 续连：旧连接经信令和 control 都得知自己被取代，令牌仍然有效。
func TestResumeSupersedesOldConnection(t *testing.T) {
	h := start(t, nil)
	link := h.link()
	a := h.hub.connect()
	adm := a.enter(link, "Alice")
	a.connectRTC()
	h.wait("Alice 已连通", func(v View) bool { return len(v.Controllers) == 1 && v.Controllers[0].Connected })

	b := h.hub.connect()
	if r := b.hello(linkKey(t, link), "Alice", adm.GetResumeToken()); r.GetAck() == nil {
		t.Fatalf("续连：%v", r)
	}
	if !b.admitted().GetResumed() {
		t.Fatal("应为续连")
	}
	if m := a.signal(); m.GetSuperseded() == nil {
		t.Fatalf("期望 Superseded，收到 %v", m)
	}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case m := <-a.control:
			if m.GetEvent().GetSuperseded() == nil {
				continue
			}
		case <-timeout:
			t.Fatal("control 上没有收到 Superseded")
		}
		break
	}
	// 旧标签页选择“在这里继续”：令牌没有作废。
	c := h.hub.connect()
	if r := c.hello(linkKey(t, link), "Alice", adm.GetResumeToken()); r.GetAck() == nil {
		t.Fatalf("再次续连：%v", r)
	}
	if !c.admitted().GetResumed() {
		t.Fatal("应为续连")
	}
}
