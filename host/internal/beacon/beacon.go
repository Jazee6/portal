// Package beacon 是 Host 与 Beacon 通信的客户端：HTTP API 与带断线重连的 WebSocket。
package beacon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// APIError 是 Beacon 返回的非 2xx 响应。
type APIError struct {
	Status int
	Code   portalv1.ErrorCode
}

func (e *APIError) Error() string {
	return fmt.Sprintf("beacon: HTTP %d (%s)", e.Status, e.Code)
}

// Client 访问一个 Beacon 实例。
type Client struct {
	base *url.URL
	http *http.Client
}

// ErrInvalidURL 表示 Beacon 地址不是单纯的 http(s) 地址。
var ErrInvalidURL = errors.New("beacon: invalid URL")

// New 解析 Beacon 地址（http 或 https，不能带用户名密码、query 或 fragment）。
func New(base string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	// 用户名密码、query 与 fragment 会原样带进分享链接，不接受。
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || strings.ContainsAny(base, "?#") {
		return nil, ErrInvalidURL
	}
	return &Client{base: u, http: &http.Client{Timeout: 15 * time.Second}}, nil
}

// Insecure 报告是否以明文 http 访问远端的 Beacon：网页会被中间人改掉，也就保护不了 portalKey。
func (c *Client) Insecure() bool {
	h := c.base.Hostname()
	ip := net.ParseIP(h)
	return c.base.Scheme == "http" && h != "localhost" && !strings.HasSuffix(h, ".localhost") && (ip == nil || !ip.IsLoopback())
}

// Base 返回 Beacon 地址，不带结尾的斜杠。
func (c *Client) Base() string { return c.base.String() }

// PortalURL 返回 Controller 打开的链接。
func (c *Client) PortalURL(portalID, fragment string) string {
	return c.Base() + "/p/" + portalID + "#" + fragment
}

// CreatePortal 调用 POST /api/portals。
func (c *Client) CreatePortal(ctx context.Context) (*portalv1.CreatePortalResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base()+"/api/portals", nil)
	if err != nil {
		return nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		e := &portalv1.Error{}
		_ = protojson.Unmarshal(body, e)
		return nil, &APIError{Status: res.StatusCode, Code: e.GetCode()}
	}
	out := &portalv1.CreatePortalResponse{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(body, out); err != nil {
		return nil, err
	}
	if out.GetPortalId() == "" || out.GetHostToken() == "" {
		return nil, errors.New("beacon: response is missing portalId or hostToken")
	}
	return out, nil
}

func (c *Client) wsURL(portalID string) string {
	u := *c.base
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path += "/api/portals/" + url.PathEscape(portalID) + "/ws"
	u.RawQuery = "role=host"
	return u.String()
}

// Event 是 Session 推送给上层的事件：*portalv1.BeaconFrame、Online、Offline 或 Closed。
type Event any

// Online 表示（重新）连上了 Beacon。紧随其后的第一帧是 ControllerRoster。
type Online struct{}

// Offline 表示连接断开，正在重连。
type Offline struct{ Err error }

// Closed 表示 Portal 已不可用，Session 不再重连。之后不会再有事件。
type Closed struct {
	// Reason 来自 Beacon 的 Disconnected；为 UNSPECIFIED 时见 Err。
	Reason portalv1.DisconnectReason
	Err    error
}

// ErrPortalGone 表示 Beacon 上已没有这个 Portal（宽限期已过或 hostToken 无效）。
var ErrPortalGone = errors.New("beacon: portal no longer exists")

// Options 调整 Session 的计时，零值取默认。
type Options struct {
	// PingInterval 是心跳间隔；PingTimeout 内收不到 pong 视为断线。
	PingInterval, PingTimeout time.Duration
	// GiveUpAfter 是断线后放弃重连的时间（Beacon 的宽限期为 60 秒）。
	GiveUpAfter time.Duration
}

func (o *Options) defaults() {
	if o.PingInterval == 0 {
		o.PingInterval = 15 * time.Second
	}
	if o.PingTimeout == 0 {
		o.PingTimeout = 10 * time.Second
	}
	if o.GiveUpAfter == 0 {
		o.GiveUpAfter = 75 * time.Second
	}
}

// Session 是 Host 与 Beacon 之间带重连的 WebSocket。
type Session struct {
	client    *Client
	portalID  string
	hostToken string
	opts      Options

	events chan Event
	// conn 是当前连接，断线时为 nil。用读写锁而不是“取出再放回”：并发 Send 不会在别人借走的空档里误报离线。
	mu   sync.RWMutex
	conn *websocket.Conn
}

// stableConn 是连接存活多久才重置重连退避与 GiveUpAfter 计时。
const stableConn = 10 * time.Second

// maxFrameBytes 是 Host 接受的最大帧。Beacon 限制入站帧为 64 KiB，但转发时会重新编码
// （外加一层 BeaconFrame、覆盖 from），所以这里留出余量，避免 Controller 借此让 Host 断线。
const maxFrameBytes = 128 << 10

// Connect 启动连接循环，直到 ctx 取消或 Portal 不可用。事件从 Events 读取。
func (c *Client) Connect(ctx context.Context, portalID, hostToken string, opts Options) *Session {
	opts.defaults()
	s := &Session{
		client: c, portalID: portalID, hostToken: hostToken, opts: opts,
		events: make(chan Event, 64),
	}
	go s.run(ctx)
	return s
}

// Events 返回事件通道；Session 结束时关闭。
func (s *Session) Events() <-chan Event { return s.events }

// Send 发送一帧。断线期间返回错误，帧被丢弃。
func (s *Session) Send(ctx context.Context, f *portalv1.HostFrame) error {
	s.mu.RLock()
	conn := s.conn
	s.mu.RUnlock()
	if conn == nil {
		return errors.New("beacon: offline")
	}
	b, err := proto.Marshal(f)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageBinary, b)
}

func (s *Session) setConn(c *websocket.Conn) {
	s.mu.Lock()
	s.conn = c
	s.mu.Unlock()
}

func (s *Session) emit(ctx context.Context, e Event) {
	select {
	case s.events <- e:
	case <-ctx.Done():
	}
}

func (s *Session) run(ctx context.Context) {
	defer close(s.events)
	var lostAt time.Time
	backoff := 500 * time.Millisecond
	for {
		conn, err := s.dial(ctx)
		if err == nil {
			s.setConn(conn)
			s.emit(ctx, Online{})
			connected := time.Now()
			var reason portalv1.DisconnectReason
			reason, err = s.serve(ctx, conn)
			s.setConn(nil)
			// 连上后存活够久才算恢复：升级后立刻被断开时继续退避，并照样计入 GiveUpAfter。
			if time.Since(connected) >= stableConn {
				lostAt, backoff = time.Time{}, 500*time.Millisecond
			}
			_ = conn.CloseNow()
			if reason != portalv1.DisconnectReason_DISCONNECT_REASON_UNSPECIFIED {
				s.emit(ctx, Closed{Reason: reason})
				return
			}
			if ctx.Err() != nil {
				return
			}
			s.emit(ctx, Offline{Err: err})
		} else if ctx.Err() != nil {
			return
		} else if errors.Is(err, ErrPortalGone) {
			s.emit(ctx, Closed{Err: err})
			return
		}
		if lostAt.IsZero() {
			lostAt = time.Now()
		} else if time.Since(lostAt) > s.opts.GiveUpAfter {
			s.emit(ctx, Closed{Err: fmt.Errorf("beacon: reconnect failed: %w", err)})
			return
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (s *Session) dial(ctx context.Context) (*websocket.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, res, err := websocket.Dial(dctx, s.client.wsURL(s.portalID), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + s.hostToken}},
	})
	if err != nil {
		if res != nil && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusNotFound) {
			return nil, ErrPortalGone
		}
		return nil, err
	}
	conn.SetReadLimit(maxFrameBytes)
	return conn, nil
}

// serve 读取帧直到断线。收到 Disconnected 时返回其原因（之后不应重连）。
func (s *Session) serve(ctx context.Context, conn *websocket.Conn) (portalv1.DisconnectReason, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		t := time.NewTicker(s.opts.PingInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pctx, pcancel := context.WithTimeout(ctx, s.opts.PingTimeout)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					_ = conn.CloseNow()
					return
				}
			}
		}
	}()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return 0, err
		}
		if typ != websocket.MessageBinary {
			continue
		}
		f := &portalv1.BeaconFrame{}
		if err := proto.Unmarshal(data, f); err != nil {
			continue
		}
		if d := f.GetDisconnected(); d != nil {
			r := d.GetReason()
			if r == portalv1.DisconnectReason_DISCONNECT_REASON_UNSPECIFIED {
				r = portalv1.DisconnectReason_DISCONNECT_REASON_PORTAL_CLOSED
			}
			return r, nil
		}
		s.emit(ctx, f)
	}
}
