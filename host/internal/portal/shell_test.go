//go:build !windows

package portal

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/shell"
)

func startShell(t *testing.T, mod func(*Config)) *host {
	t.Helper()
	return start(t, func(c *Config) {
		c.Capabilities = []portalv1.Capability{portalv1.Capability_CAPABILITY_SHELL, portalv1.Capability_CAPABILITY_FILES}
		c.Shell = "/bin/sh"
		if mod != nil {
			mod(c)
		}
	})
}

func createShell(t *testing.T, s *sim, cols, rows uint32) *portalv1.ShellSession {
	t.Helper()
	r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_CreateShellSession{CreateShellSession: &portalv1.CreateShellSession{Cols: cols, Rows: rows}}})
	if r.GetShellSession() == nil {
		t.Fatalf("创建失败：%v", r)
	}
	return r.GetShellSession()
}

func listShells(t *testing.T, s *sim) []*portalv1.ShellSession {
	t.Helper()
	r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ListShellSessions{ListShellSessions: &portalv1.ListShellSessions{}}})
	if r.GetShellSessions() == nil {
		t.Fatalf("列出失败：%v", r)
	}
	return r.GetShellSessions().GetSessions()
}

// simShell 是 Controller 一侧的 shell:<id> 通道。
type simShell struct {
	t      *testing.T
	dc     *webrtc.DataChannel
	mu     sync.Mutex
	data   bytes.Buffer
	maxLen int
	opened chan struct{}
	closed chan struct{}
}

func (s *sim) openShell(id string) *simShell {
	s.t.Helper()
	dc, err := s.pc.CreateDataChannel("shell:"+id, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	sh := &simShell{t: s.t, dc: dc, opened: make(chan struct{}), closed: make(chan struct{})}
	var openOnce, closeOnce sync.Once
	dc.OnOpen(func() { openOnce.Do(func() { close(sh.opened) }) })
	dc.OnClose(func() { closeOnce.Do(func() { close(sh.closed) }) })
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if m.IsString {
			return // replay:<n>
		}
		sh.mu.Lock()
		sh.data.Write(m.Data)
		sh.maxLen = max(sh.maxLen, len(m.Data))
		sh.mu.Unlock()
	})
	return sh
}

func (sh *simShell) send(s string) {
	sh.t.Helper()
	select {
	case <-sh.opened:
	case <-time.After(5 * time.Second):
		sh.t.Fatal("shell 通道没有打开")
	}
	if err := sh.dc.SendText(s); err != nil {
		sh.t.Fatal(err)
	}
}

func (sh *simShell) output() string {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.data.String()
}

func (sh *simShell) waitFor(what string) string {
	sh.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		out := sh.output()
		if strings.Contains(out, what) {
			return out
		}
		if time.Now().After(deadline) {
			sh.t.Fatalf("没有等到输出 %q：%q", what, out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (sh *simShell) waitClosed(what string) {
	sh.t.Helper()
	select {
	case <-sh.closed:
	case <-time.After(5 * time.Second):
		sh.t.Fatalf("通道没有关闭：%s", what)
	}
}

func TestShellSession(t *testing.T) {
	h := startShell(t, nil)
	a := h.connected("Alice")

	if got := listShells(t, a); len(got) != 0 {
		t.Fatalf("初始列表：%v", got)
	}
	sess := createShell(t, a, 80, 24)
	if sess.GetShell() != "sh" || sess.GetCols() != 80 || sess.GetRows() != 24 || sess.GetId() == "" {
		t.Fatalf("ShellSession：%v", sess)
	}
	a.event("创建后推送列表", func(e *portalv1.ControlEvent) bool {
		return len(e.GetShellSessionsChanged().GetSessions()) == 1
	})

	ash := a.openShell(sess.GetId())
	ash.send("echo hello-$((1+2))\n")
	ash.waitFor("hello-3")
	// 输出超过 16 KiB，回放必须分块。
	ash.send("i=0; while [ $i -lt 5000 ]; do echo line$i; i=$((i+1)); done; echo D$((1))ONE\n")
	full := ash.waitFor("D1ONE")

	// 第二个 Controller 接入：先拿到回放，内容与第一个接入者看到的一致且有序。
	b := h.connected("Bob")
	bsh := b.openShell(sess.GetId())
	replay := bsh.waitFor("D1ONE")
	// D1ONE 之后 shell 还会输出提示符，回放可能比 full 多出这一截：等第一个接入者也收到。
	for deadline := time.Now().Add(5 * time.Second); !strings.HasSuffix(full, replay) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		full = ash.output()
	}
	if !strings.HasSuffix(full, replay) || !strings.Contains(replay, "hello-3") {
		t.Fatalf("回放与原始输出不一致（%d / %d 字节）", len(replay), len(full))
	}
	if bsh.maxLen > shell.MaxChunk {
		t.Fatalf("单条消息 %d 字节，超过 %d", bsh.maxLen, shell.MaxChunk)
	}
	// 所有接入者都可以输入，输出广播给所有人。
	bsh.send("echo from-$((40+2))\n")
	ash.waitFor("from-42")
	b.event("接入人数变为 2", func(e *portalv1.ControlEvent) bool {
		l := e.GetShellSessionsChanged().GetSessions()
		return len(l) == 1 && l[0].GetAttached() == 2
	})

	// 终端尺寸取最小值。
	resize := func(s *sim, cols, rows uint32) {
		r := s.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ResizeShellSession{ResizeShellSession: &portalv1.ResizeShellSession{
			SessionId: sess.GetId(), Cols: cols, Rows: rows,
		}}})
		if r.GetAck() == nil {
			t.Fatalf("resize：%v", r)
		}
	}
	resize(a, 100, 40)
	resize(b, 90, 50)
	if l := listShells(t, a); l[0].GetCols() != 90 || l[0].GetRows() != 40 {
		t.Fatalf("尺寸：%dx%d", l[0].GetCols(), l[0].GetRows())
	}
	ash.send("stty size\n")
	ash.waitFor("40 90")

	// 断开接入：会话继续运行，尺寸随之恢复。
	_ = bsh.dc.Close()
	h.wait("", func(View) bool { return true })
	deadline := time.Now().Add(5 * time.Second)
	for l := listShells(t, a); l[0].GetAttached() != 1 || l[0].GetCols() != 100; l = listShells(t, a) {
		if time.Now().After(deadline) {
			t.Fatalf("断开后：%v", l[0])
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 不存在的会话：通道立即被关闭。
	b.openShell("nope").waitClosed("不存在的会话")
	r := b.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_EndShellSession{EndShellSession: &portalv1.EndShellSession{SessionId: "nope"}}})
	if r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_NOT_FOUND {
		t.Fatalf("结束不存在的会话：%v", r)
	}

	// shell 自行退出：推送退出码，关闭通道。
	sess2 := createShell(t, b, 80, 24)
	sh2 := b.openShell(sess2.GetId())
	sh2.send("exit 7\n")
	e := b.event("退出", func(e *portalv1.ControlEvent) bool { return e.GetShellSessionExited().GetSessionId() == sess2.GetId() })
	if e.GetShellSessionExited().GetExitCode() != 7 {
		t.Fatalf("退出码：%v", e)
	}
	sh2.waitClosed("退出后")

	// EndShellSession：结束进程，关闭接入的通道。
	r = b.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_EndShellSession{EndShellSession: &portalv1.EndShellSession{SessionId: sess.GetId()}}})
	if r.GetAck() == nil {
		t.Fatalf("结束：%v", r)
	}
	a.event("结束", func(e *portalv1.ControlEvent) bool { return e.GetShellSessionExited().GetSessionId() == sess.GetId() })
	ash.waitClosed("结束后")
	if l := listShells(t, a); len(l) != 0 {
		t.Fatalf("结束后列表：%v", l)
	}
}

func TestShellRequiresFull(t *testing.T) {
	h := startShell(t, func(c *Config) {
		c.Capabilities = append(c.Capabilities, portalv1.Capability_CAPABILITY_DESKTOP)
		c.Access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW
	})
	v := h.connected("Viewer")
	r := v.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_CreateShellSession{CreateShellSession: &portalv1.CreateShellSession{Cols: 80, Rows: 24}}})
	if r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("View 创建 Shell：%v", r)
	}

	// 升为 Full 后可用；再降为 View 时已接入的通道被关闭。
	h.p.ToggleAccess(v.id)
	v.event("升为 Full", func(e *portalv1.ControlEvent) bool {
		return e.GetAccessLevelChanged().GetAccessLevel() == portalv1.AccessLevel_ACCESS_LEVEL_FULL
	})
	sess := createShell(t, v, 80, 24)
	sh := v.openShell(sess.GetId())
	sh.send("echo ok-$((2*3))\n")
	sh.waitFor("ok-6")
	h.p.ToggleAccess(v.id)
	sh.waitClosed("降为 View")
	v.openShell(sess.GetId()).waitClosed("View 打开 shell 通道")
	r = v.request(&portalv1.ControlRequest{Request: &portalv1.ControlRequest_ListShellSessions{ListShellSessions: &portalv1.ListShellSessions{}}})
	if r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED {
		t.Fatalf("View 列出 Shell：%v", r)
	}
}

func TestShellEndsWithPortal(t *testing.T) {
	h := startShell(t, nil)
	a := h.connected("Alice")
	sess := createShell(t, a, 80, 24)
	sh := a.openShell(sess.GetId())
	// 用引号拆开标记，命令回显里不会出现 "pids=" 与 " end"，等到的一定是完整的输出行。
	// $! 后接空格，避免 bash 的历史展开。
	sh.send("sleep 300 & echo \"pi\"\"ds=$$,$! e\"\"nd\"\n")
	out := sh.waitFor(" end")
	out = out[strings.LastIndex(out, "pids=")+len("pids="):]
	var shellPid, childPid int
	if _, err := fmt.Sscanf(out, "%d,%d", &shellPid, &childPid); err != nil {
		t.Fatalf("解析 pid：%q", out)
	}
	_ = h.stop()
	// 被杀的子进程由 init 回收之前仍是僵尸进程，kill(pid, 0) 会成功，需等待片刻。
	deadline := time.Now().Add(10 * time.Second)
	for _, pid := range []int{shellPid, childPid} {
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("Portal 关闭后进程 %d 仍在运行", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// TestShellEarlyInputDoesNotBlockLoop：接入前缓存的输入超过伪终端缓冲、前台进程又不读时，回放不能卡住事件循环。
func TestShellEarlyInputDoesNotBlockLoop(t *testing.T) {
	script := filepath.Join(t.TempDir(), "sleeper")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nstty raw -echo\nexec sleep 100\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := startShell(t, func(c *Config) { c.Shell = script })
	a := h.connected("Alice")
	id := createShell(t, a, 80, 24).GetId()

	// 占住事件循环，让通道的接入排在后面，输入先进缓存。
	release := make(chan struct{})
	h.p.post(func() { <-release })
	time.Sleep(300 * time.Millisecond) // 等 stty 生效
	sh := a.openShell(id)
	chunk := strings.Repeat("x", 16<<10)
	for range 16 {
		sh.send(chunk)
	}
	time.Sleep(200 * time.Millisecond)
	close(release)

	// 接入在事件循环上排在后面（OnOpen 再投递一次）：持续确认循环一直能响应。
	for range 10 {
		done := make(chan struct{})
		h.p.post(func() { close(done) })
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("回放早到输入卡住了事件循环")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
