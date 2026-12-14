//go:build !windows

package shell

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeSink 收集输出。
type fakeSink struct {
	mu     sync.Mutex
	data   bytes.Buffer
	chunks int
	maxLen int
	closed bool
	fail   bool
	block  chan struct{}
}

func (f *fakeSink) Send(b []byte) error {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("send failed")
	}
	f.data.Write(b)
	f.chunks++
	f.maxLen = max(f.maxLen, len(b))
	return nil
}

func (f *fakeSink) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeSink) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data.String()
}

// tailHas 只检查输出末尾，避免每次复制整个缓冲。
func (f *fakeSink) tailHas(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.data.Bytes()
	return bytes.Contains(b[max(0, len(b)-256):], []byte(s))
}

func (f *fakeSink) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("超时：%s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type events struct {
	mu      sync.Mutex
	changes int
	exits   map[string]int
}

func newManager(t *testing.T) (*Manager, *events) {
	t.Helper()
	ev := &events{exits: map[string]int{}}
	m := NewManager(Options{
		Shell: "/bin/sh",
		OnChange: func() {
			ev.mu.Lock()
			ev.changes++
			ev.mu.Unlock()
		},
		OnExit: func(id string, code int) {
			ev.mu.Lock()
			ev.exits[id] = code
			ev.mu.Unlock()
		},
	})
	t.Cleanup(m.Close)
	return m, ev
}

func (e *events) exit(id string) (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, ok := e.exits[id]
	return c, ok
}

func TestEchoAndReplay(t *testing.T) {
	// Host 自己所在终端的变量不传给 Shell Session。
	t.Setenv("TMUX", "/tmp/tmux-1/default,1,0")
	t.Setenv("ITERM_SESSION_ID", "w0t0p0")
	t.Setenv("LC_TERMINAL", "iTerm2")
	t.Setenv("LC_PORTAL_TEST", "kept")
	m, _ := newManager(t)
	info, err := m.Create("c1", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	if info.Shell != "sh" || info.Cols != 100 || info.Rows != 30 {
		t.Fatalf("info = %+v", info)
	}
	a := &fakeSink{}
	at, err := m.Attach("c1", info.ID, a)
	if err != nil {
		t.Fatal(err)
	}
	at.Write([]byte("echo $TERM-marker\n"))
	eventually(t, "回显", func() bool { return strings.Contains(a.String(), "xterm-256color-marker") })
	at.Write([]byte("echo \"env=[$TMUX|$ITERM_SESSION_ID|$LC_TERMINAL|$COLORTERM|$LC_PORTAL_TEST]\"\n"))
	eventually(t, "环境变量", func() bool { return strings.Contains(a.String(), "env=[|||truecolor|kept]") })

	// 第二个接入者先拿到回放。
	b := &fakeSink{}
	if _, err := m.Attach("c2", info.ID, b); err != nil {
		t.Fatal(err)
	}
	eventually(t, "回放", func() bool { return strings.Contains(b.String(), "xterm-256color-marker") })
	if got := m.List()[0].Attached; got != 2 {
		t.Fatalf("attached = %d", got)
	}
	at.Close()
	at.Close()
	eventually(t, "断开后关闭 sink", a.isClosed)
	if got := m.List()[0].Attached; got != 1 {
		t.Fatalf("attached = %d", got)
	}
}

func TestMinimumSize(t *testing.T) {
	m, _ := newManager(t)
	info, _ := m.Create("c1", 120, 40)
	size := func() (uint16, uint16) { i := m.List()[0]; return i.Cols, i.Rows }

	// 只有接入者的尺寸参与计算：c2 上报了但没有接入。
	_ = m.Resize("c2", info.ID, 60, 20)
	a1, _ := m.Attach("c1", info.ID, &fakeSink{})
	if c, r := size(); c != 120 || r != 40 {
		t.Fatalf("size = %dx%d", c, r)
	}
	a2, _ := m.Attach("c2", info.ID, &fakeSink{})
	if c, r := size(); c != 60 || r != 20 {
		t.Fatalf("size = %dx%d", c, r)
	}
	_ = m.Resize("c2", info.ID, 200, 10)
	if c, r := size(); c != 120 || r != 10 {
		t.Fatalf("size = %dx%d", c, r)
	}
	a2.Close()
	if c, r := size(); c != 120 || r != 40 {
		t.Fatalf("size = %dx%d", c, r)
	}
	// 所有人都断开后保持最后的尺寸。
	a1.Close()
	if c, r := size(); c != 120 || r != 40 {
		t.Fatalf("size = %dx%d", c, r)
	}
	// stty 看到的是 PTY 的实际尺寸。
	sink := &fakeSink{}
	at, _ := m.Attach("c3", info.ID, sink)
	_ = m.Resize("c3", info.ID, 77, 33)
	at.Write([]byte("stty size\n"))
	eventually(t, "stty size", func() bool { return strings.Contains(sink.String(), "33 77") })
	if err := m.Resize("c1", "nope", 1, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestExitAndEnd(t *testing.T) {
	m, ev := newManager(t)
	info, _ := m.Create("c1", 80, 24)
	sink := &fakeSink{}
	at, _ := m.Attach("c1", info.ID, sink)
	at.Write([]byte("echo bye; exit 3\n"))
	eventually(t, "退出", func() bool { _, ok := ev.exit(info.ID); return ok })
	if code, _ := ev.exit(info.ID); code != 3 {
		t.Fatalf("exit code = %d", code)
	}
	eventually(t, "关闭 sink", sink.isClosed)
	if !strings.Contains(sink.String(), "bye") {
		t.Fatalf("退出前的输出丢失：%q", sink.String())
	}
	if len(m.List()) != 0 || m.Exists(info.ID) {
		t.Fatal("会话应已移除")
	}
	if _, err := m.Attach("c1", info.ID, &fakeSink{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}

	// End 连同后台子进程一起结束。
	info2, _ := m.Create("c1", 80, 24)
	s2 := &fakeSink{}
	at2, _ := m.Attach("c1", info2.ID, s2)
	// 用引号拆开标记，命令回显里不会出现 "child=" 与 " end"；$! 后接空格，避免 bash 的历史展开。
	at2.Write([]byte("sleep 300 & echo \"chi\"\"ld=$! e\"\"nd\"\n"))
	eventually(t, "子进程", func() bool { return strings.Contains(s2.String(), " end") })
	var pid int
	out := s2.String()
	_, _ = fmt.Sscanf(out[strings.LastIndex(out, "child=")+len("child="):], "%d", &pid)
	if err := m.End(info2.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "End", func() bool { _, ok := ev.exit(info2.ID); return ok })
	eventually(t, "子进程结束", func() bool { return pid > 0 && syscall.Kill(pid, 0) != nil })
	if err := m.End(info2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// shell 退出时留下的后台作业：普通作业随会话挂断，忽略 SIGHUP 的作业也不会阻塞会话移除。
func TestExitWithBackgroundJobs(t *testing.T) {
	m, ev := newManager(t)
	info, _ := m.Create("c1", 80, 24)
	sink := &fakeSink{}
	at, _ := m.Attach("c1", info.ID, sink)
	// "$! " 后接空格，避免 bash 的历史展开；引号拆开标记，命令回显里不会出现 "pids=" 与 " end"。
	at.Write([]byte("sleep 300 & a=$! ; (trap '' HUP; exec sleep 300) & echo \"pi\"\"ds=$a,$! e\"\"nd\"\n"))
	eventually(t, "后台作业", func() bool { return strings.Contains(sink.String(), " end") })
	var hupPid, ignPid int
	out := sink.String()
	if _, err := fmt.Sscanf(out[strings.LastIndex(out, "pids=")+len("pids="):], "%d,%d", &hupPid, &ignPid); err != nil {
		t.Fatalf("解析 pid：%q", out)
	}
	t.Cleanup(func() { _ = syscall.Kill(ignPid, syscall.SIGKILL) })

	start := time.Now()
	at.Write([]byte("exit 0\n"))
	eventually(t, "退出", func() bool { _, ok := ev.exit(info.ID); return ok })
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("退出后 %v 才移除会话", d)
	}
	eventually(t, "关闭 sink", sink.isClosed)
	if m.Exists(info.ID) {
		t.Fatal("会话应已移除")
	}
	eventually(t, "后台作业挂断", func() bool { return syscall.Kill(hupPid, 0) != nil })
}

func TestLargeReplayIsChunked(t *testing.T) {
	m, _ := newManager(t)
	info, _ := m.Create("c1", 80, 24)
	w := &fakeSink{}
	at, _ := m.Attach("c1", info.ID, w)
	// 约 200 KiB 的有序输出。
	at.Write([]byte("i=0; while [ $i -lt 20000 ]; do echo line$i; i=$((i+1)); done; echo DONE\n"))
	eventually(t, "输出完成", func() bool { return strings.Contains(w.String(), "\nDONE") })

	r := &fakeSink{}
	_, _ = m.Attach("c2", info.ID, r)
	eventually(t, "回放", func() bool { return strings.Contains(r.String(), "\nDONE") })
	if r.maxLen > MaxChunk || r.chunks < 2 {
		t.Fatalf("chunks = %d, max = %d", r.chunks, r.maxLen)
	}
	// 回放与原始输出一致且有序。
	if got, want := r.String(), w.String(); !strings.HasSuffix(want, got) || len(got) < 150<<10 {
		t.Fatalf("回放不一致：len %d / %d", len(got), len(want))
	}
}

func TestSlowSinkIsDropped(t *testing.T) {
	m, _ := newManager(t)
	info, _ := m.Create("c1", 80, 24)
	block := make(chan struct{})
	slow := &fakeSink{block: block}
	fast := &fakeSink{}
	at, _ := m.Attach("c1", info.ID, fast)
	_, _ = m.Attach("c2", info.ID, slow)
	// 约 3 MiB 输出，超过慢接入者的待发送上限（maxPending）。
	at.Write([]byte("i=0; while [ $i -lt 250000 ]; do echo line$i; i=$((i+1)); done; echo DONE\n"))
	eventually(t, "快的接入者不受影响", func() bool { return fast.tailHas("\nDONE") })
	eventually(t, "慢的接入者被移除", func() bool { return m.List()[0].Attached == 1 })
	close(block)
	eventually(t, "慢的接入者被断开", slow.isClosed)
}

func TestFailingSinkIsDetached(t *testing.T) {
	m, _ := newManager(t)
	info, _ := m.Create("c1", 80, 24)
	s := &fakeSink{fail: true}
	at, _ := m.Attach("c1", info.ID, s)
	at.Write([]byte("echo x\n"))
	eventually(t, "发送失败后断开", s.isClosed)
	eventually(t, "接入人数", func() bool { return m.List()[0].Attached == 0 })
}

func TestCloseKillsSessions(t *testing.T) {
	m, ev := newManager(t)
	a, _ := m.Create("c1", 80, 24)
	b, _ := m.Create("c1", 80, 24)
	m.Close()
	for _, id := range []string{a.ID, b.ID} {
		if _, ok := ev.exit(id); !ok {
			t.Fatalf("%s 未结束", id)
		}
	}
	if _, err := m.Create("c1", 80, 24); err == nil {
		t.Fatal("Close 之后不能再创建")
	}
}

func TestLimits(t *testing.T) {
	m, _ := newManager(t)
	var first Info
	for i := range MaxSessions {
		info, err := m.Create("c1", 80, 24)
		if err != nil {
			t.Fatalf("第 %d 个会话：%v", i, err)
		}
		if i == 0 {
			first = info
		}
	}
	if _, err := m.Create("c1", 80, 24); !errors.Is(err, ErrLimit) {
		t.Fatalf("超出会话上限：%v", err)
	}
	for i := range maxAttachments {
		if _, err := m.Attach("c1", first.ID, &fakeSink{}); err != nil {
			t.Fatalf("第 %d 个接入：%v", i, err)
		}
	}
	if _, err := m.Attach("c1", first.ID, &fakeSink{}); !errors.Is(err, ErrLimit) {
		t.Fatalf("超出接入上限：%v", err)
	}
	// 重复 End 只结束一次。
	for range 5 {
		if err := m.End(first.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// shell 已被回收后，发给会话的信号只到原会话留下的进程：PID 号被复用时（这里用一个仍在运行、
// PID 等于 sid 的进程模拟）什么都不发。
func TestSignalSessionAfterReap(t *testing.T) {
	m, _ := newManager(t)
	info, _ := m.Create("c1", 80, 24)
	m.mu.Lock()
	s := m.sessions[info.ID]
	m.mu.Unlock()
	// shell 还在运行：PID 为 sid 的进程存在，reaped 时应视为号已被复用，不发信号。
	signalSession(s.cmd, syscall.SIGKILL, true)
	time.Sleep(100 * time.Millisecond)
	if err := syscall.Kill(s.cmd.Process.Pid, 0); err != nil {
		t.Fatalf("shell 被误杀：%v", err)
	}
}

func TestRing(t *testing.T) {
	r := ring{max: 10}
	r.write([]byte("abc\n"))
	if got := string(r.snapshot()); got != "abc\n" {
		t.Fatalf("got %q", got)
	}
	for i := range 20 {
		r.write([]byte{byte('a' + i)})
	}
	if got := len(r.snapshot()); got != 10 {
		t.Fatalf("len = %d", got)
	}
	r.write([]byte("xx\nyyyy"))
	// 已有丢弃：从第一个换行之后开始。
	if got := string(r.snapshot()); got != "yyyy" {
		t.Fatalf("got %q", got)
	}
	r.write([]byte("0123456789ABCDEF"))
	if got := string(r.snapshot()); got != "6789ABCDEF" {
		t.Fatalf("got %q", got)
	}
}
