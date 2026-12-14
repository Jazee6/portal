package tui

import (
	"strings"
	"testing"
	"time"

	"portal.vuiki.com/host/internal/i18n"
	"portal.vuiki.com/host/internal/portal"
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
