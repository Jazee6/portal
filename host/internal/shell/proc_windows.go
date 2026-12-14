//go:build windows

package shell

import pty "github.com/aymanbagabas/go-pty"

func prepare(*pty.Cmd) {}

// hangup 在 Windows 上没有对应的信号，直接结束进程（ConPTY 关闭时其余控制台进程随之结束）。
// Windows 经进程句柄结束进程，句柄不会指向复用了 PID 的进程，所以不需要 reaped。
func hangup(c *pty.Cmd, reaped bool) { kill(c, reaped) }

func kill(c *pty.Cmd, _ bool) {
	if c.Process != nil {
		_ = c.Process.Kill()
	}
}

// releaseSlave 在 Windows 上不适用：ConPTY 关闭后读取方才结束。
func releaseSlave(pty.Pty) bool { return false }
