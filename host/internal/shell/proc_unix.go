//go:build !windows

package shell

import (
	"syscall"

	pty "github.com/aymanbagabas/go-pty"
)

// prepare 在启动前设置进程属性。go-pty 已用 Setsid 让 shell 成为新会话（与进程组）的首进程。
func prepare(*pty.Cmd) {}

// hangup 向整个进程组发送 SIGHUP，与关闭终端窗口的效果一致。
func hangup(c *pty.Cmd) { signalGroup(c, syscall.SIGHUP) }

// kill 强制结束整个进程组，不留下子进程。
func kill(c *pty.Cmd) { signalGroup(c, syscall.SIGKILL) }

func signalGroup(c *pty.Cmd, sig syscall.Signal) {
	if c.Process == nil {
		return
	}
	if err := syscall.Kill(-c.Process.Pid, sig); err != nil {
		_ = c.Process.Signal(sig)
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
