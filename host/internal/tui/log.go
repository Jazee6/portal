package tui

import (
	"fmt"
	"io"
	"time"

	"portal.vuiki.com/host/internal/i18n"
	"portal.vuiki.com/host/internal/portal"
)

// RunLog 在没有 TTY 时把链接、Join Code 和事件逐行写到 w，直到 updates 关闭。user 是运行 Host 的用户名。
func RunLog(w io.Writer, updates <-chan portal.Update, user string) {
	var link, code string
	printf := func(format string, a ...any) {
		_, _ = fmt.Fprintf(w, "%s %s\n", time.Now().Format(time.TimeOnly), fmt.Sprintf(format, a...))
	}
	first := true
	for u := range updates {
		v := u.View
		if first {
			printf("%s", i18n.T("log.capabilities", "List", capabilities(v.Capabilities)))
			printf("%s", i18n.T("log.access", "Access", accessModes(v)))
			if openToAll(v) {
				printf("! %s", i18n.T("warn.full", "User", user))
			}
			first = false
		}
		if v.Link != link {
			link = v.Link
			printf("%s", i18n.T("log.link", "Link", link))
		}
		if v.Join == portal.JoinActive && v.JoinCode != code {
			code = v.JoinCode
			printf("%s", i18n.T("notice.joinCode", "Code", code))
		}
		// Join Code 的变化已在上面输出。
		if u.Notice == nil || u.Notice.Kind == portal.NoticeJoinCode {
			continue
		}
		if s := noticeText(u.Notice, v); s != "" {
			printf("%s", s)
		}
	}
}
