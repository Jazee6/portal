package beacon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// fakeBeacon 是只实现 Host 侧接口的假 Beacon。
type fakeBeacon struct {
	t      *testing.T
	mu     sync.Mutex
	gone   bool // 之后的 WS 升级返回 404
	flaky  bool // 之后的连接升级后立刻断开
	conns  chan *websocket.Conn
	frames chan *portalv1.HostFrame
}

func newFake(t *testing.T) (*fakeBeacon, *Client) {
	f := &fakeBeacon{t: t, conns: make(chan *websocket.Conn, 8), frames: make(chan *portalv1.HostFrame, 8)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/portals", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"portalId":"0123456789","hostToken":"tok","extra":1}`))
	})
	mux.HandleFunc("GET /api/portals/{id}/ws", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		gone, flaky := f.gone, f.flaky
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Query().Get("role") != "host" {
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		if gone {
			http.Error(w, "", http.StatusNotFound)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		if flaky {
			_ = c.CloseNow()
			return
		}
		f.send(c, &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_ControllerRoster{ControllerRoster: &portalv1.ControllerRoster{}}})
		f.conns <- c
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			hf := &portalv1.HostFrame{}
			if proto.Unmarshal(data, hf) == nil {
				f.frames <- hf
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func (f *fakeBeacon) send(c *websocket.Conn, bf *portalv1.BeaconFrame) {
	b, _ := proto.Marshal(bf)
	_ = c.Write(context.Background(), websocket.MessageBinary, b)
}

func next(t *testing.T, s *Session) Event {
	t.Helper()
	select {
	case e, ok := <-s.Events():
		if !ok {
			t.Fatal("事件通道已关闭")
		}
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("等待事件超时")
		return nil
	}
}

func expect[T any](t *testing.T, s *Session) T {
	t.Helper()
	e := next(t, s)
	v, ok := e.(T)
	if !ok {
		t.Fatalf("期望 %T，收到 %#v", *new(T), e)
	}
	return v
}

func connect(t *testing.T) (*fakeBeacon, *Session) {
	f, c := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p, err := c.CreatePortal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.GetPortalId() != "0123456789" || p.GetHostToken() != "tok" {
		t.Fatalf("CreatePortal: %v", p)
	}
	s := c.Connect(ctx, p.GetPortalId(), p.GetHostToken(), Options{GiveUpAfter: 2 * time.Second})
	expect[Online](t, s)
	if expect[*portalv1.BeaconFrame](t, s).GetControllerRoster() == nil {
		t.Fatal("第一帧应为 ControllerRoster")
	}
	return f, s
}

func TestSendAndReconnect(t *testing.T) {
	f, s := connect(t)
	conn := <-f.conns
	if err := s.Send(context.Background(), &portalv1.HostFrame{Frame: &portalv1.HostFrame_AllocateNameplate{AllocateNameplate: &portalv1.AllocateNameplate{}}}); err != nil {
		t.Fatal(err)
	}
	if (<-f.frames).GetAllocateNameplate() == nil {
		t.Fatal("服务端没收到 AllocateNameplate")
	}

	_ = conn.CloseNow()
	expect[Offline](t, s)
	expect[Online](t, s)
	expect[*portalv1.BeaconFrame](t, s)
}

func TestOversizedForwardedFrameKeepsConnection(t *testing.T) {
	f, s := connect(t)
	conn := <-f.conns
	f.send(conn, &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_Envelope{Envelope: &portalv1.Envelope{
		From: "c0123456789ab", To: "host", Payload: make([]byte, 64<<10+100),
	}}})
	if expect[*portalv1.BeaconFrame](t, s).GetEnvelope() == nil {
		t.Fatal("应收到转发的 Envelope")
	}
}

func TestPortalGoneStopsReconnect(t *testing.T) {
	f, s := connect(t)
	f.mu.Lock()
	f.gone = true
	f.mu.Unlock()
	_ = (<-f.conns).CloseNow()
	expect[Offline](t, s)
	closed := expect[Closed](t, s)
	if !errors.Is(closed.Err, ErrPortalGone) {
		t.Fatalf("Closed.Err = %v", closed.Err)
	}
	if _, ok := <-s.Events(); ok {
		t.Fatal("Closed 之后不应再有事件")
	}
}

func TestDisconnectedFrameIsFinal(t *testing.T) {
	f, s := connect(t)
	f.send(<-f.conns, &portalv1.BeaconFrame{Frame: &portalv1.BeaconFrame_Disconnected{Disconnected: &portalv1.Disconnected{
		Reason: portalv1.DisconnectReason_DISCONNECT_REASON_REPLACED,
	}}})
	if r := expect[Closed](t, s).Reason; r != portalv1.DisconnectReason_DISCONNECT_REASON_REPLACED {
		t.Fatalf("Reason = %v", r)
	}
}

func TestSendWhileOffline(t *testing.T) {
	_, c := newFake(t)
	s := &Session{client: c}
	if err := s.Send(context.Background(), &portalv1.HostFrame{}); err == nil {
		t.Fatal("离线时 Send 应返回错误")
	}
}

// 并发 Send 不能在别的 Send 进行中误报离线。
func TestConcurrentSend(t *testing.T) {
	f, s := connect(t)
	<-f.conns
	const n = 50
	errs := make(chan error, n)
	for range n {
		go func() {
			errs <- s.Send(context.Background(), &portalv1.HostFrame{Frame: &portalv1.HostFrame_AllocateNameplate{AllocateNameplate: &portalv1.AllocateNameplate{}}})
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	for range n {
		<-f.frames
	}
}

func TestNewRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "ftp://x", "portal.vuiki.com", "https://"} {
		if _, err := New(u); err == nil {
			t.Errorf("New(%q) 应失败", u)
		}
	}
	c, _ := New("https://portal.vuiki.com/")
	if got := c.wsURL("abc"); got != "wss://portal.vuiki.com/api/portals/abc/ws?role=host" {
		t.Errorf("wsURL = %s", got)
	}
	if got := c.PortalURL("abc", "key"); got != "https://portal.vuiki.com/p/abc#key" {
		t.Errorf("PortalURL = %s", got)
	}
}

// 升级后立刻被断开的连接不重置退避：GiveUpAfter 照样生效。
func TestFlakyConnectionGivesUp(t *testing.T) {
	f, s := connect(t)
	f.mu.Lock()
	f.flaky = true
	f.mu.Unlock()
	_ = (<-f.conns).CloseNow()
	deadline := time.After(10 * time.Second)
	online := 0
	for {
		select {
		case e, ok := <-s.Events():
			if !ok {
				t.Fatal("没有收到 Closed")
			}
			switch e.(type) {
			case Online:
				online++
			case Closed:
				// GiveUpAfter 2 秒内按 0.5、1、2 秒退避，最多重连几次。
				if online > 5 {
					t.Fatalf("重连了 %d 次，没有退避", online)
				}
				return
			}
		case <-deadline:
			t.Fatalf("重连了 %d 次仍未放弃", online)
		}
	}
}

// 带用户名密码、query 或 fragment 的地址会进分享链接，一律拒绝；远端明文 http 要能识别出来。
func TestNewURL(t *testing.T) {
	for _, u := range []string{"https://a:b@example.com", "https://example.com/?x=1", "https://example.com/#k", "https://example.com/?", "ftp://example.com", "example.com"} {
		if _, err := New(u); !errors.Is(err, ErrInvalidURL) {
			t.Errorf("New(%q) = %v", u, err)
		}
	}
	for u, want := range map[string]bool{
		"https://example.com": false, "http://example.com": true, "http://192.168.1.2:8787": true,
		"http://localhost:8787": false, "http://127.0.0.1:8787": false, "http://[::1]:8787": false,
	} {
		if c, err := New(u); err != nil || c.Insecure() != want {
			t.Errorf("%q：Insecure = %v, %v", u, c.Insecure(), err)
		}
	}
}
