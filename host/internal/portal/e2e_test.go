package portal

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/beacon"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// TestE2E 连接真实的 Beacon（如 wrangler dev）：PORTAL_E2E_BEACON=http://localhost:8787 go test -run E2E ./internal/portal
func TestE2E(t *testing.T) {
	base := os.Getenv("PORTAL_E2E_BEACON")
	if base == "" {
		t.Skip("未设置 PORTAL_E2E_BEACON")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, err := beacon.New(base)
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.CreatePortal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 与 cmd/portal 相同：Beacon 连接的 ctx 独立于 Portal，Portal 结束后才取消。
	sessionCtx, cancelSession := context.WithCancel(context.Background())
	defer cancelSession()
	runCtx, stopPortal := context.WithCancel(ctx)
	session := client.Connect(sessionCtx, created.GetPortalId(), created.GetHostToken(), beacon.Options{
		PingInterval: time.Second, PingTimeout: 2 * time.Second,
	})
	h := &host{t: t, done: make(chan error, 1)}
	h.p = New(Config{
		Beacon: session, PortalID: created.GetPortalId(), Link: client.PortalURL, HostVersion: "e2e",
		Capabilities: []portalv1.Capability{portalv1.Capability_CAPABILITY_FILES}, JoinCode: true,
	})
	go func() { h.done <- h.p.Run(runCtx) }()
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
	link := h.link()
	nameplate, password := h.joinCode()

	// 心跳：Beacon（workerd）需回应 WS ping，否则这里会断线重连。
	time.Sleep(3500 * time.Millisecond)
	if h.hasNotice(NoticeBeaconOffline) {
		t.Fatal("心跳期间不应断线")
	}

	// 用 Join Code 进入：先经 HTTP 解析编号，再在 WS 上完成 CPace。
	res, err := httpPost(base + "/api/join/" + nameplate)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, created.GetPortalId()) {
		t.Fatalf("解析编号：%s", res)
	}
	c := dialController(t, ctx, base, created.GetPortalId())
	key, failed := c.join(created.GetPortalId(), nameplate, password)
	if failed != nil || key == nil {
		t.Fatalf("Join：%v", failed)
	}
	if string(key) != string(linkKey(t, link)) {
		t.Fatal("JoinGrant 中的 portalKey 与链接不一致")
	}
	c.hello(key, "E2E", nil)
	c.admitted()
	c.connectRTC()
	h.wait("P2P 已连接", func(v View) bool { return len(v.Controllers) == 1 && v.Controllers[0].Connected })

	// 关闭 Portal：Controller 立刻收到 PORTAL_CLOSED，而不是等宽限期后的 HOST_LOST。
	stopPortal()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case f := <-c.inbox:
			if d := f.GetDisconnected(); d != nil {
				if d.GetReason() != portalv1.DisconnectReason_DISCONNECT_REASON_PORTAL_CLOSED {
					t.Fatalf("Disconnected: %v", d)
				}
				if err := <-h.done; err != ErrClosedByHost {
					t.Fatalf("Run: %v", err)
				}
				return
			}
		case <-deadline:
			t.Fatal("关闭 Portal 后 Controller 没有收到 PORTAL_CLOSED")
		}
	}
}

func httpPost(u string) (string, error) {
	res, err := httpClient.Post(u, "", nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	return string(b), err
}

// dialController 以 Controller 身份连接真实 Beacon，返回接到该连接上的 sim。
func dialController(t *testing.T, ctx context.Context, base, portalID string) *sim {
	t.Helper()
	u, _ := url.Parse(base)
	u.Scheme = strings.Replace(u.Scheme, "http", "ws", 1)
	u.Path = "/api/portals/" + portalID + "/ws"
	u.RawQuery = "role=controller"
	conn, _, err := websocket.Dial(ctx, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(64 << 10)
	t.Cleanup(func() { _ = conn.CloseNow() })
	s := &sim{t: t, inbox: make(chan *portalv1.BeaconFrame, 256)}
	s.out = func(env *portalv1.Envelope) {
		b, _ := proto.Marshal(&portalv1.ControllerFrame{Frame: &portalv1.ControllerFrame_Envelope{Envelope: env}})
		_ = conn.Write(ctx, websocket.MessageBinary, b)
	}
	go func() {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			f := &portalv1.BeaconFrame{}
			if proto.Unmarshal(data, f) == nil {
				s.inbox <- f
			}
		}
	}()
	w := s.mustNext().GetWelcome()
	if w == nil || !w.GetHostConnected() {
		t.Fatalf("Welcome：%v", w)
	}
	s.id = w.GetControllerId()
	return s
}

var httpClient = &http.Client{Timeout: 10 * time.Second}
