package files

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// fakeSink 记录发送的消息。
type fakeSink struct {
	mu     sync.Mutex
	msgs   [][]byte
	closed chan struct{}
	once   sync.Once
}

func newSink() *fakeSink { return &fakeSink{closed: make(chan struct{})} }

func (s *fakeSink) Send(b []byte) error {
	select {
	case <-s.closed:
		return errors.New("closed")
	default:
	}
	s.mu.Lock()
	s.msgs = append(s.msgs, append([]byte(nil), b...))
	s.mu.Unlock()
	return nil
}

func (s *fakeSink) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *fakeSink) waitClosed(t *testing.T, what string) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		t.Fatalf("通道没有关闭：%s", what)
	}
}

func (s *fakeSink) bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Join(s.msgs, nil)
}

func code(err error) portalv1.ErrorCode { return Code(err) }

func wantCode(t *testing.T, what string, err error, want portalv1.ErrorCode) {
	t.Helper()
	if got := Code(err); got != want {
		t.Fatalf("%s：错误码 %v，期望 %v（%v）", what, got, want, err)
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tempDir 返回解析过符号链接的临时目录（macOS 的 /var 是指向 /private/var 的链接）。
func tempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func openFS(t *testing.T, root string) *FS {
	t.Helper()
	f, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{"/": "/", "/a/../b/": "/b", "/../..": "/", "//a//b": "/a/b"} {
		if got, err := Clean(in, false); err != nil || got != want {
			t.Errorf("Clean(%q) = %q, %v；期望 %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "a/b", "/a\x00b"} {
		if _, err := Clean(in, false); code(err) != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
			t.Errorf("Clean(%q) 应拒绝：%v", in, err)
		}
	}
	if _, err := Clean("/a\\..\\b", true); err == nil {
		t.Error("Windows 上应拒绝反斜杠")
	}
}

func TestWindowsPath(t *testing.T) {
	for in, want := range map[string]string{"/": "", "/c:": `C:\`, "/C:/Users/x": `C:\Users\x`, "/C:/console/com10": `C:\console\com10`} {
		if got, err := WindowsPath(in); err != nil || got != want {
			t.Errorf("WindowsPath(%q) = %q, %v；期望 %q", in, got, err, want)
		}
	}
	for _, in := range []string{"/C", "/1:", "/CC:/x", "/C:/a:b", "/C:/NUL", "/C:/x/com1.txt", "/C:/aux /y"} {
		if _, err := WindowsPath(in); err == nil {
			t.Errorf("WindowsPath(%q) 应拒绝", in)
		}
	}
}

func TestOps(t *testing.T) {
	dir := tempDir(t)
	for _, root := range []string{"", dir} {
		t.Run("root="+root, func(t *testing.T) {
			sub := filepath.Join(dir, "ops"+map[bool]string{true: "R", false: "U"}[root != ""])
			v := func(p string) string { // 测试用的虚拟路径
				full := filepath.Join(sub, p)
				if root != "" {
					rel, _ := filepath.Rel(root, full)
					return "/" + filepath.ToSlash(rel)
				}
				if runtime.GOOS == "windows" {
					return "/" + filepath.ToSlash(full) // 盘符路径：/C:/...
				}
				return filepath.ToSlash(full)
			}
			f := openFS(t, root)
			defer func() { _ = f.Close() }()

			if err := f.Mkdir(v("a/b/c")); err != nil {
				t.Fatal(err)
			}
			if err := f.Mkdir(v("a/b/c")); err != nil {
				t.Fatalf("目录已存在时应成功：%v", err)
			}
			mustWrite(t, filepath.Join(sub, "a/file.txt"), "hello")
			wantCode(t, "mkdir 到已有文件", f.Mkdir(v("a/file.txt")), portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS)
			if runtime.GOOS != "windows" {
				if err := os.Symlink("b", filepath.Join(sub, "a/link")); err != nil {
					t.Fatal(err)
				}
			}

			d, err := f.List(v("a"))
			if err != nil {
				t.Fatal(err)
			}
			if d.GetPath() != v("a") {
				t.Fatalf("路径：%s", d.GetPath())
			}
			names := []string{}
			for _, e := range d.GetEntries() {
				names = append(names, e.GetName())
			}
			want := "b,file.txt,link"
			if runtime.GOOS == "windows" {
				want = "b,file.txt"
			}
			if strings.Join(names, ",") != want {
				t.Fatalf("列表：%v", names)
			}
			fe := d.GetEntries()[1]
			if fe.GetKind() != portalv1.FileKind_FILE_KIND_FILE || fe.GetSize() != 5 || fe.GetModifiedAtUnixMs() == 0 {
				t.Fatalf("文件：%v", fe)
			}
			if runtime.GOOS != "windows" {
				if fe.GetMode() != 0o644 {
					t.Fatalf("权限：%o", fe.GetMode())
				}
				l := d.GetEntries()[2]
				if l.GetKind() != portalv1.FileKind_FILE_KIND_SYMLINK || l.GetLinkTarget() != "b" || !l.GetLinkToDirectory() {
					t.Fatalf("符号链接：%v", l)
				}
				// 经符号链接进入目录。
				if d, err := f.List(v("a/link")); err != nil || len(d.GetEntries()) != 1 {
					t.Fatalf("经链接列出：%v %v", d, err)
				}
			}
			wantCode(t, "列出文件", func() error { _, err := f.List(v("a/file.txt")); return err }(), portalv1.ErrorCode_ERROR_CODE_NOT_A_DIRECTORY)
			wantCode(t, "列出不存在的目录", func() error { _, err := f.List(v("nope")); return err }(), portalv1.ErrorCode_ERROR_CODE_NOT_FOUND)

			if e, err := f.Stat(v("a/file.txt")); err != nil || e.GetName() != "file.txt" || e.GetSize() != 5 {
				t.Fatalf("stat：%v %v", e, err)
			}

			mustWrite(t, filepath.Join(sub, "a/other.txt"), "x")
			wantCode(t, "rename 不覆盖", f.Rename(v("a/file.txt"), v("a/other.txt")), portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS)
			if err := f.Rename(v("a/file.txt"), v("a/b/moved.txt")); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(filepath.Join(sub, "a/b/moved.txt")); string(b) != "hello" {
				t.Fatalf("移动后的内容：%q", b)
			}
			wantCode(t, "rename 不存在的", f.Rename(v("a/file.txt"), v("a/x")), portalv1.ErrorCode_ERROR_CODE_NOT_FOUND)

			wantCode(t, "删除不存在的", f.Delete([]string{v("nope")}), portalv1.ErrorCode_ERROR_CODE_NOT_FOUND)
			if err := f.Delete([]string{v("a/b"), v("a/other.txt")}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(sub, "a/b")); !os.IsNotExist(err) {
				t.Fatal("目录没有被递归删除")
			}

			// 虚拟根不能修改。
			wantCode(t, "删除根", f.Delete([]string{"/"}), portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED)
			wantCode(t, "重命名根", f.Rename("/", v("x")), portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED)
		})
	}
}

// TestRootEscape：--root 下经 .. 或符号链接都无法访问根目录之外。
func TestRootEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("需要符号链接权限")
	}
	dir := tempDir(t)
	root := filepath.Join(dir, "root")
	mustWrite(t, filepath.Join(root, "in/inside.txt"), "in")
	mustWrite(t, filepath.Join(dir, "outside/secret.txt"), "secret")
	for name, target := range map[string]string{
		"out":    "../outside",                  // 相对链接越界
		"secret": "../outside/secret.txt",       // 指向外部文件
		"abs":    filepath.Join(dir, "outside"), // 绝对链接
		"absIn":  filepath.Join(root, "in"),     // 指向根内的绝对链接：os.Root 同样拒绝
		"rel":    "in",                          // 根内的相对链接：允许
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	f := openFS(t, root)
	defer func() { _ = f.Close() }()

	d, err := f.List("/")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range d.GetEntries() {
		if e.GetName() == "out" && e.GetLinkToDirectory() {
			t.Fatal("越界链接不应报告为目录")
		}
		if e.GetName() == "rel" && !e.GetLinkToDirectory() {
			t.Fatal("根内链接应报告为目录")
		}
	}
	if d, err := f.List("/../.."); err != nil || d.GetPath() != "/" {
		t.Fatalf(".. 应停在虚拟根：%v %v", d, err)
	}
	if _, err := f.List("/rel"); err != nil {
		t.Fatalf("根内链接：%v", err)
	}
	outside := portalv1.ErrorCode_ERROR_CODE_OUTSIDE_ROOT
	for _, p := range []string{"/out", "/abs", "/absIn", "/out/sub"} {
		_, err := f.List(p)
		wantCode(t, "列出 "+p, err, outside)
	}
	wantCode(t, "mkdir 经链接", f.Mkdir("/out/new"), outside)
	wantCode(t, "rename 到外部", f.Rename("/in/inside.txt", "/out/inside.txt"), outside)
	wantCode(t, "删除外部", f.Delete([]string{"/out/secret.txt"}), outside)

	s := New(Options{FS: f})
	defer s.Close()
	c := newClient(t, s)
	r := c.do(&portalv1.FsRequest{Request: &portalv1.FsRequest_DownloadOpen{DownloadOpen: &portalv1.DownloadOpen{Path: "/secret"}}})
	if r.GetError().GetCode() != outside {
		t.Fatalf("下载外部文件：%v", r)
	}
	r = c.do(&portalv1.FsRequest{Request: &portalv1.FsRequest_UploadOpen{UploadOpen: &portalv1.UploadOpen{Path: "/out/x.txt", Size: 1}}})
	if r.GetError().GetCode() != outside {
		t.Fatalf("上传到外部：%v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "outside/x.txt"+PartSuffix)); !os.IsNotExist(err) {
		t.Fatal("外部出现了 .portal-part")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "outside/secret.txt")); string(b) != "secret" {
		t.Fatal("外部文件被修改")
	}
}

// client 在 fs 通道上发请求。
type client struct {
	t    *testing.T
	s    *Service
	conn *Conn
	sink *fakeSink
	id   uint32
	seen int
	// finished 是收到的 TransferFinished。
	finished []*portalv1.TransferFinished
	// partials 记录分片的条数与最大消息字节数。
	parts, maxLen int
}

func newClient(t *testing.T, s *Service) *client {
	sink := newSink()
	return &client{t: t, s: s, sink: sink, conn: s.OpenFs("ctrl", sink, minMessage)}
}

// next 等待下一条响应。
func (c *client) next() *portalv1.FsResponse {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.sink.mu.Lock()
		var b []byte
		if c.seen < len(c.sink.msgs) {
			b = c.sink.msgs[c.seen]
			c.seen++
		}
		c.sink.mu.Unlock()
		if b != nil {
			c.maxLen = max(c.maxLen, len(b))
			r := &portalv1.FsResponse{}
			if err := proto.Unmarshal(b, r); err != nil {
				c.t.Fatal(err)
			}
			return r
		}
		if time.Now().After(deadline) {
			c.t.Fatal("等待 fs 响应超时")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (c *client) send(req *portalv1.FsRequest) uint32 {
	c.id++
	req.Id = c.id
	b, _ := proto.Marshal(req)
	c.conn.Handle(b)
	return c.id
}

func (c *client) wait(id uint32) *portalv1.FsResponse {
	c.t.Helper()
	var dir *portalv1.FsDirectory
	for {
		r := c.next()
		if tf := r.GetTransferFinished(); tf != nil && r.GetId() == 0 {
			c.finished = append(c.finished, tf)
			continue
		}
		if r.GetId() != id {
			continue
		}
		if d := r.GetDirectory(); d != nil {
			c.parts++
			if dir == nil {
				dir = &portalv1.FsDirectory{Path: d.GetPath()}
			}
			dir.Entries = append(dir.Entries, d.GetEntries()...)
			if d.GetPartial() {
				continue
			}
			r.Result = &portalv1.FsResponse_Directory{Directory: dir}
		}
		return r
	}
}

func (c *client) do(req *portalv1.FsRequest) *portalv1.FsResponse {
	c.t.Helper()
	return c.wait(c.send(req))
}

func (c *client) waitFinished(id string) *portalv1.TransferFinished {
	c.t.Helper()
	for {
		for _, f := range c.finished {
			if f.GetTransferId() == id {
				return f
			}
		}
		r := c.next()
		if tf := r.GetTransferFinished(); tf != nil {
			c.finished = append(c.finished, tf)
		}
	}
}

func uploadOpen(path string, size uint64, overwrite bool, resume string) *portalv1.FsRequest {
	return &portalv1.FsRequest{Request: &portalv1.FsRequest_UploadOpen{UploadOpen: &portalv1.UploadOpen{
		Path: path, Size: size, Overwrite: overwrite, ResumeTransferId: resume,
	}}}
}

func commit(id string, data []byte) *portalv1.FsRequest {
	sum := sha256.Sum256(data)
	return &portalv1.FsRequest{Request: &portalv1.FsRequest_UploadCommit{UploadCommit: &portalv1.UploadCommit{TransferId: id, Sha256: sum[:]}}}
}

func newService(t *testing.T) (*Service, string) {
	dir := tempDir(t)
	s := New(Options{FS: openFS(t, dir), CommitTimeout: time.Second, OpenTimeout: time.Second})
	t.Cleanup(s.Close)
	return s, dir
}

func TestUploadKeepsExistingPartFile(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	// 已有同名 .portal-part：一个是用户自己的文件，一个是指向别处的链接。都不能被截断或写入。
	mine := filepath.Join(dir, "a.txt"+PartSuffix)
	if err := os.WriteFile(mine, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("victim", filepath.Join(dir, "b.txt"+PartSuffix)); err != nil {
		t.Skip("symlink:", err)
	}
	data := []byte("uploaded")
	for _, name := range []string{"a.txt", "b.txt"} {
		o := c.do(uploadOpen("/"+name, uint64(len(data)), false, "")).GetUploadOpened()
		f, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(data)
		if e := c.do(commit(o.GetTransferId(), data)).GetEntry(); e.GetSize() != uint64(len(data)) {
			t.Fatalf("%s commit：%v", name, e)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, name)); !bytes.Equal(b, data) {
			t.Fatalf("%s 内容：%q", name, b)
		}
	}
	if b, _ := os.ReadFile(mine); string(b) != "keep" {
		t.Fatalf("已有的 .portal-part 被改动：%q", b)
	}
	// Windows 没有 Unix 权限位（可写文件一律显示 0666），只检查内容。
	if fi, _ := os.Stat(victim); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("链接目标的权限被改动：%v", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(victim); string(b) != "secret" {
		t.Fatalf("链接目标被写入：%q", b)
	}
}

func TestUploadCommitOnce(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	data := []byte("hello")
	o := c.do(uploadOpen("/a.txt", uint64(len(data)), false, "")).GetUploadOpened()
	// 数据还没到：第一个 commit 在等，第二个直接拒绝。
	first := c.send(commit(o.GetTransferId(), data))
	time.Sleep(50 * time.Millisecond)
	if r := c.do(commit(o.GetTransferId(), data)); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS {
		t.Fatalf("重复 commit：%v", r)
	}
	f, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(data)
	if e := c.wait(first).GetEntry(); e.GetSize() != uint64(len(data)) {
		t.Fatalf("commit：%v", e)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); !bytes.Equal(b, data) {
		t.Fatalf("内容：%q", b)
	}
}

// fs 通道关闭（Controller 离开或降为 View）后，在等的 commit 放弃，数据到齐也不重命名。
func TestUploadCommitAbandonedWhenChannelCloses(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	data := []byte("hello")
	o := c.do(uploadOpen("/a.txt", uint64(len(data)), false, "")).GetUploadOpened()
	c.send(commit(o.GetTransferId(), data))
	time.Sleep(50 * time.Millisecond)
	f, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
	if err != nil {
		t.Fatal(err)
	}
	c.conn.Close()
	time.Sleep(50 * time.Millisecond)
	f.Write(data)
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("通道关闭后仍完成了提交：%v", err)
	}
}

func TestDownloadLimit(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range maxDownloads {
		if r := c.do(downloadOpen("/f", 0, 0, 0)); r.GetDownloadOpened() == nil {
			t.Fatalf("第 %d 个下载：%v", i, r)
		}
	}
	if r := c.do(downloadOpen("/f", 0, 0, 0)); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_RATE_LIMITED {
		t.Fatalf("超出上限：%v", r)
	}
}

// 打开下载后立刻取消或接入，与设置定时器不能有数据竞争（go test -race）。
func TestDownloadOpenCancelRace(t *testing.T) {
	s, dir := newService(t)
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newClient(t, s)
	for range 20 {
		var id string
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				s.mu.Lock()
				for k, t := range s.transfers {
					if _, ok := t.(*download); ok {
						id = k
					}
				}
				s.mu.Unlock()
				if id != "" {
					_ = s.cancel(id)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		c.do(downloadOpen("/f", 0, 0, 0))
		<-done
	}
}

func TestUpload(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	data := bytes.Repeat([]byte("0123456789abcdef"), 10000) // 160000 字节

	o := c.do(uploadOpen("/sub/dir/a.bin", uint64(len(data)), false, "")).GetUploadOpened()
	if o.GetTransferId() == "" || o.GetOffset() != 0 {
		t.Fatalf("UploadOpened：%v", o)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub/dir/a.bin"+PartSuffix)); err != nil {
		t.Fatalf("没有创建 .portal-part：%v", err)
	}
	// 同一路径正在上传：拒绝。
	f1, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if r := c.do(uploadOpen("/sub/dir/a.bin", 1, true, "")); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS {
		t.Fatalf("同路径并发上传：%v", r)
	}
	if _, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0); err == nil {
		t.Fatal("同一传输不能接入第二条通道")
	}

	// 写一半后通道断开，续传从已写入的位置继续。
	f1.Write(data[:50000])
	f1.Close()
	r := c.do(commit(o.GetTransferId(), data))
	if r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_CANCELLED {
		t.Fatalf("未写完就 commit：%v", r)
	}
	if r := c.do(uploadOpen("/sub/dir/other", uint64(len(data)), false, o.GetTransferId())); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("续传路径不一致：%v", r)
	}
	o2 := c.do(uploadOpen("/sub/dir/a.bin", uint64(len(data)), false, o.GetTransferId())).GetUploadOpened()
	if o2.GetTransferId() != o.GetTransferId() || o2.GetOffset() != 50000 {
		t.Fatalf("续传：%v", o2)
	}
	f2, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
	if err != nil {
		t.Fatal(err)
	}
	// commit 先于剩余数据到达：等写够之后再校验。
	id := c.send(commit(o.GetTransferId(), data))
	for i := 50000; i < len(data); i += 16384 {
		f2.Write(data[i:min(i+16384, len(data))])
	}
	e := c.wait(id).GetEntry()
	if e.GetName() != "a.bin" || e.GetSize() != uint64(len(data)) {
		t.Fatalf("commit：%v", e)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "sub/dir/a.bin")); !bytes.Equal(b, data) {
		t.Fatal("上传的内容不一致")
	}
	if _, err := os.Stat(filepath.Join(dir, "sub/dir/a.bin"+PartSuffix)); !os.IsNotExist(err) {
		t.Fatal(".portal-part 没有被重命名")
	}

	// 目标已存在：不覆盖时拒绝，覆盖时成功。
	if r := c.do(uploadOpen("/sub/dir/a.bin", 3, false, "")); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS {
		t.Fatalf("已存在：%v", r)
	}
	if r := c.do(uploadOpen("/sub", 3, true, "")); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_IS_A_DIRECTORY {
		t.Fatalf("目标是目录：%v", r)
	}
	o3 := c.do(uploadOpen("/sub/dir/a.bin", 3, true, "")).GetUploadOpened()
	f3, _ := s.AttachFile("ctrl", o3.GetTransferId(), newSink(), 0)
	f3.Write([]byte("new"))
	if e := c.do(commit(o3.GetTransferId(), []byte("new"))).GetEntry(); e.GetSize() != 3 {
		t.Fatalf("覆盖：%v", e)
	}

	// commit 先于数据通道接入到达：等通道接入、写够之后再校验。
	o6 := c.do(uploadOpen("/late.bin", 4, false, "")).GetUploadOpened()
	id6 := c.send(commit(o6.GetTransferId(), []byte("late")))
	time.Sleep(50 * time.Millisecond)
	f6, err := s.AttachFile("ctrl", o6.GetTransferId(), newSink(), 0)
	if err != nil {
		t.Fatal(err)
	}
	f6.Write([]byte("late"))
	if r := c.wait(id6); r.GetEntry().GetSize() != 4 {
		t.Fatalf("通道晚于 commit 接入：%v", r)
	}

	// 校验失败：删除 .portal-part，传输作废。
	o4 := c.do(uploadOpen("/bad.bin", 3, false, "")).GetUploadOpened()
	f4, _ := s.AttachFile("ctrl", o4.GetTransferId(), newSink(), 0)
	f4.Write([]byte("abc"))
	if r := c.do(commit(o4.GetTransferId(), []byte("xyz"))); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_CHECKSUM_MISMATCH {
		t.Fatalf("校验失败：%v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.bin"+PartSuffix)); !os.IsNotExist(err) {
		t.Fatal("校验失败后 .portal-part 应被删除")
	}
	if r := c.do(uploadOpen("/bad.bin", 3, false, o4.GetTransferId())); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_NOT_FOUND {
		t.Fatalf("作废后续传：%v", r)
	}

	// 超过声明的大小：推送 TransferFinished 并关闭通道。
	o5 := c.do(uploadOpen("/big.bin", 2, false, "")).GetUploadOpened()
	sink5 := newSink()
	f5, _ := s.AttachFile("ctrl", o5.GetTransferId(), sink5, 0)
	f5.Write([]byte("abc"))
	sink5.waitClosed(t, "超过大小")
	if tf := c.waitFinished(o5.GetTransferId()); tf.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("TransferFinished：%v", tf)
	}

	// Portal 关闭：删除未完成上传的 .portal-part。
	c.do(uploadOpen("/pending.bin", 10, false, ""))
	s.Close()
	if _, err := os.Stat(filepath.Join(dir, "pending.bin"+PartSuffix)); !os.IsNotExist(err) {
		t.Fatal("关闭后 .portal-part 应被删除")
	}
}

// saveOpen 是带 expected 的 UploadOpen（编辑保存）。
func saveOpen(path string, size uint64, want *portalv1.FileVersion, resume string) *portalv1.FsRequest {
	return &portalv1.FsRequest{Request: &portalv1.FsRequest_UploadOpen{UploadOpen: &portalv1.UploadOpen{
		Path: path, Size: size, Expected: want, ResumeTransferId: resume,
	}}}
}

func versionOf(t *testing.T, p string) *portalv1.FileVersion {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return &portalv1.FileVersion{Size: uint64(fi.Size()), ModifiedAtUnixMs: fi.ModTime().UnixMilli()}
}

func TestUploadExpected(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	p := filepath.Join(dir, "note.txt")
	mustWrite(t, p, "old")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v := versionOf(t, p)
	save := func(data string, want *portalv1.FileVersion) *portalv1.FsResponse {
		t.Helper()
		r := c.do(saveOpen("/note.txt", uint64(len(data)), want, ""))
		o := r.GetUploadOpened()
		if o == nil {
			return r
		}
		f, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(data))
		return c.do(commit(o.GetTransferId(), []byte(data)))
	}

	// 版本一致：覆盖，保留权限位；返回的新版本可以用于下一次保存。
	e := save("new!", v).GetEntry()
	if e == nil || e.GetSize() != 4 {
		t.Fatalf("保存：%v", e)
	}
	if b, _ := os.ReadFile(p); string(b) != "new!" {
		t.Fatalf("内容：%q", b)
	}
	if fi, _ := os.Stat(p); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("权限位没有保留：%o", fi.Mode().Perm())
	}
	v2 := &portalv1.FileVersion{Size: e.GetSize(), ModifiedAtUnixMs: e.GetModifiedAtUnixMs()}
	if e := save("again", v2).GetEntry(); e == nil {
		t.Fatal("用返回的版本再次保存失败")
	}

	// 打开时版本已不一致（v 是旧版本）。
	wantCode(t, "旧版本", errOf(save("x", v)), portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED)

	// 打开之后、提交之前文件被改：不覆盖。
	v3 := versionOf(t, p)
	o := c.do(saveOpen("/note.txt", 4, v3, "")).GetUploadOpened()
	f, _ := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
	f.Write([]byte("mine"))
	mustWrite(t, p, "other")
	later := time.UnixMilli(v3.GetModifiedAtUnixMs()).Add(time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "提交前被修改", errOf(c.do(commit(o.GetTransferId(), []byte("mine")))), portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED)
	if b, _ := os.ReadFile(p); string(b) != "other" {
		t.Fatalf("被覆盖了：%q", b)
	}
	if _, err := os.Stat(p + PartSuffix); !os.IsNotExist(err) {
		t.Fatal("冲突后 .portal-part 应被删除")
	}

	// 续传沿用首次的 expected：续传请求不带 expected 也不能绕过检查。
	v4 := versionOf(t, p)
	o = c.do(saveOpen("/note.txt", 4, v4, "")).GetUploadOpened()
	f, _ = s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
	f.Write([]byte("mi"))
	f.Close()
	if err := os.Chtimes(p, later.Add(time.Second), later.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	o2 := c.do(uploadOpen("/note.txt", 4, true, o.GetTransferId())).GetUploadOpened()
	f, _ = s.AttachFile("ctrl", o2.GetTransferId(), newSink(), 0)
	f.Write([]byte("ne"))
	wantCode(t, "续传绕过", errOf(c.do(commit(o.GetTransferId(), []byte("mine")))), portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED)

	// 目标被删除。
	v5 := versionOf(t, p)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "已删除", errOf(save("x", v5)), portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("被删除的文件不应被重新创建")
	}

	// 符号链接：不允许编辑保存。
	if runtime.GOOS != "windows" {
		mustWrite(t, filepath.Join(dir, "real.txt"), "abc")
		if err := os.Symlink("real.txt", filepath.Join(dir, "link.txt")); err != nil {
			t.Fatal(err)
		}
		lv := versionOf(t, filepath.Join(dir, "real.txt"))
		r := c.do(saveOpen("/link.txt", 1, lv, ""))
		wantCode(t, "符号链接", errOf(r), portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED)
	}
}

// errOf 把错误响应转成 error，便于 wantCode。
func errOf(r *portalv1.FsResponse) error {
	if e := r.GetError(); e != nil {
		return errorf(e.GetCode(), "%s", e.GetMessage())
	}
	return nil
}

func TestUploadCancelAndTakeover(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	o := c.do(uploadOpen("/x.bin", 10, false, "")).GetUploadOpened()
	sink := newSink()
	f, _ := s.AttachFile("ctrl", o.GetTransferId(), sink, 0)
	f.Write([]byte("abcd"))
	if r := c.do(&portalv1.FsRequest{Request: &portalv1.FsRequest_TransferCancel{TransferCancel: &portalv1.TransferCancel{TransferId: o.GetTransferId()}}}); r.GetAck() == nil {
		t.Fatalf("取消：%v", r)
	}
	sink.waitClosed(t, "取消后")
	if _, err := os.Stat(filepath.Join(dir, "x.bin"+PartSuffix)); !os.IsNotExist(err) {
		t.Fatalf("取消后 .portal-part 还在：%v", err)
	}
	if r := c.do(uploadOpen("/x.bin", 10, false, o.GetTransferId())); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_NOT_FOUND {
		t.Fatalf("取消后不能续传：%v", r)
	}
	// 没有通道的同路径上传被新上传取代。
	o = c.do(uploadOpen("/x.bin", 10, false, "")).GetUploadOpened()
	o2 := c.do(uploadOpen("/x.bin", 2, false, "")).GetUploadOpened()
	if o2.GetTransferId() == o.GetTransferId() || o2.GetOffset() != 0 {
		t.Fatalf("取代：%v", o2)
	}
	if r := c.do(uploadOpen("/x.bin", 10, false, o.GetTransferId())); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_NOT_FOUND {
		t.Fatalf("被取代的传输：%v", r)
	}

	// commit 等待数据超时。
	f2, _ := s.AttachFile("ctrl", o2.GetTransferId(), newSink(), 0)
	f2.Write([]byte("a"))
	if r := c.do(commit(o2.GetTransferId(), []byte("ab"))); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_CANCELLED {
		t.Fatalf("超时：%v", r)
	}

	// DetachController 关闭该 Controller 的通道，上传仍可续传。
	s.DetachController("ctrl")
	c.sink.waitClosed(t, "fs 通道")
	c2 := newClient(t, s)
	if o3 := c2.do(uploadOpen("/x.bin", 2, false, o2.GetTransferId())).GetUploadOpened(); o3.GetOffset() != 1 {
		t.Fatalf("离开后续传：%v", o3)
	}
}

// 没有接入通道的上传闲置太久就作废：不占名额，也不留下 .portal-part。接入着的不受影响。
func TestUploadIdleExpires(t *testing.T) {
	dir := tempDir(t)
	s := New(Options{FS: openFS(t, dir), UploadIdleTimeout: 50 * time.Millisecond})
	defer s.Close()
	c := newClient(t, s)
	idle := c.do(uploadOpen("/idle.bin", 10, false, "")).GetUploadOpened()
	busy := c.do(uploadOpen("/busy.bin", 10, false, "")).GetUploadOpened()
	sink := newSink()
	if _, err := s.AttachFile("ctrl", busy.GetTransferId(), sink, 0); err != nil {
		t.Fatal(err)
	}
	gone := func(id string) bool { return s.lookup(id) == nil }
	wait := func(id string) {
		t.Helper()
		for range 200 {
			if gone(id) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("闲置的上传没有作废")
	}
	wait(idle.GetTransferId())
	if _, err := os.Stat(filepath.Join(dir, "idle.bin"+PartSuffix)); !os.IsNotExist(err) {
		t.Fatalf(".portal-part 还在：%v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if gone(busy.GetTransferId()) {
		t.Fatal("接入着的上传被作废")
	}
	s.DetachController("ctrl")
	wait(busy.GetTransferId())
}

// 替换已有文件时保留它的权限位，上传期间的临时文件也不能比它宽。
func TestUploadOverwriteKeepsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 没有 Unix 权限位")
	}
	s, dir := newService(t)
	c := newClient(t, s)
	for _, mode := range []os.FileMode{0o600, 0o755} {
		p := filepath.Join(dir, "x.sh")
		mustWrite(t, p, "old")
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		o := c.do(uploadOpen("/x.sh", 3, true, "")).GetUploadOpened()
		if fi, err := os.Stat(p + PartSuffix); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("临时文件：%v %v", fi, err)
		}
		f, err := s.AttachFile("ctrl", o.GetTransferId(), newSink(), 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte("new"))
		if r := c.do(commit(o.GetTransferId(), []byte("new"))); r.GetEntry().GetMode() != uint32(mode) {
			t.Fatalf("替换后：%v，期望权限 %o", r, mode)
		}
	}
}

// 非 UTF-8 的名字与链接目标不能让整个目录编码失败。macOS 的文件系统不允许这样的文件名，用链接目标代替。
func TestInvalidUTF8(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的文件名是 UTF-16")
	}
	s, dir := newService(t)
	c := newClient(t, s)
	mustWrite(t, filepath.Join(dir, "ok.txt"), "")
	if err := os.Symlink("caf\xe9", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	named := os.WriteFile(filepath.Join(dir, "caf\xe9.txt"), nil, 0o600) == nil
	r := c.do(&portalv1.FsRequest{Request: &portalv1.FsRequest_List{List: &portalv1.FsList{Path: "/"}}})
	got := map[string]*portalv1.FileEntry{}
	for _, e := range r.GetDirectory().GetEntries() {
		got[e.GetName()] = e
	}
	if got["ok.txt"] == nil || got["ok.txt"].GetInvalidName() || got["link"].GetLinkTarget() != `caf\xe9` {
		t.Fatalf("列表：%v", r)
	}
	if named && !got[`caf\xe9.txt`].GetInvalidName() {
		t.Fatalf("没有标出非法的名字：%v", r)
	}
	if e := protoError(errors.New("open caf\xe9: denied")); e.GetMessage() != `open caf\xe9: denied` {
		t.Fatalf("错误信息：%q", e.GetMessage())
	}
}

func downloadOpen(path string, offset, size uint64, mtime int64) *portalv1.FsRequest {
	return &portalv1.FsRequest{Request: &portalv1.FsRequest_DownloadOpen{DownloadOpen: &portalv1.DownloadOpen{
		Path: path, Offset: offset, ExpectedSize: size, ExpectedModifiedAtUnixMs: mtime,
	}}}
}

func TestDownload(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	data := bytes.Repeat([]byte("xyz"), 100000)
	mustWrite(t, filepath.Join(dir, "d.bin"), string(data))

	o := c.do(downloadOpen("/d.bin", 0, 0, 0)).GetDownloadOpened()
	if o.GetSize() != uint64(len(data)) || o.GetArchive() {
		t.Fatalf("DownloadOpened：%v", o)
	}
	sink := newSink()
	if _, err := s.AttachFile("ctrl", o.GetTransferId(), sink, 0); err != nil {
		t.Fatal(err)
	}
	if tf := c.waitFinished(o.GetTransferId()); tf.GetError() != nil || tf.GetBytes() != uint64(len(data)) {
		t.Fatalf("TransferFinished：%v", tf)
	}
	sink.waitClosed(t, "下载完成")
	if !bytes.Equal(sink.bytes(), data) {
		t.Fatal("下载的内容不一致")
	}
	for _, m := range sink.msgs {
		if len(m) > MaxMessage {
			t.Fatalf("数据块 %d 字节", len(m))
		}
	}

	// 续传：带上首次的 size 与 mtime。
	o2 := c.do(downloadOpen("/d.bin", 1000, o.GetSize(), o.GetModifiedAtUnixMs())).GetDownloadOpened()
	sink2 := newSink()
	_, _ = s.AttachFile("ctrl", o2.GetTransferId(), sink2, 0)
	if tf := c.waitFinished(o2.GetTransferId()); tf.GetBytes() != uint64(len(data)-1000) {
		t.Fatalf("续传：%v", tf)
	}
	if !bytes.Equal(sink2.bytes(), data[1000:]) {
		t.Fatal("续传的内容不一致")
	}
	if r := c.do(downloadOpen("/d.bin", 1000, o.GetSize()+1, o.GetModifiedAtUnixMs())); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED {
		t.Fatalf("文件已变化：%v", r)
	}
	if r := c.do(downloadOpen("/d.bin", uint64(len(data))+1, 0, 0)); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("offset 越界：%v", r)
	}

	// 打开后迟迟不接入通道：作废。
	o3 := c.do(downloadOpen("/d.bin", 0, 0, 0)).GetDownloadOpened()
	time.Sleep(1500 * time.Millisecond)
	if _, err := s.AttachFile("ctrl", o3.GetTransferId(), newSink(), 0); code(err) != portalv1.ErrorCode_ERROR_CODE_NOT_FOUND {
		t.Fatalf("过期的下载：%v", err)
	}
}

func TestDownloadArchive(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	mustWrite(t, filepath.Join(dir, "pack/a.txt"), "alpha")
	mustWrite(t, filepath.Join(dir, "pack/sub/b.txt"), strings.Repeat("b", 200000))
	if err := os.MkdirAll(filepath.Join(dir, "pack/empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Symlink("/etc", filepath.Join(dir, "pack/link"))
	}
	if r := c.do(downloadOpen("/pack", 5, 0, 0)); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("打包不能续传：%v", r)
	}
	o := c.do(downloadOpen("/pack", 0, 0, 0)).GetDownloadOpened()
	if !o.GetArchive() || o.GetSize() != 0 {
		t.Fatalf("DownloadOpened：%v", o)
	}
	sink := newSink()
	_, _ = s.AttachFile("ctrl", o.GetTransferId(), sink, 0)
	tf := c.waitFinished(o.GetTransferId())
	sink.waitClosed(t, "打包完成")
	data := sink.bytes()
	if tf.GetError() != nil || tf.GetBytes() != uint64(len(data)) {
		t.Fatalf("TransferFinished：%v（收到 %d 字节）", tf, len(data))
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		if f.Method != zip.Store {
			t.Fatalf("%s 不是 store 模式", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(rc)
		_ = rc.Close()
		got[f.Name] = b.String()
	}
	if len(got) != 4 || got["a.txt"] != "alpha" || len(got["sub/b.txt"]) != 200000 || got["empty/"] != "" || got["sub/"] != "" {
		names := []string{}
		for n := range got {
			names = append(names, n)
		}
		t.Fatalf("zip 内容：%v", names)
	}
}

func TestListChunks(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	for i := range 300 {
		mustWrite(t, filepath.Join(dir, "many", strings.Repeat("n", 40)+string(rune('a'+i%26))+strings.Repeat("0", i%7)+"-"+itoa(i)), "")
	}
	r := c.do(&portalv1.FsRequest{Request: &portalv1.FsRequest_List{List: &portalv1.FsList{Path: "/many"}}})
	if n := len(r.GetDirectory().GetEntries()); n != 300 {
		t.Fatalf("合并后 %d 项", n)
	}
	if c.parts < 2 || c.maxLen > minMessage {
		t.Fatalf("分片：%d 条，最大 %d 字节", c.parts, c.maxLen)
	}
}

func itoa(i int) string {
	return strings.TrimLeft(string([]byte{byte('0' + i/100), byte('0' + i/10%10), byte('0' + i%10)}), "")
}

// 名字接近上限（加不下 .portal-part 后缀）的文件也能上传。
func TestUploadLongName(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	p := "/" + strings.Repeat("n", 250)
	data := []byte("hello")
	r := c.do(uploadOpen(p, uint64(len(data)), false, ""))
	if errOf(r) != nil {
		t.Fatal(errOf(r))
	}
	id := r.GetUploadOpened().GetTransferId()
	f, err := s.AttachFile("c", id, newSink(), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(data)
	if r := c.do(commit(id, data)); errOf(r) != nil {
		t.Fatal(errOf(r))
	}
	if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*"+PartSuffix)); len(left) != 0 {
		t.Fatalf("留下临时文件：%v", left)
	}
}

// 提交成功但响应丢了：用同一个 transferId 续传、再提交，得到原来的结果，不报“已存在”。
func TestUploadCommitReplay(t *testing.T) {
	s, dir := newService(t)
	c := newClient(t, s)
	data := []byte("hello")
	id := c.do(uploadOpen("/x.txt", 5, false, "")).GetUploadOpened().GetTransferId()
	f, err := s.AttachFile("c", id, newSink(), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(data)
	if r := c.do(commit(id, data)); errOf(r) != nil {
		t.Fatal(errOf(r))
	}
	r := c.do(uploadOpen("/x.txt", 5, false, id))
	if errOf(r) != nil || r.GetUploadOpened().GetOffset() != 5 {
		t.Fatalf("续传：%v", r)
	}
	if r := c.do(commit(id, data)); errOf(r) != nil || r.GetEntry().GetName() != "x.txt" {
		t.Fatalf("再次提交：%v", r)
	}
	wantCode(t, "大小不符的续传", errOf(c.do(uploadOpen("/x.txt", 6, false, id))), portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT)
	wantCode(t, "内容不符的提交", errOf(c.do(commit(id, []byte("other")))), portalv1.ErrorCode_ERROR_CODE_NOT_FOUND)
	if names, _ := os.ReadDir(dir); len(names) == 0 {
		t.Fatal("文件不见了")
	}
}
