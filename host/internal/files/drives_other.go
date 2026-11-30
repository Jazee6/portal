//go:build !windows

package files

func listDrives() []string { return nil }
