// Package files 实现 Files：fs RPC（list / stat / mkdir / rename / delete）、上传与下载、目录打包。
//
// 路径一律是以 "/" 开头的虚拟路径（见 proto/portal/v1/fs.proto）：
//   - 未指定 --root：Unix 上即绝对路径；Windows 上 "/" 列出所有盘符，"/C:/Users" 对应 C:\Users。
//   - 指定 --root：经 os.Root 访问，规范化之后的路径与符号链接都不能越出根目录。
package files

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// backend 是 *os.Root 与 osBackend 共有的操作。
type backend interface {
	Lstat(name string) (fs.FileInfo, error)
	Stat(name string) (fs.FileInfo, error)
	Readlink(name string) (string, error)
	Open(name string) (*os.File, error)
	OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error)
	MkdirAll(name string, perm fs.FileMode) error
	Rename(oldname, newname string) error
	Remove(name string) error
	RemoveAll(name string) error
}

// osBackend 直接访问本机文件系统，名字是绝对路径。
type osBackend struct{}

func (osBackend) Lstat(n string) (fs.FileInfo, error)    { return os.Lstat(n) }
func (osBackend) Stat(n string) (fs.FileInfo, error)     { return os.Stat(n) }
func (osBackend) Readlink(n string) (string, error)      { return os.Readlink(n) }
func (osBackend) Open(n string) (*os.File, error)        { return os.Open(n) }
func (osBackend) MkdirAll(n string, p fs.FileMode) error { return os.MkdirAll(n, p) }
func (osBackend) Rename(a, b string) error               { return os.Rename(a, b) }
func (osBackend) Remove(n string) error                  { return os.Remove(n) }
func (osBackend) RemoveAll(n string) error               { return os.RemoveAll(n) }
func (osBackend) OpenFile(n string, f int, p fs.FileMode) (*os.File, error) {
	return os.OpenFile(n, f, p)
}

// FS 把虚拟路径映射到本机文件系统。可从多个 goroutine 同时使用。
type FS struct {
	root *os.Root
	// windows 表示按 Windows 的规则校验名字（不允许反斜杠和冒号）。
	windows bool
	// drives 表示虚拟根列出盘符（Windows 且未指定 --root）。
	drives bool
}

// Open 创建 FS。root 为空表示不限定目录。
func Open(root string) (*FS, error) {
	win := runtime.GOOS == "windows"
	if root == "" {
		return &FS{windows: win, drives: win}, nil
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	return &FS{root: r, windows: win}, nil
}

// Close 释放 --root 打开的目录。
func (f *FS) Close() error {
	if f.root != nil {
		return f.root.Close()
	}
	return nil
}

// Clean 规范化虚拟路径：必须以 "/" 开头，不能含 NUL；windows 为 true 时不能含反斜杠。
func Clean(p string, windows bool) (string, error) {
	if !strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) || (windows && strings.ContainsRune(p, '\\')) {
		return "", errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "invalid path %q", p)
	}
	return path.Clean(p), nil
}

// WindowsPath 把未指定 --root 时的虚拟路径映射为 Windows 路径："/" 为 ""（盘符列表），
// "/c:" 为 `C:\`，"/C:/a/b" 为 `C:\a\b`。v 须已经过 Clean。
func WindowsPath(v string) (string, error) {
	if v == "/" {
		return "", nil
	}
	drive, rest, _ := strings.Cut(v[1:], "/")
	if len(drive) != 2 || drive[1] != ':' || !isLetter(drive[0]) || strings.ContainsRune(rest, ':') {
		return "", errorf(portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "invalid drive path %q", v)
	}
	for name := range strings.SplitSeq(rest, "/") {
		if reservedName(name) {
			return "", errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "reserved name %q", name)
		}
	}
	return strings.ToUpper(drive) + `\` + strings.ReplaceAll(rest, "/", `\`), nil
}

// reservedName 报告 name 是否是 Windows 的保留设备名（CON、NUL、COM1……，带扩展名或尾随空格也算）：
// 打开它们访问的是设备而不是文件。指定 --root 时 os.Root 已经拒绝。
func reservedName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, p := range []string{"COM", "LPT"} {
		switch rest, ok := strings.CutPrefix(base, p); {
		case !ok:
		case len(rest) == 1 && rest[0] >= '1' && rest[0] <= '9', rest == "¹", rest == "²", rest == "³":
			return true
		}
	}
	return false
}

func isLetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

// loc 是解析后的位置。
type loc struct {
	virtual string
	name    string // backend 中的名字；盘符列表时为空
	b       backend
	// protected 表示虚拟根或盘符根：不能修改、删除或上传到这里。
	protected bool
}

func (f *FS) resolve(p string) (loc, error) {
	v, err := Clean(p, f.windows)
	if err != nil {
		return loc{}, err
	}
	switch {
	case f.root != nil:
		// 冒号在 Windows 上会访问备用数据流。
		if f.windows && strings.ContainsRune(v, ':') {
			return loc{}, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "invalid path %q", v)
		}
		name := "."
		if v != "/" {
			name = filepath.FromSlash(v[1:])
		}
		return loc{virtual: v, name: name, b: f.root, protected: v == "/"}, nil
	case f.drives:
		name, err := WindowsPath(v)
		if err != nil {
			return loc{}, err
		}
		return loc{virtual: v, name: name, b: osBackend{}, protected: v == "/" || strings.Count(v, "/") == 1}, nil
	default:
		return loc{virtual: v, name: filepath.FromSlash(v), b: osBackend{}, protected: v == "/"}, nil
	}
}

// child 返回目录 l 之下名为 name 的位置。
func (l loc) child(name string) loc {
	return loc{virtual: path.Join(l.virtual, name), name: filepath.Join(l.name, name), b: l.b}
}

// parent 返回上一级目录的虚拟路径。
func parent(v string) string { return path.Dir(v) }
