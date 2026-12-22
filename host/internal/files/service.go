package files

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

const (
	// MaxMessage 是单条消息（FsResponse 或文件数据块）的上限，实际取它与对端 max-message-size 中较小者。
	MaxMessage = 64 << 10
	minMessage = 4 << 10
	// maxUploads 是同时存在（含中断待续传）的上传数上限。
	maxUploads = 256
	// maxDownloads 是同时存在（含等待打开通道）的下载数上限。
	maxDownloads = 64
)

// Sink 是 Host → Controller 的一条 DataChannel。Send 可以阻塞（背压）。
type Sink interface {
	Send([]byte) error
	Close() error
}

// drainer 由能等待已发送数据被对端确认的 Sink 实现（rtc.Sender）。
type drainer interface {
	Drain(timeout time.Duration)
}

// Options 配置 Service。
type Options struct {
	FS *FS
	// OpenTimeout 是 DownloadOpen 之后等待 Controller 打开通道的时间，默认 60 秒。
	OpenTimeout time.Duration
	// CommitTimeout 是 UploadCommit 等待剩余数据、期间没有任何进展的最长时间，默认 60 秒。
	CommitTimeout time.Duration
	// UploadIdleTimeout 是没有接入通道的上传保留多久等待续传，默认 30 分钟。
	UploadIdleTimeout time.Duration
}

// Service 是一个 Portal 的 Files：fs 通道上的请求与全部传输。可从任意 goroutine 调用。
type Service struct {
	fs   *FS
	opts Options
	done chan struct{}

	mu        sync.Mutex
	transfers map[string]any // *upload 或 *download
	// committed 是刚提交成功的上传：响应可能随断线丢失，对方续传、再提交时原样回答，而不是报“已存在”。
	committed map[string]*committedUpload
	closed    bool

	// chMu 只保护 chans，持有时不获取其他锁。
	chMu     sync.Mutex
	chans    map[string]map[*channel]struct{} // controllerId → 打开的 fs / file:* 通道
	chClosed bool
}

// New 创建 Service，之后由它负责关闭 opts.FS。
func New(opts Options) *Service {
	if opts.OpenTimeout == 0 {
		opts.OpenTimeout = 60 * time.Second
	}
	if opts.CommitTimeout == 0 {
		opts.CommitTimeout = 60 * time.Second
	}
	if opts.UploadIdleTimeout == 0 {
		opts.UploadIdleTimeout = 30 * time.Minute
	}
	return &Service{
		fs: opts.FS, opts: opts, done: make(chan struct{}),
		transfers: map[string]any{}, committed: map[string]*committedUpload{}, chans: map[string]map[*channel]struct{}{},
	}
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func clampMessage(n int) int {
	if n <= 0 || n > MaxMessage {
		return MaxMessage
	}
	return max(n, minMessage)
}

// channel 是一条被跟踪的通道，按 Controller 登记，便于降为 View 或离开时统一关闭。
type channel struct {
	s            *Service
	controllerID string
	sink         Sink
	closed       atomic.Bool
	done         chan struct{}
	onClose      func()
}

// track 登记通道；Service 已关闭时返回的通道已处于关闭状态。
func (s *Service) track(controllerID string, sink Sink, onClose func()) *channel {
	c := &channel{s: s, controllerID: controllerID, sink: sink, done: make(chan struct{}), onClose: onClose}
	s.chMu.Lock()
	closed := s.chClosed
	if !closed {
		set := s.chans[controllerID]
		if set == nil {
			set = map[*channel]struct{}{}
			s.chans[controllerID] = set
		}
		set[c] = struct{}{}
	}
	s.chMu.Unlock()
	if closed {
		c.close()
	}
	return c
}

// close 关闭通道。可重复调用，不阻塞。
func (c *channel) close() {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	close(c.done)
	c.s.chMu.Lock()
	if set := c.s.chans[c.controllerID]; set != nil {
		delete(set, c)
		if len(set) == 0 {
			delete(c.s.chans, c.controllerID)
		}
	}
	c.s.chMu.Unlock()
	// Pion 关闭通道时可能同步回调 OnClose，不在调用方的上下文里关闭。
	go func() { _ = c.sink.Close() }()
	// onClose 要拿传输的锁，磁盘挂起时写盘会一直占着它：不能让调用方（Portal 的事件循环）跟着等。
	if c.onClose != nil {
		go c.onClose()
	}
}

// DetachController 关闭该 Controller 的全部 fs 与 file:* 通道（降为 View 或离开时）。
// 进行中的下载随之停止；上传保留，可以续传。
func (s *Service) DetachController(controllerID string) {
	s.chMu.Lock()
	var list []*channel
	for c := range s.chans[controllerID] {
		list = append(list, c)
	}
	s.chMu.Unlock()
	for _, c := range list {
		c.close()
	}
}

// Close 关闭所有通道，停止所有传输并删除未完成上传的 .portal-part。
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.done)
	transfers := s.transfers
	s.transfers = map[string]any{}
	s.mu.Unlock()

	s.chMu.Lock()
	s.chClosed = true
	var list []*channel
	for _, set := range s.chans {
		for c := range set {
			list = append(list, c)
		}
	}
	s.chMu.Unlock()
	for _, c := range list {
		c.close()
	}
	for _, t := range transfers {
		switch t := t.(type) {
		case *upload:
			t.abort()
		case *download:
			t.timer.Stop()
		}
	}
	_ = s.fs.Close()
}

func (s *Service) remove(id string) {
	s.mu.Lock()
	delete(s.transfers, id)
	s.mu.Unlock()
}

func (s *Service) lookup(id string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transfers[id]
}

// ===== fs 通道 =====

// Conn 是一条 fs 通道。请求按到达顺序逐个处理（UploadCommit 的等待除外）。
type Conn struct {
	s      *Service
	ch     *channel
	max    int
	queue  chan []byte
	sendMu sync.Mutex
}

// OpenFs 接入一条 fs 通道；maxMessage 是对端可接收的最大消息（0 表示未知）。
func (s *Service) OpenFs(controllerID string, sink Sink, maxMessage int) *Conn {
	c := &Conn{s: s, max: clampMessage(maxMessage), queue: make(chan []byte, 64)}
	c.ch = s.track(controllerID, sink, nil)
	go c.serve()
	return c
}

// Handle 处理通道上收到的一条消息；队列满时阻塞（对 Controller 形成背压）。
func (c *Conn) Handle(b []byte) {
	select {
	case c.queue <- b:
	case <-c.ch.done:
	}
}

// Close 在通道关闭时调用。
func (c *Conn) Close() { c.ch.close() }

func (c *Conn) serve() {
	for {
		select {
		case b := <-c.queue:
			if !c.ch.closed.Load() {
				c.handle(b)
			}
		case <-c.ch.done:
			return
		}
	}
}

func (c *Conn) send(r *portalv1.FsResponse) {
	b, err := proto.Marshal(r)
	if err != nil {
		// 编码不了也要回应，否则网页要等到超时，还会当成断线。
		b, err = proto.Marshal(&portalv1.FsResponse{Id: r.GetId(), Result: &portalv1.FsResponse_Error{
			Error: &portalv1.Error{Code: portalv1.ErrorCode_ERROR_CODE_INTERNAL, Message: "cannot encode response"},
		}})
		if err != nil {
			return
		}
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.ch.closed.Load() {
		return
	}
	if c.ch.sink.Send(b) != nil {
		go c.ch.close()
	}
}

func (c *Conn) reply(id uint32, err error, ok *portalv1.FsResponse) {
	if err != nil {
		c.send(&portalv1.FsResponse{Id: id, Result: &portalv1.FsResponse_Error{Error: protoError(err)}})
		return
	}
	ok.Id = id
	c.send(ok)
}

func ack() *portalv1.FsResponse {
	return &portalv1.FsResponse{Result: &portalv1.FsResponse_Ack{Ack: &portalv1.Ack{}}}
}

// finished 推送 TransferFinished。c 可以为 nil。
func (c *Conn) finished(id string, err error, n uint64) {
	if c == nil {
		return
	}
	c.send(&portalv1.FsResponse{Result: &portalv1.FsResponse_TransferFinished{TransferFinished: &portalv1.TransferFinished{
		TransferId: id, Error: protoError(err), Bytes: n,
	}}})
}

func (c *Conn) handle(b []byte) {
	req := &portalv1.FsRequest{}
	if proto.Unmarshal(b, req) != nil {
		return
	}
	id := req.GetId()
	fsys := c.s.fs
	switch r := req.GetRequest().(type) {
	case *portalv1.FsRequest_List:
		dir, err := fsys.List(r.List.GetPath())
		if err != nil {
			c.reply(id, err, nil)
			return
		}
		c.sendDirectory(id, dir)
	case *portalv1.FsRequest_Stat:
		e, err := fsys.Stat(r.Stat.GetPath())
		c.reply(id, err, &portalv1.FsResponse{Result: &portalv1.FsResponse_Entry{Entry: e}})
	case *portalv1.FsRequest_Mkdir:
		c.reply(id, fsys.Mkdir(r.Mkdir.GetPath()), ack())
	case *portalv1.FsRequest_Rename:
		c.reply(id, fsys.Rename(r.Rename.GetFrom(), r.Rename.GetTo()), ack())
	case *portalv1.FsRequest_Delete:
		// 递归删除可能很久，不阻塞后续请求（如列目录）。
		go func() { c.reply(id, fsys.Delete(r.Delete.GetPaths()), ack()) }()
	case *portalv1.FsRequest_UploadOpen:
		o, err := c.s.uploadOpen(c, r.UploadOpen)
		c.reply(id, err, &portalv1.FsResponse{Result: &portalv1.FsResponse_UploadOpened{UploadOpened: o}})
	case *portalv1.FsRequest_UploadCommit:
		// 等待剩余数据可能需要一段时间，不阻塞后续请求。
		go func() {
			e, err := c.s.uploadCommit(c, r.UploadCommit)
			c.reply(id, err, &portalv1.FsResponse{Result: &portalv1.FsResponse_Entry{Entry: e}})
		}()
	case *portalv1.FsRequest_DownloadOpen:
		o, err := c.s.downloadOpen(c, r.DownloadOpen)
		c.reply(id, err, &portalv1.FsResponse{Result: &portalv1.FsResponse_DownloadOpened{DownloadOpened: o}})
	case *portalv1.FsRequest_TransferCancel:
		c.reply(id, c.s.cancel(r.TransferCancel.GetTransferId()), ack())
	default:
		c.reply(id, errorf(portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown request"), nil)
	}
}

// sendDirectory 按消息大小上限把目录分成多条发送，除最后一条外 partial 为 true。
func (c *Conn) sendDirectory(id uint32, dir *portalv1.FsDirectory) {
	budget := c.max - 64 - len(dir.GetPath())
	part := func(entries []*portalv1.FileEntry, partial bool) {
		c.send(&portalv1.FsResponse{Id: id, Result: &portalv1.FsResponse_Directory{Directory: &portalv1.FsDirectory{
			Path: dir.GetPath(), Entries: entries, Partial: partial,
		}}})
	}
	var cur []*portalv1.FileEntry
	size := 0
	for _, e := range dir.GetEntries() {
		n := proto.Size(e) + 4 // 字段标签与长度前缀
		if len(cur) > 0 && size+n > budget {
			part(cur, true)
			cur, size = nil, 0
		}
		cur = append(cur, e)
		size += n
	}
	part(cur, false)
}

// ===== file:<transferId> 通道 =====

// File 是一条接入了传输的 file:<transferId> 通道。
type File struct {
	ch    *channel
	write func([]byte)
}

// Write 处理通道上收到的上传数据（下载通道上收到的数据被忽略）。
func (f *File) Write(b []byte) {
	if f.write != nil {
		f.write(b)
	}
}

// Close 在通道关闭时调用。
func (f *File) Close() { f.ch.close() }

// AttachFile 把 file:<transferId> 通道接入对应的传输：上传开始接收数据，下载开始发送。
func (s *Service) AttachFile(controllerID, transferID string, sink Sink, maxMessage int) (*File, error) {
	switch t := s.lookup(transferID).(type) {
	case *upload:
		return t.attach(s, controllerID, sink)
	case *download:
		return t.attach(s, controllerID, sink, clampMessage(maxMessage))
	}
	return nil, errorf(portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "transfer %s", transferID)
}

func (s *Service) cancel(id string) error {
	switch t := s.lookup(id).(type) {
	case *upload:
		s.remove(id)
		t.abort()
		return nil
	case *download:
		t.cancel(s)
		return nil
	}
	return errorf(portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "transfer %s", id)
}
