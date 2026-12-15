package shell

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// cmd.exe 在 ConPTY 里运行：回车用 \r\n。
func testShell() string {
	if c := os.Getenv("ComSpec"); c != "" {
		return c
	}
	return filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
}

// 输出与退出码经 ConPTY 往返；会话退出后被移除，sink 被关闭。
func TestConPTYEchoAndExit(t *testing.T) {
	m, ev := newManager(t)
	info, err := m.Create("c1", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	sink := &fakeSink{}
	at, err := m.Attach("c1", info.ID, sink)
	if err != nil {
		t.Fatal(err)
	}
	// ^ 是 cmd 的转义符：命令回显里是 "po^rtal-ok"，只有真正的输出才是 "portal-ok"。
	at.Write([]byte("echo po^rtal-ok\r\n"))
	eventually(t, "回显", func() bool { return strings.Contains(sink.String(), "portal-ok") })
	at.Write([]byte("exit 3\r\n"))
	eventually(t, "退出", func() bool { _, ok := ev.exit(info.ID); return ok })
	if code, _ := ev.exit(info.ID); code != 3 {
		t.Fatalf("exit code = %d", code)
	}
	eventually(t, "关闭 sink", sink.isClosed)
	if m.Exists(info.ID) {
		t.Fatal("会话应已移除")
	}
}

// 退出过程中并发 Resize：不能在 ConPTY 关闭后再调整它（关后使用），会话移除后返回 ErrNotFound。
func TestConPTYResizeDuringExit(t *testing.T) {
	m, ev := newManager(t)
	info, err := m.Create("c1", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	at, err := m.Attach("c1", info.ID, &fakeSink{})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := uint32(0); ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := m.Resize("c1", info.ID, 60+i%40, 20+i%10); errors.Is(err, ErrNotFound) {
				return
			}
		}
	})
	at.Write([]byte("exit 0\r\n"))
	eventually(t, "退出", func() bool { _, ok := ev.exit(info.ID); return ok })
	close(stop)
	wg.Wait()
	if err := m.Resize("c1", info.ID, 100, 30); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// End 结束会话；Close 之后不能再创建。
func TestConPTYEndAndClose(t *testing.T) {
	m, ev := newManager(t)
	info, err := m.Create("c1", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.End(info.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "End", func() bool { _, ok := ev.exit(info.ID); return ok })
	if _, err := m.Create("c1", 80, 24); err != nil {
		t.Fatal(err)
	}
	m.Close()
	eventually(t, "Close 后会话移除", func() bool { return len(m.List()) == 0 })
	if _, err := m.Create("c1", 80, 24); err == nil {
		t.Fatal("Close 后仍能创建会话")
	}
}
