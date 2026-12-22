//go:build !windows

package files

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// 列出 FIFO 要立即报错，不能卡在打开上。
func TestListFIFO(t *testing.T) {
	dir := tempDir(t)
	p := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { _, err := openFS(t, "").List(p); done <- err }()
	select {
	case err := <-done:
		wantCode(t, "列出 FIFO", err, portalv1.ErrorCode_ERROR_CODE_NOT_A_DIRECTORY)
	case <-time.After(3 * time.Second):
		t.Fatal("列出 FIFO 卡住")
	}
}

// 目标是同一文件的硬链接时报已存在；只改大小写仍然可以。
func TestRenameHardLink(t *testing.T) {
	dir := tempDir(t)
	fsys := openFS(t, "")
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	mustWrite(t, a, "x")
	if err := os.Link(a, b); err != nil {
		t.Skip(err)
	}
	wantCode(t, "重命名到硬链接", fsys.Rename(a, b), portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS)
	if err := fsys.Rename(a, filepath.Join(dir, "A")); err != nil {
		t.Fatalf("只改大小写：%v", err)
	}
	if names, _ := os.ReadDir(dir); len(names) != 2 || names[0].Name() != "A" {
		t.Fatalf("目录：%v", names)
	}
}
