package tui

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	qrcode "github.com/skip2/go-qrcode"

	"portal.vuiki.com/host/internal/i18n"
	"portal.vuiki.com/host/internal/portal"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// highlightFor 是新进入的 Controller 高亮显示的时长。
const highlightFor = 5 * time.Second

var (
	dim     = lipgloss.NewStyle().Faint(true)
	bold    = lipgloss.NewStyle().Bold(true)
	good    = lipgloss.NewStyle().Foreground(lipgloss.Green)
	warn    = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
	accent  = lipgloss.NewStyle().Foreground(lipgloss.Cyan).Bold(true)
	newRow  = lipgloss.NewStyle().Foreground(lipgloss.Green).Bold(true)
	keyHint = lipgloss.NewStyle().Bold(true)
	modal   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Yellow).Padding(0, 2)
)

type updateMsg portal.Update

type doneMsg struct{}

type tickMsg time.Time

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// Options 是界面的附加信息。
type Options struct {
	// User 是运行 Portal 的系统用户，用于 Full 等级的提示。
	User string
	// Disabled 是被禁用的 Capability 及原因，显示在开放列表之后。
	Disabled []string
	// AudioOff 是 System Audio 被禁用的原因（--no-audio、本机不支持）；为空时按 View.Audio 显示。
	AudioOff string
	// Insecure 表示以明文 http 访问远端的 Beacon。
	Insecure bool
}

type model struct {
	p    *portal.Portal
	opts Options

	view     portal.View
	ready    bool
	selected string
	notice   string
	noticeAt time.Time
	now      time.Time
	width    int
	height   int

	qrLink string
	qr     string

	// approvalID 是弹窗当前显示的 Approval，approvalAt 是它出现的时刻：刚换成下一个时短时间内不接受 f / v / n，
	// 免得按给上一个（刚超时离开）的键落到下一个上。
	approvalID string
	approvalAt time.Time
}

// approvalGuard 是弹窗换人后忽略按键的时间。
const approvalGuard = 500 * time.Millisecond

// Run 运行全屏界面，直到用户按 Ctrl+C 或 updates 关闭。
func Run(ctx context.Context, p *portal.Portal, opts Options) error {
	m := &model{p: p, opts: opts, now: time.Now()}
	prog := tea.NewProgram(m, tea.WithContext(ctx))
	go func() {
		for u := range p.Updates() {
			prog.Send(updateMsg(u))
		}
		prog.Send(doneMsg{})
	}()
	_, err := prog.Run()
	if errors.Is(err, tea.ErrInterrupted) || errors.Is(err, tea.ErrProgramKilled) {
		return nil
	}
	return err
}

func (m *model) Init() tea.Cmd { return tick() }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case updateMsg:
		first := len(m.view.Controllers) == 0
		m.view, m.ready = msg.View, true
		m.updateQR()
		if id := m.firstApproval(); id != m.approvalID {
			m.approvalID, m.approvalAt = id, time.Now()
		}
		// Join Code 的变化直接体现在上方的字段里。
		if msg.Notice != nil && msg.Notice.Kind != portal.NoticeJoinCode {
			if s := noticeText(msg.Notice, m.view); s != "" {
				m.notice, m.noticeAt = s, time.Now()
			}
		}
		m.fixSelection(first)
	case doneMsg:
		return m, tea.Quit
	case tickMsg:
		m.now = time.Time(msg)
		return m, tick()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		return m, m.onKey(msg)
	}
	return m, nil
}

// fixSelection 在列表变化后更新选中项。只在列表原来为空（first）时自动选中：选中的人离开后不跳到别人身上，
// 否则紧接着按下的 k 会踢错人；用方向键重新选。
func (m *model) fixSelection(first bool) {
	cs := m.view.Controllers
	if slices.ContainsFunc(cs, func(c portal.ControllerView) bool { return c.ID == m.selected }) {
		return
	}
	m.selected = ""
	if first && len(cs) > 0 {
		m.selected = cs[len(cs)-1].ID
	}
}

// grantTarget 返回 g 要交给谁：选中的人在申请就给他，否则给最先申请的人；没有人申请时给选中的人。
func (m *model) grantTarget() string {
	target := m.selected
	for i := len(m.view.Controllers) - 1; i >= 0; i-- {
		if c := m.view.Controllers[i]; c.DriverRequested {
			if c.ID == m.selected {
				return c.ID
			}
			target = c.ID
		}
	}
	return target
}

func (m *model) moveSelection(delta int) {
	cs := m.view.Controllers
	if m.selected == "" && len(cs) > 0 {
		m.selected = cs[0].ID
		if delta < 0 {
			m.selected = cs[len(cs)-1].ID
		}
		return
	}
	for i, c := range cs {
		if c.ID == m.selected {
			m.selected = cs[min(max(i+delta, 0), len(cs)-1)].ID
			return
		}
	}
}

func (m *model) desktop() bool {
	return slices.Contains(m.view.Capabilities, portalv1.Capability_CAPABILITY_DESKTOP)
}

func (m *model) onKey(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" {
		return tea.Quit
	}
	// Approval 弹窗只占用 f / v / n：其他快捷键照常生效，链接泄露后被连接请求刷屏时仍能 Rotation、踢人、收回输入权。
	if len(m.view.Approvals) > 0 {
		id := m.view.Approvals[0].ID
		if key == "f" || key == "v" || key == "n" {
			if id != m.approvalID || time.Since(m.approvalAt) < approvalGuard {
				return nil
			}
		}
		switch key {
		case "f":
			m.p.Decide(id, portalv1.AccessLevel_ACCESS_LEVEL_FULL)
			return nil
		case "v":
			if m.desktop() {
				m.p.Decide(id, portalv1.AccessLevel_ACCESS_LEVEL_VIEW)
			}
			return nil
		case "n":
			m.p.Decide(id, portalv1.AccessLevel_ACCESS_LEVEL_UNSPECIFIED)
			return nil
		}
	}
	switch key {
	case "r":
		m.p.Rotate()
	case "k":
		if m.selected != "" {
			m.p.Kick(m.selected)
		}
	case "K":
		m.p.KickAll()
	case "l":
		if m.selected != "" && m.desktop() {
			m.p.ToggleAccess(m.selected)
		}
	case "d":
		if m.desktop() {
			m.p.ToggleDriverLock()
		}
	case "g":
		if id := m.grantTarget(); id != "" && m.desktop() {
			m.p.GrantDriver(id)
		}
	case "j":
		m.p.ResumeJoinCode()
	case "up":
		m.moveSelection(-1)
	case "down":
		m.moveSelection(1)
	}
	return nil
}

func (m *model) firstApproval() string {
	if len(m.view.Approvals) == 0 {
		return ""
	}
	return m.view.Approvals[0].ID
}

// updateQR 在链接变化时重新生成二维码（在 Update 里做：View 不改模型）。
func (m *model) updateQR() {
	if m.qrLink == m.view.Link {
		return
	}
	m.qrLink, m.qr = m.view.Link, ""
	if q, err := qrcode.New(m.view.Link, qrcode.Low); err == nil {
		m.qr = strings.TrimRight(q.ToSmallString(false), "\n")
	}
}

// label 渲染左侧标签列，宽度取所有标签中最宽者。
func label(s string) string {
	w := 0
	for _, id := range []string{"label.link", "label.joinCode", "label.capabilities", "label.access", "label.audio", "approval.name", "approval.location", "approval.code"} {
		w = max(w, lipgloss.Width(i18n.T(id)))
	}
	return dim.Render(pad(s, w+2))
}

func (m *model) View() tea.View {
	if !m.ready {
		return tea.NewView("")
	}
	v := m.view
	var b strings.Builder
	// 超出终端宽度的行会被渲染器直接截掉，所以都先折行。
	line := func(s string) {
		if m.width > 0 && lipgloss.Width(s) > m.width {
			s = lipgloss.Wrap(s, m.width, "")
		}
		b.WriteString(s + "\n")
	}

	status := good.Render("● " + i18n.T("beacon.online"))
	if !v.Online {
		status = warn.Render("○ " + i18n.T("beacon.offline"))
	}
	head := bold.Render("Portal") + "  " + status + "\n\n"

	line(m.linkText(v.Link))
	join := joinText(v)
	switch v.Join {
	case portal.JoinActive:
		join = accent.Render(join)
	case portal.JoinPaused:
		join = warn.Render(join)
	default:
		join = dim.Render(join)
	}
	line(label(i18n.T("label.joinCode")) + join)
	caps := capabilities(v.Capabilities)
	if len(m.opts.Disabled) > 0 {
		caps += dim.Render("  (" + strings.Join(m.opts.Disabled, "; ") + ")")
	}
	line(label(i18n.T("label.capabilities")) + caps)
	line(label(i18n.T("label.access")) + accessModes(v))
	if openToAll(v) {
		line(warn.Render("! " + i18n.T("warn.full", "User", m.opts.User)))
	}
	if m.opts.Insecure {
		line(warn.Render("! " + i18n.T("warn.insecureBeacon")))
	}
	if m.desktop() {
		switch v.Input {
		case portal.InputNoPermission:
			line(warn.Render("! " + i18n.T("warn.inputPermission")))
		case portal.InputUnsupported:
			line(warn.Render("! " + i18n.T("warn.inputUnsupported")))
		}
		line(label(i18n.T("label.audio")) + m.audioText(v))
	}
	if v.TurnQuotaExceeded {
		line(warn.Render("! " + i18n.T("notice.turnQuota")))
	}
	line("")

	// Approval 弹窗显示在已连接列表上方，不替换它：等待 Approval 时 Host 仍能看到并处置已连接的 Controller。
	if len(v.Approvals) > 0 {
		line(m.approvalView(v))
		line("")
	}
	title := bold.Render(i18n.T("controllers.title", "Count", len(v.Controllers)))
	if v.DriverLocked {
		title += "  " + warn.Render(i18n.T("driver.locked"))
	}
	line(title)
	if len(v.Controllers) == 0 {
		line(dim.Render("  " + i18n.T("controllers.empty")))
	}
	for _, c := range v.Controllers {
		cursor := "  "
		if c.ID == m.selected {
			cursor = "› "
		}
		row := pad(truncate(name(c), 20), 21) + pad(truncate(location(c), 24), 25) + pad(accessName(c.Access), 7) + pad(routeName(c), routeWidth()+1)
		// 先给整行高亮，再接带颜色的标签：标签自己的样式结尾会重置，嵌在高亮里面会让后面的高亮断掉。
		if m.now.Sub(c.AdmittedAt) < highlightFor {
			row = newRow.Render(row)
		}
		switch {
		case c.Driver:
			row += accent.Render(i18n.T("tag.driver"))
		case c.DriverRequested:
			row += warn.Render(i18n.T("tag.requesting"))
		}
		line(cursor + row)
	}
	line("")
	if m.notice != "" && m.now.Sub(m.noticeAt) < 10*time.Second {
		line(m.notice)
	} else {
		line("")
	}
	line(m.keys())
	// 终端放不下（太矮或太窄）时不显示二维码：折行后扫不出来，也不能把下面的内容挤出屏幕。
	body := b.String()
	if qr := m.qr; qr != "" && (m.height == 0 || m.height >= lipgloss.Height(head+qr+"\n"+body)) && (m.width == 0 || m.width >= lipgloss.Width(qr)) {
		head += qr + "\n"
	}
	view := tea.NewView(head + body)
	// 备用屏幕：退出后链接（含 portalKey）、二维码与 Join Code 不留在终端的滚动记录里。
	view.AltScreen = true
	return view
}

// linkText 是链接一栏。放不下时链接另起一行、从行首按终端宽度硬折行：截断的话 portalKey 不完整，复制出来无效。
// 每一段都带完整链接的 OSC 8 超链接，支持的终端里可以直接点开或复制链接地址。
func (m *model) linkText(link string) string {
	l, style := label(i18n.T("label.link")), accent.Hyperlink(link)
	if m.width <= 0 || lipgloss.Width(l)+len(link) <= m.width {
		return l + style.Render(link)
	}
	rows := []string{l}
	for part := range slices.Chunk([]byte(link), m.width) { // 链接只含 ASCII
		rows = append(rows, style.Render(string(part)))
	}
	return strings.Join(rows, "\n")
}

// routeWidth 是连接方式一列的宽度（各语言里最宽的那个）。
func routeWidth() int {
	w := 0
	for _, id := range []string{"route.connecting", "route.turn", "route.direct"} {
		w = max(w, lipgloss.Width(i18n.T(id)))
	}
	return w
}

// audioText 是 System Audio 的状态：正在转发时醒目显示，让 Host 知道自己的声音正被听到。
func (m *model) audioText(v portal.View) string {
	switch {
	case m.opts.AudioOff != "":
		return dim.Render(i18n.T("audio.disabled", "Reason", m.opts.AudioOff))
	case v.Audio == portal.AudioActive:
		return good.Render(i18n.T("audio.active"))
	case v.Audio == portal.AudioIdle:
		return dim.Render(i18n.T("audio.idle"))
	}
	return dim.Render(i18n.T("audio.disabled", "Reason", i18n.T("reason.audioUnsupported")))
}

func (m *model) approvalView(v portal.View) string {
	a := v.Approvals[0]
	left := max(0, int(math.Ceil(a.ApprovalDeadline.Sub(m.now).Seconds())))
	rows := []string{
		bold.Render(i18n.T("approval.title")) + "  " + dim.Render(i18n.T("approval.remaining", "Seconds", left)),
		"",
		label(i18n.T("approval.name")) + name(a),
		label(i18n.T("approval.location")) + location(a),
		label(i18n.T("approval.code")) + accent.Render(a.VerificationCode) + "  " + dim.Render(i18n.T("approval.codeHint")),
		"",
	}
	choices := keyHint.Render("f") + " " + i18n.T("key.full")
	if m.desktop() {
		choices += "   " + keyHint.Render("v") + " " + i18n.T("key.view")
	}
	choices += "   " + keyHint.Render("n") + " " + i18n.T("key.reject")
	rows = append(rows, choices)
	if len(v.Approvals) > 1 {
		rows = append(rows, dim.Render(i18n.T("approval.more", "Count", len(v.Approvals)-1)))
	}
	out := modal.Render(strings.Join(rows, "\n"))
	if m.width > 0 && lipgloss.Width(out) > m.width {
		// 在边框里面折行。
		out = modal.Width(m.width).Render(strings.Join(rows, "\n"))
	}
	return out
}

func (m *model) keys() string {
	type hint struct{ key, text string }
	hints := []hint{{"r", i18n.T("key.rotate")}}
	if len(m.view.Controllers) > 0 {
		hints = append(hints, hint{"k", i18n.T("key.kick")}, hint{"K", i18n.T("key.kickAll")})
		if m.desktop() {
			hints = append(hints, hint{"l", i18n.T("key.access")}, hint{"g", i18n.T("key.grantDriver")})
		}
	}
	if m.desktop() {
		if m.view.DriverLocked {
			hints = append(hints, hint{"d", i18n.T("key.unlockDriver")})
		} else {
			hints = append(hints, hint{"d", i18n.T("key.revokeDriver")})
		}
	}
	if m.view.Join == portal.JoinPaused {
		hints = append(hints, hint{"j", i18n.T("key.join")})
	}
	hints = append(hints, hint{"ctrl+c", i18n.T("key.quit")})
	parts := make([]string, len(hints))
	for i, h := range hints {
		parts[i] = keyHint.Render(h.key) + " " + dim.Render(h.text)
	}
	return strings.Join(parts, "   ")
}

// pad 按显示宽度（而非字符数）在右侧补空格。
func pad(s string, n int) string {
	return s + strings.Repeat(" ", max(0, n-lipgloss.Width(s)))
}

func truncate(s string, n int) string {
	if lipgloss.Width(s) <= n {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r))+1 > n {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}
