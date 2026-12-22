package shell

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSink 收集输出。
type fakeSink struct {
	mu     sync.Mutex
	data   bytes.Buffer
	texts  []string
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

func (f *fakeSink) SendText(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("send failed")
	}
	f.texts = append(f.texts, s)
	return nil
}

func (f *fakeSink) replay() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.texts, ",")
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
		Shell: testShell(),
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
