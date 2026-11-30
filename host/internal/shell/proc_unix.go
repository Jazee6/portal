//go:build !windows

package shell

import (
	"syscall"

	pty "github.com/aymanbagabas/go-pty"
	"golang.org/x/sys/unix"
)

// prepare 在启动前设置进程属性。go-pty 已用 Setsid 让 shell 成为新会话（与进程组）的首进程。
func prepare(*pty.Cmd) {}

// hangup 向整个会话发送 SIGHUP，与关闭终端窗口的效果一致。
func hangup(c *pty.Cmd) { signalSession(c, syscall.SIGHUP) }

// kill 强制结束整个会话，不留下子进程。
func kill(c *pty.Cmd) { signalSession(c, syscall.SIGKILL) }

// signalSession 向 shell 的进程组以及同一会话内的其他进程发送 sig。
// 开启作业控制的 shell（如 dash）会把后台作业放进独立的进程组，只发给进程组会漏掉它们。
func signalSession(c *pty.Cmd, sig syscall.Signal) {
	if c.Process == nil {
		return
	}
	sid := c.Process.Pid
	if err := syscall.Kill(-sid, sig); err != nil {
		_ = c.Process.Signal(sig)
	}
	for _, pid := range allPids() {
		if pid != sid {
			if s, err := unix.Getsid(pid); err == nil && s == sid {
				_ = syscall.Kill(pid, sig)
			}
		}
	}
}

// releaseSlave 关闭 Host 持有的 slave 端，使 master 在 shell 退出、剩余输出读完后返回 EOF。
func releaseSlave(p pty.Pty) bool {
	u, ok := p.(pty.UnixPty)
	if !ok {
		return false
	}
	_ = u.Slave().Close()
	return true
}
