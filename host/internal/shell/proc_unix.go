//go:build !windows

package shell

import (
	"errors"
	"syscall"

	pty "github.com/aymanbagabas/go-pty"
	"golang.org/x/sys/unix"
)

// prepare 在启动前设置进程属性。go-pty 已用 Setsid 让 shell 成为新会话（与进程组）的首进程。
func prepare(*pty.Cmd) {}

// hangup 向整个会话发送 SIGHUP，与关闭终端窗口的效果一致。reaped 见 signalSession。
func hangup(c *pty.Cmd, reaped bool) { signalSession(c, syscall.SIGHUP, reaped) }

// kill 强制结束整个会话，不留下子进程。
func kill(c *pty.Cmd, reaped bool) { signalSession(c, syscall.SIGKILL, reaped) }

// signalSession 向 shell 的进程组以及同一会话内的其他进程发送 sig。
// 开启作业控制的 shell（如 dash）会把后台作业放进独立的进程组，只发给进程组会漏掉它们。
//
// reaped 表示 shell 已被 Wait 回收，它的 PID（也是会话号 sid）可能已被复用：
// 这时不再发给进程组 -sid，只发给会话号为 sid、PID 不是 sid 的进程（原会话留下的作业）；
// 如果 PID 为 sid 的进程又存在了，说明号已被复用，什么都不发。
func signalSession(c *pty.Cmd, sig syscall.Signal, reaped bool) {
	if c.Process == nil || c.Process.Pid <= 0 {
		return
	}
	sid := c.Process.Pid
	if !reaped {
		if err := syscall.Kill(-sid, sig); err != nil {
			_ = c.Process.Signal(sig)
		}
	} else if err := syscall.Kill(sid, 0); err == nil || errors.Is(err, syscall.EPERM) {
		return
	}
	for _, pid := range allPids() {
		if pid > 0 && pid != sid {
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
