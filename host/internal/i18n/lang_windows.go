//go:build windows

package i18n

import (
	"strings"

	"golang.org/x/sys/windows"
)

func systemLanguage() string {
	langs, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
	if err != nil || len(langs) == 0 {
		return ""
	}
	// 按偏好顺序取第一个支持的语言（如 fr-FR、zh-CN 时用中文）。
	for _, l := range langs {
		if l = strings.ToLower(l); strings.HasPrefix(l, "zh") || strings.HasPrefix(l, "en") {
			return l
		}
	}
	return langs[0]
}
