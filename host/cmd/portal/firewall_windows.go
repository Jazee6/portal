//go:build windows

package main

import "net"

// firewallProbe 一直保持打开到进程退出（被回收时 socket 会被关闭）。
var firewallProbe *net.UDPConn

// primeFirewall 在启动时监听一次 UDP，让 Windows 防火墙的放行提示在 Host 刚启动、用户还在这台机器前时弹出。
// 否则提示要等第一个人连进来、ICE 开始收包时才出现，点允许之前入站 UDP 被挡住，那次连接会卡住。
// 放行规则按程序记，不按端口，所以随便监听一个端口即可。
func primeFirewall() {
	firewallProbe, _ = net.ListenUDP("udp", &net.UDPAddr{})
}
