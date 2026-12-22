package files

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

func kindOf(m fs.FileMode) portalv1.FileKind {
	switch {
	case m.IsRegular():
		return portalv1.FileKind_FILE_KIND_FILE
	case m.IsDir():
		return portalv1.FileKind_FILE_KIND_DIRECTORY
	case m&fs.ModeSymlink != 0:
		return portalv1.FileKind_FILE_KIND_SYMLINK
	}
	return portalv1.FileKind_FILE_KIND_OTHER
}

// unixMode 把 Go 的 FileMode 换算为 Unix 权限位（含 setuid / setgid / sticky）。
func unixMode(m fs.FileMode) uint32 {
	u := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		u |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		u |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		u |= 0o1000
	}
	return u
}

// entry 读取 l 的信息，不跟随符号链接；符号链接另外给出目标以及它是否指向目录。
func (f *FS) entry(l loc, name string) (*portalv1.FileEntry, error) {
	fi, err := l.b.Lstat(l.name)
	if err != nil {
		return nil, err
	}
	e := &portalv1.FileEntry{
		Name: displayName(name), InvalidName: !utf8.ValidString(name), Kind: kindOf(fi.Mode()), ModifiedAtUnixMs: fi.ModTime().UnixMilli(),
	}
	if e.Kind == portalv1.FileKind_FILE_KIND_FILE {
		e.Size = uint64(fi.Size())
	}
	if !f.windows {
		e.Mode = unixMode(fi.Mode())
	}
	if e.Kind == portalv1.FileKind_FILE_KIND_SYMLINK || e.Kind == portalv1.FileKind_FILE_KIND_OTHER {
		// Windows 的目录联接（junction）报告为 irregular，但同样可以读取目标。
		if target, err := l.b.Readlink(l.name); err == nil {
			e.Kind = portalv1.FileKind_FILE_KIND_SYMLINK
			e.LinkTarget = displayName(target)
			// 目标越出 --root 或不存在时视为不指向目录，不影响列表。
			st, err := l.b.Stat(l.name)
			e.LinkToDirectory = err == nil && st.IsDir()
		}
	}
	return e, nil
}

func baseName(v string) string {
	if v == "/" {
		return ""
	}
	return v[strings.LastIndexByte(v, '/')+1:]
}

// List 列出目录，按名字排序。
func (f *FS) List(p string) (*portalv1.FsDirectory, error) {
	l, err := f.resolve(p)
	if err != nil {
		return nil, err
	}
	out := &portalv1.FsDirectory{Path: l.virtual}
	if f.drives && l.virtual == "/" {
		for _, d := range listDrives() {
			out.Entries = append(out.Entries, &portalv1.FileEntry{Name: d, Kind: portalv1.FileKind_FILE_KIND_DIRECTORY})
		}
		return out, nil
	}
	// 打开之前先确认是目录：打开没有写入方的 FIFO 会一直阻塞。
	if st, err := l.b.Stat(l.name); err != nil {
		return nil, err
	} else if !st.IsDir() {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_NOT_A_DIRECTORY, "%s", l.virtual)
	}
	d, err := l.b.Open(l.name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	for _, n := range names {
		// 读取期间被删除的项直接跳过。
		if e, err := f.entry(l.child(n), n); err == nil {
			out.Entries = append(out.Entries, e)
		}
	}
	return out, nil
}

// Stat 返回一项的信息（不跟随符号链接）。
func (f *FS) Stat(p string) (*portalv1.FileEntry, error) {
	l, err := f.resolve(p)
	if err != nil {
		return nil, err
	}
	if f.drives && l.virtual == "/" {
		return &portalv1.FileEntry{Kind: portalv1.FileKind_FILE_KIND_DIRECTORY}, nil
	}
	return f.entry(l, baseName(l.virtual))
}

func protectedError(l loc) error {
	return errorf(portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "%s cannot be modified", l.virtual)
}

// Mkdir 创建目录及缺失的父目录；目录已存在时成功。
func (f *FS) Mkdir(p string) error {
	l, err := f.resolve(p)
	if err != nil {
		return err
	}
	if l.protected {
		return protectedError(l)
	}
	if fi, err := l.b.Lstat(l.name); err == nil {
		if fi.IsDir() {
			return nil
		}
		return errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "%s", l.virtual)
	}
	return l.b.MkdirAll(l.name, 0o755)
}

// Rename 重命名或移动，不覆盖已存在的目标（只改大小写的重命名除外）。
func (f *FS) Rename(from, to string) error {
	a, err := f.resolve(from)
	if err != nil {
		return err
	}
	b, err := f.resolve(to)
	if err != nil {
		return err
	}
	if a.protected {
		return protectedError(a)
	}
	if b.protected {
		return protectedError(b)
	}
	if a.virtual == b.virtual {
		return nil
	}
	src, err := a.b.Lstat(a.name)
	if err != nil {
		return err
	}
	if dst, err := b.b.Lstat(b.name); err == nil && (!os.SameFile(src, dst) || f.listed(b, baseName(a.virtual))) {
		return errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "%s", b.virtual)
	}
	return a.b.Rename(a.name, b.name)
}

// listed 报告 l 所在的目录里是否真有一项叫这个名字（不计 from 这一项）。不区分大小写的文件系统上，
// "a" → "A" 找到的是同一项，目录里却没有 "A"；硬链接则两个名字都在，系统的 rename 会什么都不做还返回成功。
func (f *FS) listed(l loc, from string) bool {
	dir, err := f.resolve(parent(l.virtual))
	if err != nil {
		return false
	}
	d, err := dir.b.Open(dir.name)
	if err != nil {
		return false
	}
	defer func() { _ = d.Close() }()
	names, _ := d.Readdirnames(-1)
	base := baseName(l.virtual)
	return slices.ContainsFunc(names, func(n string) bool {
		return n == base || (n != from && strings.EqualFold(n, base))
	})
}

// Delete 递归删除；遇到错误时继续删除其余各项，返回第一个错误。
func (f *FS) Delete(paths []string) error {
	var first error
	for _, p := range paths {
		if err := f.delete(p); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (f *FS) delete(p string) error {
	l, err := f.resolve(p)
	if err != nil {
		return err
	}
	if l.protected {
		return protectedError(l)
	}
	// RemoveAll 对不存在的路径返回成功。
	if _, err := l.b.Lstat(l.name); err != nil {
		return err
	}
	return l.b.RemoveAll(l.name)
}
