// Package portal 是 Portal 的生命周期与 Controller 管理：进入流程、Join Code、Approval、Rotation、续连。
//
// 所有状态只在 Run 的 goroutine 上读写；外部命令与 Pion 回调都通过 post 投递到该 goroutine。
package portal

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"portal.vuiki.com/host/internal/audio"
	"portal.vuiki.com/host/internal/beacon"
	"portal.vuiki.com/host/internal/crypto"
	"portal.vuiki.com/host/internal/desktop"
	"portal.vuiki.com/host/internal/files"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
	"portal.vuiki.com/host/internal/shell"
)

// Protocol 是 Host 实现的协议版本。
var Protocol = &portalv1.ProtocolVersion{Major: 1, Minor: 0}

// Beacon 是 Portal 与 Beacon 的连接，由 beacon.Session 实现。
type Beacon interface {
	Events() <-chan beacon.Event
	Send(ctx context.Context, f *portalv1.HostFrame) error
}

// Config 是一次启动的参数。
type Config struct {
	Beacon   Beacon
	PortalID string
	// Link 由 portalId 与 fragment 拼出 Controller 打开的链接。
	Link         func(portalID, fragment string) string
	HostVersion  string
	Capabilities []portalv1.Capability
	// Access 是默认的 Access Level（--access）。
	Access   portalv1.AccessLevel
	Approve  bool
	OneTime  bool
	JoinCode bool
	// Shell 是 Shell Session 启动的 shell 路径（见 shell.Detect）。
	Shell string
	// FS 是 Files 访问的文件系统（--root 时限定在该目录内），由 Portal 负责关闭；nil 表示不限定。
	FS *files.FS
	// Desktop 是本机的采集编码实现；Capabilities 含 Desktop 时必须提供。
	Desktop desktop.Source
	// Input 是本机的输入注入实现；为 nil 时 Driver 只能观看。
	Input desktop.Input
	// Clipboard 是本机的系统剪贴板；为 nil 时不同步剪贴板。
	Clipboard desktop.Clipboard
	// Audio 是本机的系统音频采集；为 nil 时不转发 System Audio（--no-audio 或不支持）。只在 Desktop 开放时使用。
	Audio audio.Source

	// 以下可选，零值取默认。
	ApprovalTimeout time.Duration // 60 秒
	JoinTimeout     time.Duration // 等待 Join 之后第一个有效 Hello 的时间，30 秒
	HelloTimeout    time.Duration // 连上 Beacon 后等待第一个有效 Hello 或 JoinRequest 的时间，30 秒
	ICEWait         time.Duration // 等待 Beacon 下发 ICE 服务器的时间，5 秒
	DriverGrace     time.Duration // Driver 断开后保留输入权的时间，10 秒
	ResumeGrace     time.Duration // 断开后 resumeToken 仍可续连的时间，75 秒（协议的 60 秒加上 Beacon 发现断开的余量）
	WebRTC          *webrtc.API   // 默认每个 Controller 单独建一个，并做带宽估计（测试用来换成不带估计的 API）
}

// MaxJoinFailures 是连续失败多少次后暂停 Join Code。
const MaxJoinFailures = 5

// Portal 是运行中的 Portal。
type Portal struct {
	cfg     Config
	ctx     context.Context
	updates chan Update
	// cmds 是投递到事件循环的函数，按投递顺序执行，不丢弃；cmdReady 通知循环有新的投递。
	// Run 结束后（cmdStopped）不再接收。
	cmdMu      sync.Mutex
	cmds       []func()
	cmdReady   chan struct{}
	cmdStopped bool
	// outbox 是发往 Beacon 的帧，由 sendLoop 按顺序发送：Beacon 卡住时不占住事件循环。
	outbox chan outFrame
	// pubView、pubNotices 是还没交给界面的更新（见 publish）。
	pubMu      sync.Mutex
	pubView    *View
	pubNotices []*Notice
	pubReady   chan struct{}

	keys        [][]byte // keys[0] 为当前 portalKey，其余为 Rotation 之前的
	keyGen      uint64   // keys[0] 的代数，每次 Rotation 加一；keys[i] 的代数为 keyGen - i
	controllers map[string]*controller
	order       []string // 进入顺序
	resume      map[string]resumeEntry
	resumeGen   uint64
	seenHello   map[string]bool
	approvals   []string // 等待 Approval 的 controllerId，按到达顺序

	online    bool
	ice       *portalv1.IceServers
	turnQuota bool // Beacon 报告 TURN 配额已用完
	join      joinState
	shells    *shell.Manager
	files     *files.Service
	desktop   *desktop.Hub
	// audio 是 System Audio；Desktop 开放且 Config.Audio 不为 nil 时才有。
	audio  *audio.Hub
	driver driverState
	input  inputState
	clip   clipState
	cursor cursorState
}

type resumeEntry struct {
	access      portalv1.AccessLevel
	displayName string
	// controllerID 是持有该令牌的当前连接；为空表示已断开，等待续连。
	controllerID string
	// offline 标识这次断开：超过 ResumeGrace 仍未续连（offline 没变）时删除。
	offline uint64
}

// New 创建 Portal。调用 Run 开始运行。
func New(cfg Config) *Portal {
	if cfg.ApprovalTimeout == 0 {
		cfg.ApprovalTimeout = 60 * time.Second
	}
	if cfg.JoinTimeout == 0 {
		cfg.JoinTimeout = 30 * time.Second
	}
	if cfg.HelloTimeout == 0 {
		cfg.HelloTimeout = 30 * time.Second
	}
	if cfg.ICEWait == 0 {
		cfg.ICEWait = 5 * time.Second
	}
	if cfg.DriverGrace == 0 {
		cfg.DriverGrace = defaultDriverGrace
	}
	if cfg.ResumeGrace == 0 {
		cfg.ResumeGrace = defaultResumeGrace
	}
	if cfg.Access == portalv1.AccessLevel_ACCESS_LEVEL_UNSPECIFIED {
		cfg.Access = portalv1.AccessLevel_ACCESS_LEVEL_FULL
	}
	p := &Portal{
		cfg:         cfg,
		cmdReady:    make(chan struct{}, 1),
		outbox:      make(chan outFrame, outboxSize),
		pubReady:    make(chan struct{}, 1),
		updates:     make(chan Update, 64),
		keys:        [][]byte{crypto.NewPortalKey()},
		controllers: map[string]*controller{},
		resume:      map[string]resumeEntry{},
		seenHello:   map[string]bool{},
	}
	p.join.enabled = cfg.JoinCode
	if cfg.FS == nil {
		cfg.FS, _ = files.Open("")
		p.cfg.FS = cfg.FS
	}
	p.files = files.New(files.Options{FS: cfg.FS})
	if cfg.Desktop != nil {
		p.desktop = desktop.NewHub(cfg.Desktop)
		p.desktop.OnFallback(func(codec desktop.Codec, err error) {
			kind := NoticeAV1Fallback
			switch codec {
			case desktop.CodecHEVC:
				kind = NoticeHEVCFallback
			case desktop.CodecHEVC10:
				kind = NoticeHDRFallback
			}
			p.post(func() {
				p.publish(&Notice{Kind: kind, Err: err})
				// Host 不再支持 HDR：告诉网页，面板里不再显示这一项。
				if kind == NoticeHDRFallback {
					p.broadcastSettings(false)
				}
			})
		})
		desktop.OnOpenH264(func(err error) {
			p.post(func() { p.publish(&Notice{Kind: NoticeOpenH264, Err: err}) })
		})
		p.desktop.OnCursor(func(id string, c desktop.Cursor) {
			p.post(func() { p.onCursor(id, c) })
		})
		if cfg.Input != nil {
			p.input.queue = make(chan func(desktop.Input), inputQueueSize)
			p.input.urgentReady = make(chan struct{}, 1)
		}
		if cfg.Audio != nil {
			p.audio = audio.NewHub(cfg.Audio, p.onAudioStatus)
		}
	}
	p.shells = shell.NewManager(shell.Options{
		Shell:    cfg.Shell,
		OnChange: func() { p.post(p.onShellsChanged) },
		OnExit:   func(id string, code int) { p.post(func() { p.onShellExited(id, code) }) },
	})
	return p
}

// Updates 推送界面所需的状态与通知。Run 结束时关闭。
func (p *Portal) Updates() <-chan Update { return p.updates }

// ErrClosedByHost 表示 Host 主动关闭了 Portal。
var ErrClosedByHost = errors.New("portal closed")

// ClosedError 表示 Beacon 端的 Portal 已不可用。
type ClosedError struct {
	Reason portalv1.DisconnectReason
	Err    error
}

func (e *ClosedError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Reason.String()
}

func (e *ClosedError) Unwrap() error { return e.Err }

// Run 运行事件循环，直到 ctx 取消（关闭 Portal）或 Beacon 端的 Portal 不可用。
func (p *Portal) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.ctx = runCtx
	stop, abort, forwarded := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go p.forward(stop, abort, forwarded)
	defer p.stopForward(stop, abort, forwarded)
	defer p.stopCmds()
	go p.sendLoop(runCtx)
	p.startInput(runCtx)
	p.startClipboard(runCtx)
	p.publish(nil)
	events := p.cfg.Beacon.Events()
	for {
		select {
		case <-ctx.Done():
			p.shutdown()
			return ErrClosedByHost
		case <-p.cmdReady:
			p.cmdMu.Lock()
			batch := p.cmds
			p.cmds = nil
			p.cmdMu.Unlock()
			for _, f := range batch {
				f()
			}
		case e, ok := <-events:
			if !ok {
				p.closeAll()
				return &ClosedError{Err: errors.New("beacon session ended")}
			}
			if err := p.onBeacon(e); err != nil {
				p.closeAll()
				return err
			}
		}
	}
}

// post 把 f 投递到事件循环，按投递顺序执行；循环已结束时丢弃。不阻塞，可以在事件循环上调用。
func (p *Portal) post(f func()) {
	p.cmdMu.Lock()
	if p.cmdStopped {
		p.cmdMu.Unlock()
		return
	}
	p.cmds = append(p.cmds, f)
	p.cmdMu.Unlock()
	select {
	case p.cmdReady <- struct{}{}:
	default:
	}
}

func (p *Portal) stopCmds() {
	p.cmdMu.Lock()
	p.cmdStopped = true
	p.cmds = nil
	p.cmdMu.Unlock()
}

func (p *Portal) after(d time.Duration, f func()) {
	time.AfterFunc(d, func() { p.post(f) })
}

// outboxSize 是排队等待发往 Beacon 的帧数上限。超出时丢弃新帧，与离线时 Send 丢帧一样（信令与控制都有超时重试）。
const outboxSize = 256

type outFrame struct {
	f      *portalv1.HostFrame
	result chan<- error // 非 nil 时回报发送结果
}

// send 把帧排进发送队列，不阻塞。
func (p *Portal) send(f *portalv1.HostFrame) {
	select {
	case p.outbox <- outFrame{f: f}:
	default:
	}
}

func (p *Portal) sendLoop(ctx context.Context) {
	for {
		select {
		case o := <-p.outbox:
			err := p.cfg.Beacon.Send(ctx, o.f)
			if o.result != nil {
				o.result <- err
			}
		case <-ctx.Done():
			return
		}
	}
}

// closeWait 是关闭 Portal 时等待 Beacon 确认的时间。
const closeWait = 2 * time.Second

// shutdown 通知 Beacon 关闭 Portal，并等待 Beacon 断开连接（确认 Close 已送达）。
func (p *Portal) shutdown() {
	// 先释放按键：下面等 Beacon 最多要几秒。
	p.releaseInput()
	// 先通知 Beacon，让 Controller 收到 PORTAL_CLOSED，而不是先看到 P2P 断开再去续连。
	// Close 排在已排队的帧（如 Kick）之后发送。
	timeout := time.After(closeWait)
	result := make(chan error, 1)
	err := errors.New("beacon: close not sent")
	select {
	case p.outbox <- outFrame{f: &portalv1.HostFrame{Frame: &portalv1.HostFrame_Close{Close: &portalv1.Close{}}}, result: result}:
		select {
		case err = <-result:
		case <-timeout:
		}
	case <-timeout:
	}
	p.closeAll()
	if err != nil {
		return
	}
	for {
		select {
		case e, ok := <-p.cfg.Beacon.Events():
			if _, closed := e.(beacon.Closed); !ok || closed {
				return
			}
		case <-timeout:
			return
		}
	}
}

// closeAll 关闭所有连接，结束所有 Shell Session 与传输（删除未完成上传的 .portal-part）。
func (p *Portal) closeAll() {
	var closing sync.WaitGroup
	for _, c := range p.controllers {
		if c.upgrade != nil {
			c.upgrade.Stop()
		}
		if c.peer != nil {
			closing.Go(c.peer.Close)
		}
	}
	closed := make(chan struct{})
	go func() {
		closing.Wait()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(closeWait):
		// 有连接卡在 ICE 任务循环里（见 rtc.Peer.Do）：不等它，进程随后退出。
	}
	for c := range p.clip.subs {
		p.dropClip(c) // 结束各订阅的发送 goroutine
	}
	p.shells.Close()
	p.files.Close()
	if p.desktop != nil {
		p.desktop.Close()
	}
	if p.audio != nil {
		p.audio.Close()
	}
}

func (p *Portal) onBeacon(e beacon.Event) error {
	switch e := e.(type) {
	case beacon.Online:
		p.online = true
		p.join.onOnline(p)
		p.publish(&Notice{Kind: NoticeBeaconOnline})
	case beacon.Offline:
		p.online = false
		p.publish(&Notice{Kind: NoticeBeaconOffline})
	case beacon.Closed:
		return &ClosedError{Reason: e.Reason, Err: e.Err}
	case *portalv1.BeaconFrame:
		p.onFrame(e)
	}
	return nil
}

func (p *Portal) onFrame(f *portalv1.BeaconFrame) {
	switch v := f.GetFrame().(type) {
	case *portalv1.BeaconFrame_ControllerRoster:
		p.onRoster(v.ControllerRoster.GetControllers())
		p.join.onRoster(p, v.ControllerRoster.Nameplate)
	case *portalv1.BeaconFrame_ControllerJoined:
		p.onJoined(v.ControllerJoined)
	case *portalv1.BeaconFrame_ControllerLeft:
		p.onLeft(v.ControllerLeft.GetControllerId())
	case *portalv1.BeaconFrame_Envelope:
		p.onEnvelope(v.Envelope)
	case *portalv1.BeaconFrame_IceServers:
		p.onIceServers(v.IceServers)
	case *portalv1.BeaconFrame_NameplateAllocated:
		p.join.onAllocated(p, v.NameplateAllocated.GetNameplate())
	case *portalv1.BeaconFrame_NameplateResolved:
		p.join.onResolved(p, v.NameplateResolved.GetNameplate())
	case *portalv1.BeaconFrame_TurnQuotaExceeded:
		// Host 重连、有人被接纳时 Beacon 会重发，只提示一次。
		if !p.turnQuota {
			p.turnQuota = true
			p.publish(&Notice{Kind: NoticeTurnQuota})
		}
	}
}

// ===== Controller 列表 =====

func (p *Portal) onRoster(list []*portalv1.ControllerJoined) {
	online := map[string]bool{}
	for _, j := range list {
		online[j.GetControllerId()] = true
		p.onJoined(j)
	}
	for _, id := range slices.Clone(p.order) {
		if !online[id] {
			p.onLeft(id)
		}
	}
	p.publish(nil)
}

// validControllerID：controllerId 进入 AAD（"portal/v1|kind|from|to"），含 "|" 或等于 "host" 会让两个方向的 AAD 相同，
// 被 Beacon 拿来把 Hello 反射成 HelloReply。Beacon 分配 13 位 base32，这里放宽到 [A-Za-z0-9_-]{1,64}。
func validControllerID(id string) bool {
	if id == "" || len(id) > 64 || id == crypto.HostID {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func (p *Portal) onJoined(j *portalv1.ControllerJoined) {
	if !validControllerID(j.GetControllerId()) {
		return
	}
	if c, ok := p.controllers[j.GetControllerId()]; ok {
		c.wsOnline = true
		if c.restartOnline && c.peer != nil {
			peer := c.peer
			peer.Do(func() { _ = peer.RestartICE() })
		}
		c.restartOnline = false
		return
	}
	c := &controller{
		id: j.GetControllerId(), country: j.GetCountry(), region: j.GetRegion(), city: j.GetCity(),
		phase: phaseHello, wsOnline: true, arrived: time.Now(),
	}
	p.controllers[c.id] = c
	p.order = append(p.order, c.id)
	// 一直不发有效 Hello 的连接会占着 Beacon 的未接纳名额，到时踢掉。输对 Join Code 的由 JoinTimeout 处理。
	p.after(p.cfg.HelloTimeout, func() {
		if _, joining := p.join.awaiting[c.id]; joining || p.controllers[c.id] != c || c.phase != phaseHello || c.session != nil {
			return
		}
		p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Kick{Kick: &portalv1.Kick{ControllerId: c.id}}})
		p.remove(c.id)
		p.publish(nil)
	})
}

// onLeft 处理 Controller 与 Beacon 的连接断开。已建立 P2P 连接的 Controller 不受影响，
// 它的去留由 PeerConnection 决定。
func (p *Portal) onLeft(id string) {
	c, ok := p.controllers[id]
	if !ok {
		return
	}
	c.wsOnline = false
	if c.phase == phaseAdmitted && c.state == rtc.Connected {
		p.publish(nil)
		return
	}
	p.join.onControllerGone(p, id)
	if c := p.remove(id); c != nil && c.phase == phaseAdmitted {
		p.publish(&Notice{Kind: NoticeLeft, Controller: c.view()})
	} else {
		p.publish(nil)
	}
}

// remove 从列表中移除 Controller 并关闭其连接，不发布通知。
func (p *Portal) remove(id string) *controller {
	c, ok := p.controllers[id]
	if !ok {
		return nil
	}
	if p.desktop != nil {
		p.unwatch(c)
		if c.peer != nil && c.peer.Video() != nil {
			p.desktop.SetCodecs(c.peer.Video(), nil, "")
			p.desktop.SetAux(c.peer.Video(), nil)
		}
	}
	p.dropClip(c)
	if c.upgrade != nil {
		c.upgrade.Stop()
		c.upgrade = nil
	}
	if c.peer != nil {
		if c.superseded {
			// 等 Superseded 经 control 送达再关。
			time.AfterFunc(supersededLinger, c.peer.Close)
		} else {
			// 关闭也要等 ICE 任务循环手上的事做完（见 rtc.Peer.Do），不能占着这个 goroutine。
			go c.peer.Close()
		}
	}
	p.shells.DetachController(id)
	p.files.DetachController(id)
	delete(p.controllers, id)
	p.order = slices.DeleteFunc(p.order, func(x string) bool { return x == id })
	p.approvals = slices.DeleteFunc(p.approvals, func(x string) bool { return x == id })
	if e, ok := p.resume[string(c.resumeToken)]; ok && e.controllerID == id {
		p.resumeGen++
		gen, token := p.resumeGen, string(c.resumeToken)
		e.controllerID, e.offline = "", gen
		p.resume[token] = e
		p.after(p.cfg.ResumeGrace, func() {
			if e, ok := p.resume[token]; ok && e.controllerID == "" && e.offline == gen {
				delete(p.resume, token)
			}
		})
	}
	p.onRemovedDriver(c)
	p.syncInput()
	return c
}

// ===== 命令（可从任意 goroutine 调用）=====

// Rotate 作废当前链接与 Join Code，换发新的。
func (p *Portal) Rotate() { p.post(p.rotate) }

// Kick 踢出一个 Controller，并作废其 resumeToken。
func (p *Portal) Kick(id string) { p.post(func() { p.kick(id) }) }

// KickAll 踢出所有 Controller，并作废所有 resumeToken：包括已断开、还在续连窗口里的（它们不在列表中，没法单独踢）。
func (p *Portal) KickAll() {
	p.post(func() {
		for _, id := range slices.Clone(p.order) {
			p.kick(id)
		}
		clear(p.resume)
		if p.driver.token != "" {
			p.setDriver(nil)
		}
	})
}

// ToggleAccess 在 View 与 Full 之间切换。Desktop 未开放时 View 没有意义，不做切换。
func (p *Portal) ToggleAccess(id string) { p.post(func() { p.toggleAccess(id) }) }

// ResumeJoinCode 在连续失败暂停后重新启用 Join Code。
func (p *Portal) ResumeJoinCode() { p.post(func() { p.join.resume(p) }) }

// Decide 处理 Approval：access 为 UNSPECIFIED 表示拒绝。
func (p *Portal) Decide(id string, access portalv1.AccessLevel) {
	p.post(func() { p.decide(id, access) })
}

func (p *Portal) rotate() {
	p.keys = append([][]byte{crypto.NewPortalKey()}, p.keys...)
	p.keyGen++
	p.join.onRotate(p)
	p.publish(&Notice{Kind: NoticeRotated})
}

func (p *Portal) kick(id string) {
	c, ok := p.controllers[id]
	if !ok {
		return
	}
	if c.session != nil {
		p.sendSignal(c, &portalv1.SignalMessage{Message: &portalv1.SignalMessage_Kicked{Kicked: &portalv1.Kicked{}}})
	}
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Kick{Kick: &portalv1.Kick{ControllerId: id}}})
	if c.resumeToken != nil {
		delete(p.resume, string(c.resumeToken))
	}
	p.join.onControllerGone(p, id)
	p.remove(id)
	p.publish(&Notice{Kind: NoticeKicked, Controller: c.view()})
}

// supersededLinger 是通知旧连接已被取代之后，保留它的 P2P 连接的时间。
const supersededLinger = time.Second

// supersede 移除被同一 resumeToken 的新连接取代的旧连接。复制标签页会连同 resumeToken 一起复制：
// 不告知的话旧标签页会当成断线去续连，两个标签页互相踢，还会耗尽加入限额。
func (p *Portal) supersede(id string) {
	c, ok := p.controllers[id]
	if !ok {
		return
	}
	if c.session != nil {
		p.sendSignal(c, &portalv1.SignalMessage{Message: &portalv1.SignalMessage_Superseded{Superseded: &portalv1.Superseded{}}})
	}
	// 信令可能早已断开，只剩 P2P。
	if c.peer != nil && c.state == rtc.Connected {
		c.superseded = c.peer.SendControl(controlEvent(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_Superseded{Superseded: &portalv1.Superseded{}}})) == nil
	}
	p.send(&portalv1.HostFrame{Frame: &portalv1.HostFrame_Kick{Kick: &portalv1.Kick{ControllerId: id}}})
	p.remove(id)
}

func (p *Portal) toggleAccess(id string) {
	c, ok := p.controllers[id]
	if !ok || c.phase != phaseAdmitted || !slices.Contains(p.cfg.Capabilities, portalv1.Capability_CAPABILITY_DESKTOP) {
		return
	}
	if c.access == portalv1.AccessLevel_ACCESS_LEVEL_FULL {
		c.access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW
		// Shell 与 Files 只对 Full 开放：关闭它已接入的 shell:*、fs 与 file:* 通道。
		p.shells.DetachController(id)
		p.files.DetachController(id)
		p.dropClip(c)
		p.driver.requests = slices.DeleteFunc(p.driver.requests, func(x string) bool { return x == id })
		if p.isDriver(c) {
			p.setDriver(nil)
		}
	} else {
		c.access = portalv1.AccessLevel_ACCESS_LEVEL_FULL
	}
	if e, ok := p.resume[string(c.resumeToken)]; ok {
		e.access = c.access
		p.resume[string(c.resumeToken)] = e
	}
	if c.peer != nil {
		_ = c.peer.SendControl(&portalv1.ControlHostMessage{Message: &portalv1.ControlHostMessage_Event{Event: &portalv1.ControlEvent{
			Event: &portalv1.ControlEvent_AccessLevelChanged{AccessLevelChanged: &portalv1.AccessLevelChanged{AccessLevel: c.access}},
		}}})
	}
	p.publish(nil)
}

// Fragment 返回链接中 # 之后的部分（当前 portalKey 的 base64url）。
func Fragment(key []byte) string { return base64.RawURLEncoding.EncodeToString(key) }
