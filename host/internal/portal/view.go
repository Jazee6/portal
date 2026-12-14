package portal

import (
	"time"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
)

// NoticeKind 是需要提示 Host 的事件。
type NoticeKind int

const (
	NoticeBeaconOnline NoticeKind = iota + 1
	NoticeBeaconOffline
	// NoticeAdmitted：Controller 已进入（含续连，见 ControllerView.Resumed）。
	NoticeAdmitted
	// NoticeConnected：WebRTC 连接已建立。
	NoticeConnected
	NoticeLeft
	NoticeKicked
	NoticeApprovalRequested
	NoticeRejected
	NoticeApprovalTimeout
	NoticeRotated
	// NoticeJoinCode：Join Code 已更换。
	NoticeJoinCode
	NoticeJoinPaused
	// NoticeDriverRequested：有 Controller 申请输入权。
	NoticeDriverRequested
	// NoticeAV1Fallback：AV1 编码器打不开或运行中出错，之后只用 H.264（见 Notice.Err）。
	NoticeAV1Fallback
	// NoticeHDRFallback：HEVC Main10 编码器打不开或运行中出错，之后不再用 HDR（见 Notice.Err）。
	NoticeHDRFallback
	// NoticeOpenH264：没有硬件编码器，Desktop 用上了 OpenH264；Err 非空时是加载（下载）失败。
	NoticeOpenH264
	// NoticeAudioError：打不开 System Audio 的采集（见 Notice.Err），下次有人收听时重试。
	NoticeAudioError
	// NoticeTurnQuota：本 Portal 用完了 Beacon 的 TURN 配额，需要中继的连接会断开（每个 Portal 只提示一次）。
	NoticeTurnQuota
	NoticeError
)

// Notice 是一条事件通知。
type Notice struct {
	Kind       NoticeKind
	Controller ControllerView
	Err        error
}

// JoinStatus 是 Join Code 的状态。
type JoinStatus int

const (
	JoinDisabled JoinStatus = iota
	// JoinWaiting：正在向 Beacon 申请编号。
	JoinWaiting
	JoinActive
	JoinPaused
)

// ControllerView 是 Controller 的只读快照。
type ControllerView struct {
	ID        string
	Name      string
	Country   string
	Region    string
	City      string
	Phase     Phase
	Access    portalv1.AccessLevel
	Resumed   bool
	Connected bool
	Route     rtc.Route
	// Driver 表示该 Controller 持有输入权。
	Driver bool
	// DriverRequested 表示该 Controller 正在申请输入权。
	DriverRequested  bool
	Arrived          time.Time
	AdmittedAt       time.Time
	VerificationCode string
	ApprovalDeadline time.Time
}

// View 是界面所需的完整状态。
type View struct {
	PortalID     string
	Link         string
	JoinCode     string
	Join         JoinStatus
	JoinFailures int
	Online       bool
	Capabilities []portalv1.Capability
	Access       portalv1.AccessLevel
	Approve      bool
	OneTime      bool
	// DriverLocked：Host 已收回并锁定输入权。
	DriverLocked bool
	// Input 是 Host 能否注入 Driver 的输入（Desktop 开放时才有意义）。
	Input InputStatus
	// Audio 是 System Audio 的状态。
	Audio AudioStatus
	// TurnQuotaExceeded：Beacon 已吊销本 Portal 的 TURN 凭证，只剩 P2P 直连。
	TurnQuotaExceeded bool
	// Controllers 是已接纳的 Controller，按进入顺序。
	Controllers []ControllerView
	// Approvals 是等待 Approval 的 Controller，按到达顺序。
	Approvals []ControllerView
}

// Update 是推送给界面的一次更新。
type Update struct {
	View   View
	Notice *Notice
}

func (c *controller) view() ControllerView {
	v := ControllerView{
		ID: c.id, Name: c.displayName, Country: c.country, Region: c.region, City: c.city,
		Phase: c.phase, Access: c.access, Resumed: c.resumed,
		Connected: c.state == rtc.Connected, Route: c.route,
		Arrived: c.arrived, AdmittedAt: c.admittedAt, ApprovalDeadline: c.approvalDeadline,
	}
	if c.session != nil {
		v.VerificationCode = c.session.VerificationCode
	}
	return v
}

func (p *Portal) view() View {
	v := View{
		PortalID:     p.cfg.PortalID,
		Link:         p.cfg.Link(p.cfg.PortalID, Fragment(p.keys[0])),
		JoinCode:     p.join.code(),
		JoinFailures: p.join.failures,
		Online:       p.online,
		Capabilities: p.cfg.Capabilities,
		Access:       p.cfg.Access,
		Approve:      p.cfg.Approve,
		OneTime:      p.cfg.OneTime,
		DriverLocked: p.driver.locked,
		Input:        p.inputStatus(),
		Audio:        p.audioStatus(),

		TurnQuotaExceeded: p.turnQuota,
	}
	switch {
	case !p.join.enabled:
		v.Join = JoinDisabled
	case p.join.paused:
		v.Join = JoinPaused
	case v.JoinCode == "":
		v.Join = JoinWaiting
	default:
		v.Join = JoinActive
	}
	for _, id := range p.order {
		if c := p.controllers[id]; c.phase == phaseAdmitted {
			cv := c.view()
			cv.Driver = p.isDriver(c)
			cv.DriverRequested = p.isRequesting(c)
			v.Controllers = append(v.Controllers, cv)
		}
	}
	for _, id := range p.approvals {
		if c, ok := p.controllers[id]; ok {
			v.Approvals = append(v.Approvals, c.view())
		}
	}
	return v
}

func (p *Portal) publish(n *Notice) {
	p.updates <- Update{View: p.view(), Notice: n}
}
