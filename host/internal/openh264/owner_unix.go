//go:build unix

package openh264

import (
	"errors"
	"os"
	"syscall"
)

// checkOwner 确认 fi 属于当前用户。
func checkOwner(fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(st.Uid) != os.Getuid() {
		return errors.New("not owned by the current user")
	}
	return nil
}
