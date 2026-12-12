//go:build windows

package main

import (
	"net"
	"time"
)

// firewallProbeFor 是探测用的监听保持多久：放行提示弹出之后关掉也不影响用户点允许。
const firewallProbeFor = time.Minute

// primeFirewall 在启动时监听一个 TCP 端口，让 Windows 防火墙的放行提示在 Host 刚启动、用户还在这台机器前时弹出。
// 否则提示要等第一个人连进来才出现，点允许之前入站 UDP 被挡住，那次连接只能走 TURN 或者卡住。
// UDP 只是绑定端口不会弹提示（要等第一个主动送进来的包）；TCP 在 listen 时就弹。点允许后系统为这个程序
// 同时建 TCP 与 UDP 的放行规则，规则按程序记、不按端口，所以随便监听一个端口即可。
func primeFirewall() {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		return
	}
	time.AfterFunc(firewallProbeFor, func() { _ = l.Close() })
}
