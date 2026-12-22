// Package tui 是 Host 的终端界面：有 TTY 时用 Bubble Tea，没有时降级为逐行日志。
package tui

import (
	"strings"
	"unicode"

	"portal.vuiki.com/host/internal/i18n"
	"portal.vuiki.com/host/internal/portal"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/rtc"
)

func name(c portal.ControllerView) string {
	if n := clean(c.Name); n != "" {
		return n
	}
	return i18n.T("unnamed")
}

// clean 去掉控制字符与格式字符（ANSI / OSC 转义、换行、Bidi 覆盖）：地区来自 Beacon，错误文本可能含对方给的内容，
// 原样输出会改写终端或伪造日志行。
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s))
}

// errText 是错误的一行显示文本。
func errText(err error) string {
	if err == nil {
		return ""
	}
	return clean(err.Error())
}

func location(c portal.ControllerView) string {
	parts := make([]string, 0, 3)
	for _, s := range []string{c.Country, c.Region, c.City} {
		if s = clean(s); s != "" && !contains(parts, s) {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return i18n.T("location.unknown")
	}
	return strings.Join(parts, " · ")
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func capabilityName(c portalv1.Capability) string {
	switch c {
	case portalv1.Capability_CAPABILITY_DESKTOP:
		return i18n.T("cap.desktop")
	case portalv1.Capability_CAPABILITY_SHELL:
		return i18n.T("cap.shell")
	case portalv1.Capability_CAPABILITY_FILES:
		return i18n.T("cap.files")
	}
	return c.String()
}

// CapabilityName 返回 Capability 的显示名。
func CapabilityName(c portalv1.Capability) string { return capabilityName(c) }

func capabilities(list []portalv1.Capability) string {
	names := make([]string, len(list))
	for i, c := range list {
		names[i] = capabilityName(c)
	}
	return strings.Join(names, " · ")
}

func accessName(a portalv1.AccessLevel) string {
	if a == portalv1.AccessLevel_ACCESS_LEVEL_VIEW {
		return i18n.T("access.view")
	}
	return i18n.T("access.full")
}

func routeName(c portal.ControllerView) string {
	switch {
	case !c.Connected:
		return i18n.T("route.connecting")
	case c.Route == rtc.RouteTURN:
		return i18n.T("route.turn")
	default:
		return i18n.T("route.direct")
	}
}

func joinText(v portal.View) string {
	switch v.Join {
	case portal.JoinDisabled:
		return i18n.T("join.disabled")
	case portal.JoinPaused:
		return i18n.T("join.paused", "Count", portal.MaxJoinFailures)
	case portal.JoinWaiting:
		return i18n.T("join.waiting")
	}
	return v.JoinCode
}

// noticeText 把通知格式化为一行文字；不需要提示的返回空串。
func noticeText(n *portal.Notice, v portal.View) string {
	c := n.Controller
	switch n.Kind {
	case portal.NoticeAdmitted:
		if c.Resumed {
			return i18n.T("notice.resumed", "Name", name(c))
		}
		return i18n.T("notice.admitted", "Name", name(c), "Location", location(c))
	case portal.NoticeConnected:
		return i18n.T("notice.connected", "Name", name(c), "Route", routeName(c))
	case portal.NoticeLeft:
		return i18n.T("notice.left", "Name", name(c))
	case portal.NoticeKicked:
		return i18n.T("notice.kicked", "Name", name(c))
	case portal.NoticeApprovalRequested:
		return i18n.T("notice.approvalRequested", "Name", name(c), "Location", location(c))
	case portal.NoticeRejected:
		return i18n.T("notice.rejected", "Name", name(c))
	case portal.NoticeApprovalTimeout:
		return i18n.T("notice.approvalTimeout", "Name", name(c))
	case portal.NoticeRotated:
		return i18n.T("notice.rotated")
	case portal.NoticeJoinCode:
		if v.Join == portal.JoinActive {
			return i18n.T("notice.joinCode", "Code", v.JoinCode)
		}
	case portal.NoticeJoinPaused:
		return i18n.T("notice.joinPaused", "Count", portal.MaxJoinFailures)
	case portal.NoticeBeaconOnline:
		return i18n.T("notice.beaconOnline")
	case portal.NoticeBeaconOffline:
		return i18n.T("notice.beaconOffline")
	case portal.NoticeDriverRequested:
		return i18n.T("notice.driverRequested", "Name", name(c))
	case portal.NoticeAV1Fallback:
		return i18n.T("notice.av1Fallback", "Err", errText(n.Err))
	case portal.NoticeHEVCFallback:
		return i18n.T("notice.hevcFallback", "Err", errText(n.Err))
	case portal.NoticeHDRFallback:
		return i18n.T("notice.hdrFallback", "Err", errText(n.Err))
	case portal.NoticeOpenH264:
		if n.Err != nil {
			return i18n.T("notice.openH264Failed", "Err", errText(n.Err))
		}
		return i18n.T("notice.openH264")
	case portal.NoticeAudioError:
		return i18n.T("notice.audioError", "Err", errText(n.Err))
	case portal.NoticeTurnQuota:
		return i18n.T("notice.turnQuota")
	case portal.NoticeError:
		return i18n.T("notice.error", "Err", errText(n.Err))
	}
	return ""
}

// accessModes 是 Access Level 一栏：等级与进入方式。
func accessModes(v portal.View) string {
	modes := []string{accessName(v.Access)}
	if v.Approve {
		modes = append(modes, i18n.T("mode.approve"))
	}
	if v.OneTime {
		modes = append(modes, i18n.T("mode.oneTime"))
	}
	return strings.Join(modes, " · ")
}

// openToAll 报告持有链接的人是否不经确认就拥有当前用户的全部权限（ADR-0007 要求提示）。
func openToAll(v portal.View) bool {
	return v.Access == portalv1.AccessLevel_ACCESS_LEVEL_FULL && !v.Approve
}
