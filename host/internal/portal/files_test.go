package portal

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/files"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

func startFiles(t *testing.T, mod func(*Config)) (*host, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fsys, err := files.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return start(t, func(c *Config) {
		c.FS = fsys
		if mod != nil {
			mod(c)
		}
	}), dir
}

// simChannel 是 Controller 一侧由它创建的通道（fs 或 file:*）。
type simChannel struct {
	t      *testing.T
	dc     *webrtc.DataChannel
	msgs   chan []byte
	opened chan struct{}
	closed chan struct{}
}

func (s *sim) openChannel(label string) *simChannel {
	s.t.Helper()
	dc, err := s.pc.CreateDataChannel(label, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	ch := &simChannel{t: s.t, dc: dc, msgs: make(chan []byte, 4096), opened: make(chan struct{}), closed: make(chan struct{})}
	var openOnce, closeOnce sync.Once
	dc.OnOpen(func() { openOnce.Do(func() { close(ch.opened) }) })
	dc.OnClose(func() { closeOnce.Do(func() { close(ch.closed) }) })
	dc.OnMessage(func(m webrtc.DataChannelMessage) { ch.msgs <- m.Data })
	return ch
}

func (ch *simChannel) send(b []byte) {
	ch.t.Helper()
	select {
	case <-ch.opened:
	case <-time.After(5 * time.Second):
		ch.t.Fatal("通道没有打开")
	}
	if err := ch.dc.Send(b); err != nil {
		ch.t.Fatal(err)
	}
}

func (ch *simChannel) waitClosed(what string) {
	ch.t.Helper()
	select {
	case <-ch.closed:
	case <-time.After(5 * time.Second):
		ch.t.Fatalf("通道没有关闭：%s", what)
	}
}

var fsSeq uint32

// fsDo 在 fs 通道上发请求并等待响应，期间收到的 TransferFinished 存入 finished。
func (ch *simChannel) fsDo(req *portalv1.FsRequest, finished *[]*portalv1.TransferFinished) *portalv1.FsResponse {
	ch.t.Helper()
	fsSeq++
	req.Id = fsSeq
	b, _ := proto.Marshal(req)
	ch.send(b)
	for {
		r := ch.fsNext()
		if tf := r.GetTransferFinished(); tf != nil && finished != nil {
			*finished = append(*finished, tf)
		}
		if r.GetId() == req.Id {
			return r
		}
	}
}

func (ch *simChannel) fsNext() *portalv1.FsResponse {
	ch.t.Helper()
	select {
	case b := <-ch.msgs:
		r := &portalv1.FsResponse{}
		if err := proto.Unmarshal(b, r); err != nil {
			ch.t.Fatal(err)
		}
		return r
	case <-time.After(5 * time.Second):
		ch.t.Fatal("等待 fs 响应超时")
		return nil
	}
}

func TestFiles(t *testing.T) {
	h, dir := startFiles(t, nil)
	a := h.connected("Alice")
	fsc := a.openChannel("fs")

	if r := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_Mkdir{Mkdir: &portalv1.FsMkdir{Path: "/docs"}}}, nil); r.GetAck() == nil {
		t.Fatalf("mkdir：%v", r)
	}
	if r := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_List{List: &portalv1.FsList{Path: "/"}}}, nil); len(r.GetDirectory().GetEntries()) != 1 {
		t.Fatalf("list：%v", r)
	}
	// --root 之外：符号链接越界被拒绝（Windows 上创建符号链接需要权限，跳过）。
	if runtime.GOOS != "windows" {
		if err := os.Symlink("..", filepath.Join(dir, "up")); err != nil {
			t.Fatal(err)
		}
		if r := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_List{List: &portalv1.FsList{Path: "/up"}}}, nil); r.GetError().GetCode() != portalv1.ErrorCode_ERROR_CODE_OUTSIDE_ROOT {
			t.Fatalf("越界：%v", r)
		}
	}

	// 上传：16 KiB 分块发送，commit 后落盘。
	data := bytes.Repeat([]byte("portal-files!"), 40000)
	o := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_UploadOpen{UploadOpen: &portalv1.UploadOpen{Path: "/docs/up.bin", Size: uint64(len(data))}}}, nil).GetUploadOpened()
	if o.GetTransferId() == "" {
		t.Fatal("UploadOpen 失败")
	}
	up := a.openChannel("file:" + o.GetTransferId())
	for i := 0; i < len(data); i += 16 << 10 {
		up.send(data[i:min(i+16<<10, len(data))])
	}
	sum := sha256.Sum256(data)
	cr := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_UploadCommit{UploadCommit: &portalv1.UploadCommit{TransferId: o.GetTransferId(), Sha256: sum[:]}}}, nil)
	if cr.GetEntry().GetSize() != uint64(len(data)) {
		t.Fatalf("commit：%v", cr)
	}
	up.waitClosed("上传完成后")
	if b, _ := os.ReadFile(filepath.Join(dir, "docs/up.bin")); !bytes.Equal(b, data) {
		t.Fatal("上传的内容不一致")
	}

	// 下载：收到的字节数达到 TransferFinished.bytes 即完成。
	var finished []*portalv1.TransferFinished
	d := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_DownloadOpen{DownloadOpen: &portalv1.DownloadOpen{Path: "/docs/up.bin"}}}, &finished).GetDownloadOpened()
	down := a.openChannel("file:" + d.GetTransferId())
	var got []byte
	for len(finished) == 0 || uint64(len(got)) < finished[0].GetBytes() {
		select {
		case b := <-down.msgs:
			got = append(got, b...)
		case b := <-fsc.msgs:
			r := &portalv1.FsResponse{}
			_ = proto.Unmarshal(b, r)
			if tf := r.GetTransferFinished(); tf != nil {
				finished = append(finished, tf)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("下载超时（%d 字节）", len(got))
		}
	}
	if finished[0].GetError() != nil || !bytes.Equal(got, data) {
		t.Fatalf("下载：%v，%d 字节", finished[0], len(got))
	}
	down.waitClosed("下载完成后")

	// 未知的传输：通道被关闭。
	a.openChannel("file:nope").waitClosed("未知传输")
}

func TestChannelInputOverflow(t *testing.T) {
	closed := 0
	in := &channelInput{onOverflow: func() { closed++ }}
	chunk := make([]byte, 64<<10)
	for i := range maxEarlyInput/len(chunk) + 3 {
		chunk[0] = byte(i)
		in.push(append([]byte(nil), chunk...))
	}
	if closed != 1 {
		t.Fatalf("溢出时应关闭通道一次，实际 %d 次", closed)
	}
	var got []byte
	done := in.set(func(b []byte) { got = append(got, b[0]) }, nil)
	in.push([]byte{0xff})
	<-done
	if len(got) != maxEarlyInput/len(chunk) {
		t.Fatalf("回放 %d 条", len(got))
	}
	for i, b := range got {
		if int(b) != i {
			t.Fatalf("回放的不是连续前缀：%v", got)
		}
	}
}

// TestFilesLargeUpload：通道打开后立即连续发送几 MiB，内容不能错位。
func TestFilesLargeUpload(t *testing.T) {
	h, dir := startFiles(t, nil)
	a := h.connected("Alice")
	fsc := a.openChannel("fs")
	data := make([]byte, 6<<20)
	for i := range data {
		data[i] = byte(i * 7 / 3)
	}
	o := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_UploadOpen{UploadOpen: &portalv1.UploadOpen{Path: "/big.bin", Size: uint64(len(data))}}}, nil).GetUploadOpened()
	up := a.openChannel("file:" + o.GetTransferId())
	<-up.opened
	for i := 0; i < len(data); i += 64 << 10 {
		for up.dc.BufferedAmount() > 4<<20 {
			time.Sleep(time.Millisecond)
		}
		if err := up.dc.Send(data[i:min(i+64<<10, len(data))]); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(data)
	r := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_UploadCommit{UploadCommit: &portalv1.UploadCommit{TransferId: o.GetTransferId(), Sha256: sum[:]}}}, nil)
	if r.GetEntry().GetSize() != uint64(len(data)) {
		t.Fatalf("commit：%v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "big.bin")); !bytes.Equal(b, data) {
		t.Fatal("内容不一致")
	}
}

func TestFilesRequireFull(t *testing.T) {
	h, _ := startFiles(t, func(c *Config) {
		c.Capabilities = append(c.Capabilities, portalv1.Capability_CAPABILITY_DESKTOP)
		c.Access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW
	})
	v := h.connected("Viewer")
	v.openChannel("fs").waitClosed("View 打开 fs")

	// 升为 Full 后可用；降为 View 时 fs 与 file:* 都被关闭。
	h.p.ToggleAccess(v.id)
	v.event("升为 Full", func(e *portalv1.ControlEvent) bool {
		return e.GetAccessLevelChanged().GetAccessLevel() == portalv1.AccessLevel_ACCESS_LEVEL_FULL
	})
	fsc := v.openChannel("fs")
	o := fsc.fsDo(&portalv1.FsRequest{Request: &portalv1.FsRequest_UploadOpen{UploadOpen: &portalv1.UploadOpen{Path: "/a.bin", Size: 10}}}, nil).GetUploadOpened()
	up := v.openChannel("file:" + o.GetTransferId())
	up.send([]byte("abc"))
	h.p.ToggleAccess(v.id)
	fsc.waitClosed("降为 View 后的 fs")
	up.waitClosed("降为 View 后的 file:*")
}

func TestFilesDisabled(t *testing.T) {
	h := start(t, func(c *Config) { c.Capabilities = []portalv1.Capability{portalv1.Capability_CAPABILITY_SHELL} })
	a := h.connected("Alice")
	a.openChannel("fs").waitClosed("Files 未开放")
}
