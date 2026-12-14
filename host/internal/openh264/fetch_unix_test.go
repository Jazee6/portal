//go:build unix

package openh264

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestEnsureTightensCacheDir(t *testing.T) {
	b, _, z := fakeBinary(t)
	var hits atomic.Int32
	srv := serve(t, z, &hits)
	dir := filepath.Join(t.TempDir(), "openh264")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path, err := ensure(context.Background(), srv.Client(), srv.URL+"/", dir, b)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("library mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestEnsureRejectsSymlinkedDir(t *testing.T) {
	b, _, z := fakeBinary(t)
	var hits atomic.Int32
	srv := serve(t, z, &hits)
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "openh264")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ensure(context.Background(), srv.Client(), srv.URL+"/", link, b); err == nil {
		t.Fatal("symlinked cache dir accepted")
	}
	if hits.Load() != 0 {
		t.Fatal("downloaded into a symlinked dir")
	}
}

func TestEnsureReplacesSymlinkedLibrary(t *testing.T) {
	b, lib, z := fakeBinary(t)
	var hits atomic.Int32
	srv := serve(t, z, &hits)
	root := t.TempDir()
	// 链接指向一份内容正确的库：也不能用，换成目录里的普通文件，且不改动链接目标。
	target := filepath.Join(root, "elsewhere")
	if err := os.WriteFile(target, lib, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "openh264")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, b.name)); err != nil {
		t.Fatal(err)
	}
	path, err := ensure(context.Background(), srv.Client(), srv.URL+"/", dir, b)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want a fresh download", hits.Load())
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("library is not a regular file: %v %v", fi, err)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o644 {
		t.Errorf("symlink target mode changed to %v", fi.Mode().Perm())
	}
}
