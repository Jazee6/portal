//go:build !windows

package main

// primeFirewall 只在 Windows 上需要（见 firewall_windows.go）。
func primeFirewall() {}
