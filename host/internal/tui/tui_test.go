package tui

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"portal.vuiki.com/host/internal/i18n"
	"portal.vuiki.com/host/internal/portal"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
)

// 等待 Approval 时已连接的 Controller 仍然可见，快捷键提示里仍有 Rotation 与踢人。
func TestApprovalKeepsControllersVisible(t *testing.T) {
	i18n.Set("en")
	m := &model{ready: true, now: time.Now(), view: portal.View{
		Link:        "https://example.test/#k",
		Controllers: []portal.ControllerView{{ID: "a", Name: "laptop-alice"}},
		Approvals:   []portal.ControllerView{{ID: "b", Name: "phone-mallory", ApprovalDeadline: time.Now().Add(time.Minute)}},
	}}
	out := m.View().Content
	for _, want := range []string{"laptop-alice", "phone-mallory", i18n.T("approval.title"), i18n.T("key.rotate"), i18n.T("key.kickAll")} {
		if !strings.Contains(out, want) {
			t.Errorf("view is missing %q:\n%s", want, out)
		}
	}
}

// 地区与错误文本里的控制字符（ANSI / OSC 转义、换行、Bidi 覆盖）不能原样输出到终端。
func TestCleanStripsControlCharacters(t *testing.T) {
	got := location(portal.ControllerView{Country: "JP", City: "To\x1b]0;pwned\x07kyo\n\u202e"})
	if strings.ContainsAny(got, "\x1b\x07\n\u202e") {
		t.Fatalf("location = %q", got)
	}
}

// 弹窗刚换成下一个 Approval 时不接受 f / v / n（m.p 为 nil：真的调用 Decide 会 panic）。
func TestApprovalKeyGuard(t *testing.T) {
	m := &model{ready: true, view: portal.View{Approvals: []portal.ControllerView{{ID: "b"}}}}
	m.approvalID, m.approvalAt = "b", time.Now()
	for _, k := range []string{"f", "v", "n"} {
		m.onKey(tea.KeyPressMsg{Code: rune(k[0]), Text: k})
	}
	// 显示的还是上一个（Update 还没处理到）：也不接受。
	m.approvalID, m.approvalAt = "a", time.Now().Add(-time.Second)
	m.onKey(tea.KeyPressMsg{Code: 'f', Text: "f"})
}

// 各种连接方式的行宽相同，后面的 Driver 标签对齐（"Connecting" 比旧的 8 列宽）。
func TestControllerRowsAligned(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		i18n.Set(lang)
		m := &model{ready: true, now: time.Now(), view: portal.View{
			Link: "https://example.test/#k",
			Controllers: []portal.ControllerView{
				{ID: "a", Name: "alpha", Connected: true, Route: rtc.RouteDirect, Driver: true},
				{ID: "b", Name: "beta", Connected: true, Route: rtc.RouteTURN, Driver: true},
				{ID: "c", Name: "gamma", Driver: true},
			},
		}}
		widths := map[int]bool{}
		for _, l := range strings.Split(m.View().Content, "\n") {
			for _, n := range []string{"alpha", "beta", "gamma"} {
				if strings.Contains(l, n) {
					widths[lipgloss.Width(l)] = true
				}
			}
		}
		if len(widths) != 1 {
			t.Errorf("%s：行宽不一致 %v", lang, widths)
		}
	}
	i18n.Set("en")
}

// 经真正的渲染器输出到 80×24：渲染器会截掉超宽的行，链接必须完整。
func TestLinkNotTruncated(t *testing.T) {
	link := "https://portal.vuiki.com/p/abcdefghij#" + strings.Repeat("k", 39) + "TAIL"
	for _, lang := range []string{"en", "zh"} {
		i18n.Set(lang)
		m := &model{now: time.Now(), opts: Options{User: "alice"}}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		var out bytes.Buffer
		prog := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(&out), tea.WithWindowSize(80, 24))
		go func() {
			prog.Send(updateMsg{View: portal.View{Link: link, Access: portalv1.AccessLevel_ACCESS_LEVEL_FULL}})
			time.Sleep(200 * time.Millisecond)
			prog.Send(doneMsg{})
		}()
		if _, err := prog.Run(); err != nil {
			t.Fatal(err)
		}
		cancel()
		// 去掉 OSC 8（里面有完整链接）与其他转义，只看屏幕上的字。
		text := regexp.MustCompile("\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)|\x1b\\[[0-9;?>=]*[A-Za-z]").ReplaceAllString(out.String(), "")
		text = strings.NewReplacer("\r", "", "\n", "").Replace(text)
		if !strings.Contains(text, link) {
			t.Errorf("%s：链接不完整：%q", lang, text)
		}
	}
	i18n.Set("en")
}

// 每一行都不超过终端宽度，总高度不超过终端（二维码放不下时不显示）。
func TestViewFitsTerminal(t *testing.T) {
	i18n.Set("en")
	link := "https://portal.vuiki.com/p/abcdefghij#" + strings.Repeat("k", 43)
	for _, size := range [][2]int{{60, 24}, {80, 24}, {80, 40}, {120, 60}} {
		m := &model{now: time.Now(), width: size[0], height: size[1], opts: Options{User: "alice"}}
		m.Update(updateMsg{View: portal.View{Link: link, Access: portalv1.AccessLevel_ACCESS_LEVEL_FULL, TurnQuotaExceeded: true}})
		out := m.View().Content
		if w, h := lipgloss.Width(out), lipgloss.Height(out); w > size[0] || h > size[1] {
			t.Errorf("%v：内容为 %d×%d", size, w, h)
		}
		if has := strings.Contains(out, m.qr); has != (size[1] == 60) {
			t.Errorf("%v：二维码显示 = %v", size, has)
		}
		m.view.Approvals = []portal.ControllerView{{ID: "b", Name: strings.Repeat("n", 60), VerificationCode: "123456"}}
		if w := lipgloss.Width(m.View().Content); w > size[0] {
			t.Errorf("%v：有 Approval 弹窗时宽 %d", size, w)
		}
		for l := range strings.SplitSeq(m.approvalView(m.view), "\n") {
			if w := lipgloss.Width(l); w != lipgloss.Width(m.approvalView(m.view)) {
				t.Errorf("%v：弹窗边框不齐：%q", size, l)
			}
		}
	}
}

// 选中的 Controller 离开后不自动选中别人：紧接着的 k 不能踢错人。g 交给申请者。
func TestSelectionAndGrant(t *testing.T) {
	m := &model{}
	set := func(cs ...portal.ControllerView) {
		first := len(m.view.Controllers) == 0
		m.view.Controllers = cs
		m.fixSelection(first)
	}
	a, b, c := portal.ControllerView{ID: "a"}, portal.ControllerView{ID: "b"}, portal.ControllerView{ID: "c"}
	set(a)
	if m.selected != "a" {
		t.Fatalf("第一个进入的应选中：%q", m.selected)
	}
	set(a, b, c)
	set(b, c)
	if m.selected != "" {
		t.Fatalf("选中者离开后选中了 %q", m.selected)
	}
	m.moveSelection(-1)
	if m.selected != "c" {
		t.Fatalf("按上选中 %q", m.selected)
	}
	b.DriverRequested = true
	set(b, c)
	if got := m.grantTarget(); got != "b" {
		t.Fatalf("应交给申请者，得到 %q", got)
	}
}

// 没有 TTY 时同样要给出 Access Level 与 Full 的提示（ADR-0007）。
func TestRunLogWarnsFullAccess(t *testing.T) {
	i18n.Set("en")
	run := func(v portal.View) string {
		ch := make(chan portal.Update, 1)
		ch <- portal.Update{View: v}
		close(ch)
		var out bytes.Buffer
		RunLog(&out, ch, "alice")
		return out.String()
	}
	v := portal.View{Link: "https://example.test/#k", Access: portalv1.AccessLevel_ACCESS_LEVEL_FULL}
	if out := run(v); !strings.Contains(out, i18n.T("warn.full", "User", "alice")) || !strings.Contains(out, "Full") {
		t.Fatalf("缺少提示：\n%s", out)
	}
	v.Access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW
	if out := run(v); strings.Contains(out, "alice") || !strings.Contains(out, "View") {
		t.Fatalf("View 等级：\n%s", out)
	}
}
