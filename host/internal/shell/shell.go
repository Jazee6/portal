// Package shell 管理 Shell Session：PTY、1 MiB 回滚缓冲、接入者与终端尺寸。
//
// Shell Session 归 Portal 所有：接入者断开后会话继续运行，Manager.Close 时全部结束。
// Manager 自带锁，可从任意 goroutine 调用；回调（OnChange、OnExit）在锁外调用。
package shell

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pty "github.com/aymanbagabas/go-pty"
)

const (
	// ScrollbackSize 是每个 Shell Session 保留的回滚缓冲大小。
	ScrollbackSize = 1 << 20
	// MaxChunk 是单条 DataChannel 消息的上限（Firefox、Safari 对消息大小有限制）。
	MaxChunk = 16 << 10
	// maxPending 是每个接入者待发送字节数的上限：一次完整回放再加 1 MiB 实时输出。
	maxPending = ScrollbackSize + 1<<20

	// MaxSessions 是同时存在的 Shell Session 上限，maxAttachments 是每个会话的接入数上限（每个都占 PTY、进程或回放缓冲）。
	MaxSessions    = 32
	maxAttachments = 16

	maxCols, maxRows = 1000, 500
	defaultCols      = 80
	defaultRows      = 24
)

// ReplayPrefix 后接字节数，是接入后先发的一条文本消息：随后这么多字节以前已经发给过某个接入者。
// 回放里的查询序列（设备属性、光标位置……）那时已经应答过，Controller 不能让终端再答一次。
const ReplayPrefix = "replay:"

// ErrNotFound 表示 Shell Session 不存在或已结束。
var ErrNotFound = errors.New("shell: session not found")

// ErrLimit 表示 Shell Session 或接入数已达上限。
var ErrLimit = errors.New("shell: too many sessions or attachments")

// Detect 返回默认 shell 的路径：$SHELL，其次 sh；Windows 上依次尝试 pwsh、powershell、cmd。
func Detect() (string, bool) {
	candidates := []string{os.Getenv("SHELL"), "sh"}
	if runtime.GOOS == "windows" {
		candidates = []string{"pwsh", "powershell", "cmd"}
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p, true
		}
	}
	return "", false
}

// Name 返回 shell 的显示名，如 "zsh"、"pwsh"。
func Name(path string) string {
	base := filepath.Base(path)
	if runtime.GOOS == "windows" {
		base = strings.TrimSuffix(strings.ToLower(base), ".exe")
	}
	return base
}

// Sink 是一个接入者的输出通道。Send 可以阻塞（背压）；Close 后不再调用 Send。
type Sink interface {
	Send([]byte) error
	SendText(string) error
	Close() error
}

// Info 是 Shell Session 的快照。
type Info struct {
	ID         string
	Shell      string
	CreatedAt  time.Time
	Cols, Rows uint16
	Attached   int
}

// Options 配置 Manager。
type Options struct {
	// Shell 是 shell 的路径，见 Detect。
	Shell string
	// OnChange 在会话列表、接入人数或终端尺寸变化时调用。
	OnChange func()
	// OnExit 在 shell 进程退出时调用（先于对应的 OnChange）。
	OnExit func(id string, code int)
}

// Manager 管理一个 Portal 的全部 Shell Session。
type Manager struct {
	opts Options

	mu       sync.Mutex
	sessions map[string]*session
	order    []string
	closed   bool
}

// NewManager 创建 Manager。
func NewManager(opts Options) *Manager {
	if opts.OnChange == nil {
		opts.OnChange = func() {}
	}
	if opts.OnExit == nil {
		opts.OnExit = func(string, int) {}
	}
	return &Manager{opts: opts, sessions: map[string]*session{}}
}

type size struct{ cols, rows uint16 }

type session struct {
	m       *Manager
	id      string
	shell   string
	created time.Time
	pty     pty.Pty
	cmd     *pty.Cmd
	writeMu sync.Mutex
	// readDone 在读取 PTY 的 goroutine 结束时关闭。
	readDone chan struct{}
	// exited 在 shell 进程退出、会话从 Manager 中移除后关闭。
	exited chan struct{}
	// reaped 在 cmd.Wait 回收 shell 进程之后为真：之后它的 PID 可能被别的进程复用，见 signalSession。
	reaped atomic.Bool
	// ending 保证 End 只启动一次 terminate。
	ending atomic.Bool

	// 以下由 Manager.mu 保护。
	scroll ring
	// unseen 是没有接入者期间的输出字节数：从未发给任何人，接入时不算重放（其中的查询还等着终端应答）。
	unseen  int
	atts    []*attachment
	sizes   map[string]size // controllerId → 上报的尺寸
	current size
	// ptyClosed：PTY 已关闭（Windows 上 HPCON 已释放），不能再 Resize。
	ptyClosed bool
}

func clampSize(cols, rows uint32) size {
	return size{uint16(min(cols, maxCols)), uint16(min(rows, maxRows))}
}

func (s size) valid() bool { return s.cols > 0 && s.rows > 0 }

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// hostTerminalEnv 是描述 Host 自己所在终端的变量。Shell Session 运行在网页端的 xterm.js 里，
// 继承这些会让 tmux 拒绝嵌套、tmux 命令作用到 Host 的 tmux 上，或让程序输出 xterm.js 不认识的序列。
var hostTerminalEnv = []string{
	"TERM", "COLORTERM", "TMUX", "TMUX_PANE", "STY", "TERM_PROGRAM", "TERM_PROGRAM_VERSION", "TERM_SESSION_ID",
	"LC_TERMINAL", "LC_TERMINAL_VERSION", "VTE_VERSION", "WINDOWID", "WT_SESSION", "WT_PROFILE_ID",
}

var hostTerminalPrefixes = []string{"ITERM_", "KITTY_", "WEZTERM_", "TMUX_", "TERM_PROGRAM_"}

func environ() []string {
	return append(withoutHostTerminal(os.Environ(), runtime.GOOS == "windows"), "TERM=xterm-256color", "COLORTERM=truecolor")
}

// withoutHostTerminal 去掉描述 Host 终端的变量。Windows 的环境变量名不分大小写。
func withoutHostTerminal(env []string, windows bool) []string {
	return slices.DeleteFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		if windows {
			name = strings.ToUpper(name)
		}
		if slices.Contains(hostTerminalEnv, name) {
			return true
		}
		return slices.ContainsFunc(hostTerminalPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
	})
}

// Create 启动一个新的 Shell Session；cols / rows 是创建者的终端尺寸。
func (m *Manager) Create(controllerID string, cols, rows uint32) (Info, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Info{}, errors.New("shell: manager closed")
	}
	if len(m.sessions) >= MaxSessions {
		m.mu.Unlock()
		return Info{}, ErrLimit
	}
	m.mu.Unlock()

	initial := clampSize(cols, rows)
	if !initial.valid() {
		initial = size{defaultCols, defaultRows}
	}
	p, err := pty.New()
	if err != nil {
		return Info{}, err
	}
	if err := p.Resize(int(initial.cols), int(initial.rows)); err != nil {
		_ = p.Close()
		return Info{}, err
	}
	cmd := p.Command(m.opts.Shell)
	cmd.Env = environ()
	prepare(cmd)
	if err := cmd.Start(); err != nil {
		_ = p.Close()
		return Info{}, err
	}
	s := &session{
		m: m, id: newID(), shell: Name(m.opts.Shell), created: time.Now(),
		pty: p, cmd: cmd, readDone: make(chan struct{}), exited: make(chan struct{}),
		scroll: ring{max: ScrollbackSize}, sizes: map[string]size{controllerID: initial}, current: initial,
	}
	m.mu.Lock()
	if m.closed || len(m.sessions) >= MaxSessions {
		closed := m.closed
		m.mu.Unlock()
		kill(cmd, false)
		_ = cmd.Wait()
		_ = p.Close()
		if !closed {
			return Info{}, ErrLimit
		}
		return Info{}, errors.New("shell: manager closed")
	}
	m.sessions[s.id] = s
	m.order = append(m.order, s.id)
	info := s.info()
	m.mu.Unlock()

	go s.read()
	go s.wait()
	m.opts.OnChange()
	return info, nil
}

// info 需持有 m.mu。
func (s *session) info() Info {
	return Info{ID: s.id, Shell: s.shell, CreatedAt: s.created, Cols: s.current.cols, Rows: s.current.rows, Attached: len(s.atts)}
}

// List 按创建顺序返回所有 Shell Session。
func (m *Manager) List() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Info, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.sessions[id].info())
	}
	return out
}

// Exists 报告 Shell Session 是否存在。
func (m *Manager) Exists(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.sessions[id]
	return ok
}

// End 结束 Shell Session（连同其子进程）。会话在进程退出后经 OnExit 移除。
func (m *Manager) End(id string) error {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	if s.ending.CompareAndSwap(false, true) {
		go s.terminate()
	}
	return nil
}

// terminate 先礼貌地挂断，等待至多 2 秒后强制结束会话内余下的进程（包括忽略 SIGHUP 的后台作业）。
func (s *session) terminate() {
	hangup(s.cmd, s.reaped.Load())
	select {
	case <-s.exited:
	case <-time.After(2 * time.Second):
	}
	kill(s.cmd, s.reaped.Load())
}

// Resize 记录 controllerID 的终端尺寸，并按所有接入者的最小值调整 PTY。
func (m *Manager) Resize(controllerID, id string, cols, rows uint32) error {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	if sz := clampSize(cols, rows); sz.valid() {
		s.sizes[controllerID] = sz
	}
	changed := s.applySize()
	m.mu.Unlock()
	if changed {
		m.opts.OnChange()
	}
	return nil
}

// applySize 按接入者中最小的尺寸调整 PTY，返回尺寸是否变化。需持有 m.mu。
// 没有接入者（或接入者都未上报尺寸）时保持原尺寸。
func (s *session) applySize() bool {
	var next size
	for _, a := range s.atts {
		sz, ok := s.sizes[a.controllerID]
		if !ok {
			continue
		}
		if !next.valid() {
			next = sz
			continue
		}
		next = size{min(next.cols, sz.cols), min(next.rows, sz.rows)}
	}
	if !next.valid() || next == s.current || s.ptyClosed {
		return false
	}
	s.current = next
	_ = s.pty.Resize(int(next.cols), int(next.rows))
	return true
}

// Attachment 是一个接入者与 Shell Session 的连接。
type Attachment struct {
	a *attachment
}

type attachment struct {
	s            *session
	controllerID string
	sink         Sink
	wake         chan struct{}
	// replay 是最先发送的内容里重放的字节数，见 ReplayPrefix。
	replay int

	// 以下由 Manager.mu 保护。pending 是待发送的输出，小块读取在这里合并。
	pending []byte
	closed  bool
}

// enqueue 追加待发送的输出，超过上限返回 false。需持有 m.mu。
func (a *attachment) enqueue(b []byte) bool {
	if len(a.pending)+len(b) > maxPending {
		return false
	}
	a.pending = append(a.pending, b...)
	a.notify()
	return true
}

func (a *attachment) notify() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Attach 把 sink 接入 Shell Session：先回放回滚缓冲，再转发实时输出。
// 回放与实时输出在同一把锁下衔接，不会丢失也不会重复。
func (m *Manager) Attach(controllerID, id string, sink Sink) (*Attachment, error) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if !ok || s.ptyClosed {
		m.mu.Unlock()
		return nil, ErrNotFound
	}
	if len(s.atts) >= maxAttachments {
		m.mu.Unlock()
		return nil, ErrLimit
	}
	a := &attachment{s: s, controllerID: controllerID, sink: sink, wake: make(chan struct{}, 1)}
	snap := s.scroll.snapshot()
	a.replay = max(0, len(snap)-s.unseen)
	s.unseen = 0
	a.enqueue(snap)
	s.atts = append(s.atts, a)
	s.applySize()
	m.mu.Unlock()

	go a.write()
	m.opts.OnChange()
	return &Attachment{a}, nil
}

// write 每次取出至多 MaxChunk 字节发送；接入关闭且待发送内容发完后关闭 sink。
func (a *attachment) write() {
	m := a.s.m
	defer func() { _ = a.sink.Close() }()
	if a.replay > 0 && a.sink.SendText(ReplayPrefix+strconv.Itoa(a.replay)) != nil {
		m.detach(a, false)
		return
	}
	for {
		m.mu.Lock()
		if len(a.pending) == 0 {
			closed := a.closed
			m.mu.Unlock()
			if closed {
				return
			}
			<-a.wake
			continue
		}
		n := min(len(a.pending), MaxChunk)
		b := append([]byte(nil), a.pending[:n]...)
		a.pending = a.pending[n:]
		if len(a.pending) == 0 {
			a.pending = nil
		}
		m.mu.Unlock()
		if a.sink.Send(b) != nil {
			m.detach(a, false)
			return
		}
	}
}

// Write 把输入写入 Shell Session。
func (at *Attachment) Write(b []byte) {
	s := at.a.s
	s.m.mu.Lock()
	closed := at.a.closed || s.ptyClosed
	s.m.mu.Unlock()
	if closed {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = s.pty.Write(b)
}

// Close 断开接入，Shell Session 继续运行。可重复调用。
func (at *Attachment) Close() { at.a.s.m.detach(at.a, false) }

// detach 移除接入者，写 goroutine 随后关闭 sink。drain 为 true 时先发完待发送的输出。
func (m *Manager) detach(a *attachment, drain bool) {
	m.mu.Lock()
	if a.closed {
		m.mu.Unlock()
		return
	}
	a.closed = true
	if !drain {
		a.pending = nil
	}
	a.notify()
	s := a.s
	s.atts = slices.DeleteFunc(s.atts, func(x *attachment) bool { return x == a })
	if !slices.ContainsFunc(s.atts, func(x *attachment) bool { return x.controllerID == a.controllerID }) {
		delete(s.sizes, a.controllerID)
	}
	_, live := m.sessions[s.id]
	if live {
		s.applySize()
	}
	m.mu.Unlock()
	if live {
		m.opts.OnChange()
	}
}

// DetachController 断开某个 Controller 的全部接入，并忘记它上报的尺寸
// （Controller 离开或被降为 View 时调用）。
func (m *Manager) DetachController(controllerID string) {
	m.mu.Lock()
	var list []*attachment
	for _, s := range m.sessions {
		delete(s.sizes, controllerID)
		for _, a := range s.atts {
			if a.controllerID == controllerID {
				list = append(list, a)
			}
		}
	}
	m.mu.Unlock()
	for _, a := range list {
		m.detach(a, false)
	}
}

// read 把 PTY 输出写入回滚缓冲并分发给接入者。慢的接入者不会阻塞读取：
// 待发送内容超过上限时只断开它自己，重新接入时会拿到回放。
func (s *session) read() {
	defer close(s.readDone)
	buf := make([]byte, MaxChunk)
	for {
		n, err := s.pty.Read(buf)
		if n > 0 {
			b := buf[:n]
			var slow []*attachment
			s.m.mu.Lock()
			s.scroll.write(b)
			if len(s.atts) == 0 {
				s.unseen = min(s.unseen+n, ScrollbackSize)
			}
			for _, a := range s.atts {
				if !a.enqueue(b) {
					slow = append(slow, a)
				}
			}
			s.m.mu.Unlock()
			for _, a := range slow {
				s.m.detach(a, false)
			}
		}
		if err != nil {
			return
		}
	}
}

// wait 等待 shell 退出，排空剩余输出后移除会话。
func (s *session) wait() {
	err := s.cmd.Wait()
	s.reaped.Store(true)
	code := 0
	if s.cmd.ProcessState != nil {
		code = s.cmd.ProcessState.ExitCode()
	} else if err != nil {
		code = -1
	}
	// 终端随 shell 一起关闭：挂断留在会话里的后台作业，与关闭终端窗口的效果一致。
	hangup(s.cmd, true)
	// 放开 Host 持有的 slave 端，读取方读完剩余输出后即结束。
	if releaseSlave(s.pty) {
		select {
		case <-s.readDone:
		case <-time.After(500 * time.Millisecond):
		}
	}
	// 先标记再关闭：关闭之后、会话移除之前（最多 1 秒）的 Resize、Attach、Write 不再碰已释放的 PTY。
	s.m.mu.Lock()
	s.ptyClosed = true
	s.m.mu.Unlock()
	_ = s.pty.Close()
	// 忽略 SIGHUP 的后台作业仍持有 slave 时读取不会结束，不能让它拖住会话的移除；
	// 读取方在这些进程退出后自行结束。
	select {
	case <-s.readDone:
	case <-time.After(time.Second):
	}

	m := s.m
	m.mu.Lock()
	delete(m.sessions, s.id)
	m.order = slices.DeleteFunc(m.order, func(x string) bool { return x == s.id })
	atts := slices.Clone(s.atts)
	m.mu.Unlock()
	// 已排队的输出照常发完，然后关闭通道。
	for _, a := range atts {
		m.detach(a, true)
	}
	close(s.exited)
	m.opts.OnExit(s.id, code)
	m.opts.OnChange()
}

// Close 结束所有 Shell Session 并等待进程退出（Portal 关闭时调用）。之后 Create 会失败。
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	list := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range list {
		wg.Go(func() {
			hangup(s.cmd, s.reaped.Load())
			select {
			case <-s.exited:
			case <-time.After(500 * time.Millisecond):
			}
			// 不留下任何进程，包括忽略 SIGHUP 的后台作业。
			kill(s.cmd, s.reaped.Load())
			select {
			case <-s.exited:
			case <-time.After(2 * time.Second):
			}
		})
	}
	wg.Wait()
}

// ring 是保留最近 max 字节的缓冲。底层容量为 2*max，写满时整体前移一次，摊还开销为常数。
type ring struct {
	max int
	buf []byte
	// dropped 表示更早的输出已被丢弃。
	dropped bool
}

func (r *ring) write(b []byte) {
	if r.buf == nil {
		r.buf = make([]byte, 0, 2*r.max)
	}
	if len(b) >= r.max {
		r.buf = append(r.buf[:0], b[len(b)-r.max:]...)
		r.dropped = true
		return
	}
	if len(r.buf)+len(b) > cap(r.buf) {
		keep := r.max - len(b)
		r.buf = r.buf[:copy(r.buf, r.buf[len(r.buf)-keep:])]
		r.dropped = true
	}
	r.buf = append(r.buf, b...)
}

// snapshot 返回最近 max 字节的副本。更早的输出已被丢弃时从第一个换行之后开始，
// 避免回放从半个转义序列或半个 UTF-8 字符开始。
func (r *ring) snapshot() []byte {
	b, dropped := r.buf, r.dropped
	if len(b) > r.max {
		b, dropped = b[len(b)-r.max:], true
	}
	if dropped {
		if i := bytes.IndexByte(b[:min(len(b), 64<<10)], '\n'); i >= 0 {
			b = b[i+1:]
		} else {
			// 很长的一行：至少不从 UTF-8 字符中间开始（一个字符最多 3 个后续字节）。
			for range 3 {
				if len(b) > 0 && b[0]&0xC0 == 0x80 {
					b = b[1:]
				}
			}
		}
	}
	return append([]byte(nil), b...)
}
