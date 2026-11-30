//go:build !windows && !linux && !darwin

package shell

// allPids 在其他平台上不枚举进程，只能结束 shell 的进程组。
func allPids() []int { return nil }
