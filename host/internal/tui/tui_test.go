package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"portal.vuiki.com/host/internal/i18n"
	"portal.vuiki.com/host/internal/portal"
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
