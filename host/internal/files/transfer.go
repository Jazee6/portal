package files

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"sync"
	"time"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// PartSuffix 是上传过程中临时文件的后缀。
const PartSuffix = ".portal-part"

// errSend 表示通道已关闭，数据无法再发送。
var errSend = errors.New("files: channel closed")

// ===== 上传 =====

type uploadState int

const (
	stateOpen uploadState = iota
	stateDone
)

type upload struct {
	id     string
	target loc
	part   loc
	size   uint64

	// expected 不为 nil 时是编辑保存：目标必须仍是这个版本（见 checkVersion）。
	expected *portalv1.FileVersion

	mu        sync.Mutex
	overwrite bool
	state     uploadState
	f         *os.File
	h         hash.Hash
	written   uint64
	att       *channel
	// attached 表示本次打开（或续传）之后接入过通道：之后 att 为 nil 才是通道断开。
	attached bool
	notify   *Conn
	// changed 在 written、att 或 state 变化时关闭并换新。
	changed chan struct{}
	// committing：有一个 UploadCommit 在等待，重复的直接拒绝，不再各起一个 goroutine 等。
	committing bool
	// idle 在没有接入通道期间计时，到时作废（见 Options.UploadIdleTimeout）；idleSince 是这段时间的起点。
	idle      *time.Timer
	idleSince time.Time
}

// startIdle 从现在起重新计算闲置时间，需持有 u.mu。
func (u *upload) startIdle(timeout time.Duration) {
	u.idleSince = time.Now()
	u.idle.Reset(timeout)
}

// expire 作废闲置太久的上传：它占着名额、文件句柄和磁盘。
func (u *upload) expire(s *Service) {
	u.mu.Lock()
	expired := u.state == stateOpen && u.att == nil && time.Since(u.idleSince) >= s.opts.UploadIdleTimeout
	if expired {
		u.discard()
	}
	u.mu.Unlock()
	if expired {
		s.remove(u.id)
	}
}

// discard 结束上传并删除 .portal-part，需持有 u.mu 且 state 为 stateOpen。
func (u *upload) discard() {
	u.state = stateDone
	u.idle.Stop()
	_ = u.f.Close()
	_ = u.part.b.Remove(u.part.name)
	u.broadcast()
}

// broadcast 需持有 u.mu。
func (u *upload) broadcast() {
	close(u.changed)
	u.changed = make(chan struct{})
}

func (s *Service) uploadOpen(c *Conn, req *portalv1.UploadOpen) (*portalv1.UploadOpened, error) {
	if id := req.GetResumeTransferId(); id != "" {
		return s.uploadResume(c, id, req)
	}
	target, err := s.fs.resolve(req.GetPath())
	if err != nil {
		return nil, err
	}
	if target.protected {
		return nil, protectedError(target)
	}
	if req.GetExpected() != nil {
		if _, err := checkVersion(target, req.GetExpected()); err != nil {
			return nil, err
		}
	} else if err := checkTarget(target, req.GetOverwrite()); err != nil {
		return nil, err
	}
	dir, err := s.fs.resolve(parent(target.virtual))
	if err != nil {
		return nil, err
	}
	if err := dir.b.MkdirAll(dir.name, 0o755); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_CANCELLED, "portal closed")
	}
	n := 0
	for id, t := range s.transfers {
		u, ok := t.(*upload)
		if !ok {
			continue
		}
		n++
		if u.target.virtual != target.virtual {
			continue
		}
		// 同一路径：正在接收数据的拒绝；之前中断的作废（多半是另一个标签页里丢了 transferId）。
		u.mu.Lock()
		active := u.att != nil && !u.att.closed.Load()
		if !active && u.state == stateOpen {
			u.discard()
		}
		u.mu.Unlock()
		if active {
			return nil, errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "%s is being uploaded", target.virtual)
		}
		delete(s.transfers, id)
		n--
	}
	if n >= maxUploads {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_RATE_LIMITED, "too many uploads")
	}
	// 覆盖或编辑保存的可能是私密文件：0600，完成时恢复原来的权限；新上传按 0644 创建，用户的 umask 照常生效。
	perm := fs.FileMode(0o644)
	if _, exists := targetMode(target); exists {
		perm = 0o600
	}
	part, f, err := s.createPart(target, perm)
	if err != nil {
		return nil, err
	}
	u := &upload{
		id: newID(), target: target, part: part, size: req.GetSize(), overwrite: req.GetOverwrite(),
		expected: req.GetExpected(), f: f, h: sha256.New(), notify: c, changed: make(chan struct{}),
	}
	// expire 同样先取 u.mu：它运行时 idle 已经设好。
	u.mu.Lock()
	u.idleSince = time.Now()
	u.idle = time.AfterFunc(s.opts.UploadIdleTimeout, func() { u.expire(s) })
	u.mu.Unlock()
	s.transfers[u.id] = u
	return &portalv1.UploadOpened{TransferId: u.id}, nil
}

// targetMode 返回要被替换的普通文件的权限位；目标不存在或不是普通文件时 exists 为 false。
func targetMode(target loc) (mode fs.FileMode, exists bool) {
	fi, err := target.b.Lstat(target.name)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, false
	}
	return fi.Mode().Perm(), true
}

// maxName 是文件名的上限：Linux 按字节算，macOS 与 Windows 按 UTF-16 单元算（不会比字节数多）。
const maxName = 255

// createPart 新建上传的临时文件 <目标>.portal-part。只新建、不打开已有的文件（O_EXCL 也不跟随符号链接）：
// 已有同名文件（上次异常退出留下的、用户自己的，或指向别处的链接）时不动它，改用 <目标>.<随机>.portal-part。
// 目标的名字太长、加不下后缀时用 .<随机>.portal-part。
func (s *Service) createPart(target loc, perm fs.FileMode) (loc, *os.File, error) {
	for i := range 4 {
		name := target.virtual + PartSuffix
		if i > 0 {
			name = target.virtual + "." + newID()[:8] + PartSuffix
		}
		if len(baseName(name)) > maxName {
			name = path.Join(parent(target.virtual), "."+newID()+PartSuffix)
		}
		part, err := s.fs.resolve(name)
		if err != nil {
			return loc{}, nil, err
		}
		f, err := part.b.OpenFile(part.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return loc{}, nil, err
		}
		return part, f, nil
	}
	return loc{}, nil, errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "%s%s", target.virtual, PartSuffix)
}

// checkVersion 检查编辑保存的目标仍是 want 这个版本的普通文件，返回它的权限位。
// 不跟随符号链接：链接会被保存替换成普通文件，所以不允许。
func checkVersion(target loc, want *portalv1.FileVersion) (fs.FileMode, error) {
	fi, err := target.b.Lstat(target.name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, errorf(portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED, "%s no longer exists", target.virtual)
	}
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() || uint64(fi.Size()) != want.GetSize() || fi.ModTime().UnixMilli() != want.GetModifiedAtUnixMs() {
		return 0, errorf(portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED, "%s", target.virtual)
	}
	return fi.Mode().Perm(), nil
}

// checkTarget 检查上传目标：不能是目录；不覆盖时不能已存在。
func checkTarget(target loc, overwrite bool) error {
	fi, err := target.b.Lstat(target.name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case fi.IsDir():
		return errorf(portalv1.ErrorCode_ERROR_CODE_IS_A_DIRECTORY, "%s", target.virtual)
	case !overwrite:
		return errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "%s", target.virtual)
	}
	return nil
}

// committedUpload 是提交成功的上传的结果。
type committedUpload struct {
	path  string
	size  uint64
	sum   []byte
	entry *portalv1.FileEntry
}

// committedKeep 是提交成功的结果保留多久。
const committedKeep = 10 * time.Minute

func (s *Service) keepCommitted(id string, u *committedUpload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.committed[id] = u
	time.AfterFunc(committedKeep, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.committed, id)
	})
}

func (s *Service) committedUpload(id string) *committedUpload {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.committed[id]
}

func (s *Service) uploadResume(c *Conn, id string, req *portalv1.UploadOpen) (*portalv1.UploadOpened, error) {
	if d := s.committedUpload(id); d != nil {
		if v, err := Clean(req.GetPath(), s.fs.windows); err != nil || v != d.path || req.GetSize() != d.size {
			return nil, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "resume does not match transfer %s", id)
		}
		return &portalv1.UploadOpened{TransferId: id, Offset: d.size}, nil
	}
	u, ok := s.lookup(id).(*upload)
	if !ok {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "transfer %s", id)
	}
	v, err := Clean(req.GetPath(), s.fs.windows)
	if err != nil {
		return nil, err
	}
	if v != u.target.virtual || req.GetSize() != u.size {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "resume does not match transfer %s", id)
	}
	u.mu.Lock()
	if u.state != stateOpen {
		u.mu.Unlock()
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "transfer %s", id)
	}
	old := u.att
	u.att, u.attached = nil, false
	// 原有通道上可能有写到一半的数据：截断到已确认写入的位置。
	err = u.f.Truncate(int64(u.written))
	if err == nil {
		_, err = u.f.Seek(int64(u.written), io.SeekStart)
	}
	u.notify, u.overwrite = c, req.GetOverwrite()
	u.startIdle(s.opts.UploadIdleTimeout)
	offset := u.written
	u.broadcast()
	u.mu.Unlock()
	if old != nil {
		old.close()
	}
	if err != nil {
		return nil, err
	}
	return &portalv1.UploadOpened{TransferId: id, Offset: offset}, nil
}

func (u *upload) attach(s *Service, controllerID string, sink Sink) (*File, error) {
	var ch *channel
	ch = s.track(controllerID, sink, func() { u.detach(ch, s.opts.UploadIdleTimeout) })
	u.mu.Lock()
	if u.state != stateOpen || u.att != nil || ch.closed.Load() {
		u.mu.Unlock()
		ch.close()
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "transfer %s already has a channel", u.id)
	}
	u.att, u.attached = ch, true
	u.idle.Stop()
	u.broadcast()
	u.mu.Unlock()
	return &File{ch: ch, write: func(b []byte) { u.write(ch, b) }}, nil
}

// detach 在通道关闭时调用：保留已写入的数据以便续传，闲置太久则作废。
func (u *upload) detach(ch *channel, idle time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.att != ch {
		return
	}
	u.att = nil
	if u.state == stateOpen {
		u.startIdle(idle)
	}
	u.broadcast()
}

func (u *upload) write(ch *channel, b []byte) {
	u.mu.Lock()
	if u.att != ch || ch.closed.Load() || u.state != stateOpen {
		u.mu.Unlock()
		return
	}
	var failed error
	if u.written+uint64(len(b)) > u.size {
		failed = errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "more data than the declared size %d", u.size)
	} else {
		n, err := u.f.Write(b)
		u.h.Write(b[:n])
		u.written += uint64(n)
		failed = err
	}
	if failed != nil {
		u.att = nil
		u.startIdle(ch.s.opts.UploadIdleTimeout)
	}
	written, notify := u.written, u.notify
	u.broadcast()
	u.mu.Unlock()
	if failed != nil {
		ch.close()
		notify.finished(u.id, failed, written)
	}
}

// abort 作废上传并删除 .portal-part。
func (u *upload) abort() {
	u.mu.Lock()
	if u.state == stateOpen {
		u.discard()
	}
	att := u.att
	u.att = nil
	u.mu.Unlock()
	if att != nil {
		att.close()
	}
}

// uploadCommit 等数据写够后校验并重命名。c 的通道关闭（Controller 离开或降为 View）时放弃，不再替它完成提交。
func (s *Service) uploadCommit(c *Conn, req *portalv1.UploadCommit) (*portalv1.FileEntry, error) {
	if d := s.committedUpload(req.GetTransferId()); d != nil && bytes.Equal(d.sum, req.GetSha256()) {
		return d.entry, nil
	}
	u, ok := s.lookup(req.GetTransferId()).(*upload)
	if !ok {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "transfer %s", req.GetTransferId())
	}
	if len(req.GetSha256()) != sha256.Size {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "sha256 must be 32 bytes")
	}
	u.mu.Lock()
	if u.committing {
		u.mu.Unlock()
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "transfer %s is already committing", u.id)
	}
	u.committing = true
	if err := u.waitComplete(s.opts.CommitTimeout, s.done, c.ch.done); err != nil {
		u.committing = false
		u.mu.Unlock()
		return nil, err
	}
	att := u.att
	u.att = nil
	entry, err := u.finish(s.fs, req.GetSha256())
	u.mu.Unlock()
	if err == nil {
		s.keepCommitted(u.id, &committedUpload{path: u.target.virtual, size: u.size, sum: req.GetSha256(), entry: entry})
	}
	s.remove(u.id)
	if att != nil {
		att.close()
	}
	return entry, err
}

// waitComplete 等待写入达到 size。调用与返回时都持有 u.mu。
// 数据通道可能比 commit 晚接入（两条通道各自打开），还没接入过时照常等待。
func (u *upload) waitComplete(timeout time.Duration, done, gone <-chan struct{}) error {
	for {
		select {
		case <-gone:
			return errorf(portalv1.ErrorCode_ERROR_CODE_CANCELLED, "fs channel closed")
		default:
		}
		switch {
		case u.state != stateOpen:
			return errorf(portalv1.ErrorCode_ERROR_CODE_CANCELLED, "transfer %s ended", u.id)
		case u.written == u.size:
			return nil
		case u.att == nil && u.attached:
			return errorf(portalv1.ErrorCode_ERROR_CODE_CANCELLED, "channel closed after %d of %d bytes", u.written, u.size)
		}
		changed, written := u.changed, u.written
		u.mu.Unlock()
		timer := time.NewTimer(timeout)
		timedOut := false
		select {
		case <-changed:
		case <-done:
		case <-gone:
		case <-timer.C:
			timedOut = true
		}
		timer.Stop()
		u.mu.Lock()
		if timedOut && u.written == written && u.state == stateOpen {
			return errorf(portalv1.ErrorCode_ERROR_CODE_CANCELLED, "no data for %s", timeout)
		}
	}
}

// finish 校验并把 .portal-part 重命名为目标。需持有 u.mu；之后传输结束。
func (u *upload) finish(fsys *FS, sum []byte) (*portalv1.FileEntry, error) {
	u.state = stateDone
	u.idle.Stop()
	u.broadcast()
	var err error
	if !bytes.Equal(u.h.Sum(nil), sum) {
		err = errorf(portalv1.ErrorCode_ERROR_CODE_CHECKSUM_MISMATCH, "sha256 mismatch")
	}
	switch {
	case err != nil:
	case u.expected != nil:
		// 编辑保存：上传期间目标被改过则不覆盖；保留原来的权限位（这时 .portal-part 按 0600 创建）。
		var mode fs.FileMode
		mode, err = checkVersion(u.target, u.expected)
		if err == nil && !fsys.windows {
			err = u.f.Chmod(mode)
		}
	default:
		err = checkTarget(u.target, u.overwrite)
		// 替换已有文件时保留它的权限位：0600 的不能变成别人可读，0755 的不能丢掉执行位。
		if mode, exists := targetMode(u.target); err == nil && exists && !fsys.windows {
			err = u.f.Chmod(mode)
		}
	}
	if cerr := u.f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = u.part.b.Rename(u.part.name, u.target.name)
	}
	if err != nil {
		_ = u.part.b.Remove(u.part.name)
		return nil, err
	}
	return fsys.entry(u.target, baseName(u.target.virtual))
}

// ===== 下载 =====

type download struct {
	id      string
	l       loc
	archive bool
	offset  uint64
	size    uint64
	mtime   int64
	notify  *Conn
	timer   *time.Timer

	mu      sync.Mutex
	started bool
	att     *channel
}

func (s *Service) downloadOpen(c *Conn, req *portalv1.DownloadOpen) (*portalv1.DownloadOpened, error) {
	l, err := s.fs.resolve(req.GetPath())
	if err != nil {
		return nil, err
	}
	if s.fs.drives && l.virtual == "/" {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "cannot download the drive list")
	}
	// 跟随符号链接：下载的是链接指向的内容（--root 下不能越界）。
	fi, err := l.b.Stat(l.name)
	if err != nil {
		return nil, err
	}
	d := &download{id: newID(), l: l, notify: c, mtime: fi.ModTime().UnixMilli(), offset: req.GetOffset()}
	switch {
	case fi.IsDir():
		if d.offset != 0 {
			return nil, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "archives cannot be resumed")
		}
		d.archive = true
	case !fi.Mode().IsRegular():
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "%s is not a regular file", l.virtual)
	default:
		d.size = uint64(fi.Size())
		if (req.GetExpectedSize() != 0 || req.GetExpectedModifiedAtUnixMs() != 0) &&
			(req.GetExpectedSize() != d.size || req.GetExpectedModifiedAtUnixMs() != d.mtime) {
			return nil, errorf(portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED, "%s", l.virtual)
		}
		if d.offset > d.size {
			return nil, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "offset beyond end of file")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_CANCELLED, "portal closed")
	}
	n := 0
	for _, t := range s.transfers {
		if _, ok := t.(*download); ok {
			n++
		}
	}
	if n >= maxDownloads {
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_RATE_LIMITED, "too many downloads")
	}
	// 在 s.mu 内设好定时器再放出 d：别人经 lookup（同样持 s.mu）拿到 d 时 timer 已经有了。
	d.timer = time.AfterFunc(s.opts.OpenTimeout, func() { d.expire(s) })
	s.transfers[d.id] = d
	return &portalv1.DownloadOpened{TransferId: d.id, Size: d.size, ModifiedAtUnixMs: d.mtime, Archive: d.archive}, nil
}

// expire 作废迟迟没有打开通道的下载。
func (d *download) expire(s *Service) {
	d.mu.Lock()
	expired := !d.started
	d.started = true
	d.mu.Unlock()
	if expired {
		s.remove(d.id)
	}
}

func (d *download) cancel(s *Service) {
	d.mu.Lock()
	d.started = true
	att := d.att
	d.mu.Unlock()
	d.timer.Stop()
	s.remove(d.id)
	if att != nil {
		att.close()
	}
}

func (d *download) attach(s *Service, controllerID string, sink Sink, maxMessage int) (*File, error) {
	ch := s.track(controllerID, sink, nil)
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		ch.close()
		return nil, errorf(portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS, "transfer %s already started", d.id)
	}
	d.started = true
	d.att = ch
	d.mu.Unlock()
	d.timer.Stop()
	go d.run(s, ch, maxMessage)
	return &File{ch: ch}, nil
}

func (d *download) run(s *Service, ch *channel, maxMessage int) {
	defer s.remove(d.id)
	w := &chunkWriter{ch: ch, buf: make([]byte, 0, maxMessage)}
	var err error
	if d.archive {
		err = writeArchive(w, d.l)
	} else {
		err = d.copyFile(w)
	}
	if err == nil {
		err = w.flush()
	}
	if errors.Is(err, errSend) || ch.closed.Load() {
		ch.close()
		return
	}
	// 先等对端确认收到，TransferFinished 尽量在最后一块数据之后到达。
	if dr, ok := ch.sink.(drainer); ok {
		dr.Drain(10 * time.Second)
	}
	d.notify.finished(d.id, err, w.n)
	ch.close()
}

func (d *download) copyFile(w io.Writer) error {
	f, err := d.l.b.Open(d.l.name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if uint64(fi.Size()) != d.size || fi.ModTime().UnixMilli() != d.mtime {
		return errorf(portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED, "%s", d.l.virtual)
	}
	if _, err := f.Seek(int64(d.offset), io.SeekStart); err != nil {
		return err
	}
	n, err := io.CopyN(w, f, int64(d.size-d.offset))
	if errors.Is(err, io.EOF) && uint64(n) < d.size-d.offset {
		return errorf(portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED, "%s shrank", d.l.virtual)
	}
	if err != nil {
		return err
	}
	// 发送期间被改写（长度可能不变）：对方拿到的是新旧混合的内容。
	if fi, err = f.Stat(); err != nil {
		return err
	}
	if uint64(fi.Size()) != d.size || fi.ModTime().UnixMilli() != d.mtime {
		return errorf(portalv1.ErrorCode_ERROR_CODE_FILE_CHANGED, "%s changed while downloading", d.l.virtual)
	}
	return nil
}

// chunkWriter 把字节流切成不超过 cap(buf) 的消息发送。
type chunkWriter struct {
	ch  *channel
	buf []byte
	n   uint64
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		k := min(len(p), cap(w.buf)-len(w.buf))
		w.buf = append(w.buf, p[:k]...)
		p = p[k:]
		written += k
		if len(w.buf) == cap(w.buf) {
			if err := w.flush(); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

func (w *chunkWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	// SCTP 发送时会复制数据，缓冲区可以复用。
	if w.ch.closed.Load() || w.ch.sink.Send(w.buf) != nil {
		return errSend
	}
	w.n += uint64(len(w.buf))
	w.buf = w.buf[:0]
	return nil
}

// writeArchive 把目录打包为 zip（store 模式）写入 w。跳过符号链接、特殊文件和无法读取的项。
func writeArchive(w io.Writer, dir loc) error {
	zw := zip.NewWriter(w)
	if err := addDir(zw, dir, "", true); err != nil {
		return err
	}
	return zw.Close()
}

func addDir(zw *zip.Writer, dir loc, prefix string, top bool) error {
	d, err := dir.b.Open(dir.name)
	if err != nil {
		if top {
			return err
		}
		return nil
	}
	names, err := d.Readdirnames(-1)
	_ = d.Close()
	if err != nil && top {
		return err
	}
	slices.Sort(names)
	for _, n := range names {
		c := dir.child(n)
		fi, err := c.b.Lstat(c.name)
		if err != nil {
			continue
		}
		name := prefix + n
		switch {
		case fi.IsDir():
			h := &zip.FileHeader{Name: name + "/", Modified: fi.ModTime()}
			h.SetMode(fi.Mode())
			if _, err := zw.CreateHeader(h); err != nil {
				return err
			}
			if err := addDir(zw, c, name+"/", false); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			if err := addFile(zw, c, name, fi); err != nil {
				return err
			}
		}
	}
	return nil
}

func addFile(zw *zip.Writer, l loc, name string, fi fs.FileInfo) error {
	f, err := l.b.Open(l.name)
	if err != nil {
		return nil // 无法读取：跳过
	}
	defer func() { _ = f.Close() }()
	h := &zip.FileHeader{Name: name, Method: zip.Store, Modified: fi.ModTime()}
	h.SetMode(fi.Mode())
	out, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return err
}
