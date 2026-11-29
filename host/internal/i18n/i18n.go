// Package i18n 提供 Host CLI 的中英文文案。
package i18n

import (
	"embed"
	"encoding/json"
	"os"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

//go:embed locales/*.json
var locales embed.FS

// Supported 是支持的语言。
var Supported = []string{"zh", "en"}

var (
	bundle    *goi18n.Bundle
	localizer *goi18n.Localizer
	current   = "en"
)

func init() {
	bundle = goi18n.NewBundle(language.English)
	bundle.RegisterUnmarshalFunc("json", json.Unmarshal)
	for _, l := range Supported {
		if _, err := bundle.LoadMessageFileFS(locales, "locales/active."+l+".json"); err != nil {
			panic(err)
		}
	}
	Set("")
}

// Set 切换语言；lang 为空时按系统语言自动选择。
func Set(lang string) {
	if lang == "" {
		lang = Detect()
	}
	current = normalize(lang)
	localizer = goi18n.NewLocalizer(bundle, current, "en")
}

// Current 返回当前语言。
func Current() string { return current }

// Valid 判断 --lang 的取值。
func Valid(lang string) bool {
	for _, l := range Supported {
		if lang == l {
			return true
		}
	}
	return false
}

func normalize(lang string) string {
	if strings.HasPrefix(strings.ToLower(lang), "zh") {
		return "zh"
	}
	return "en"
}

// Detect 依次读取 LC_ALL、LC_MESSAGES、LANG，再回落到系统界面语言。
func Detect() string {
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" && v != "C" && v != "POSIX" {
			return v
		}
	}
	return systemLanguage()
}

// T 返回 id 对应的文案。data 为模板参数，按 键、值 成对传入。
func T(id string, data ...any) string {
	var td map[string]any
	if len(data) > 0 {
		td = make(map[string]any, len(data)/2)
		for i := 0; i+1 < len(data); i += 2 {
			td[data[i].(string)] = data[i+1]
		}
	}
	s, err := localizer.Localize(&goi18n.LocalizeConfig{MessageID: id, TemplateData: td})
	if err != nil {
		return id
	}
	return s
}
