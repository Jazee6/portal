// Package i18n 提供 Host CLI 的中英文文案。
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

//go:embed locales/*.json
var locales embed.FS

// Supported 是支持的语言。
var Supported = []string{"zh", "en"}

// 不用 go-i18n：它依赖的 text/template 会按名字反射调用方法，
// 使链接器保留所有可达类型的导出方法，二进制因此大约 3 MB。
var (
	messages = map[string]map[string]string{}
	current  = "en"
)

func init() {
	for _, l := range Supported {
		raw, err := locales.ReadFile("locales/active." + l + ".json")
		if err != nil {
			panic(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(raw, &m); err != nil {
			panic(err)
		}
		messages[l] = m
	}
	Set("")
}

// Set 切换语言；lang 为空时按系统语言自动选择。
func Set(lang string) {
	if lang == "" {
		lang = Detect()
	}
	current = normalize(lang)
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

// T 返回 id 对应的文案，当前语言缺失时回落到英文，都没有时返回 id。
// data 按 键、值 成对传入，替换文案中的 {{.键}}。
func T(id string, data ...any) string {
	s, ok := messages[current][id]
	if !ok {
		s, ok = messages["en"][id]
	}
	if !ok {
		return id
	}
	for i := 0; i+1 < len(data); i += 2 {
		s = strings.ReplaceAll(s, "{{."+data[i].(string)+"}}", fmt.Sprint(data[i+1]))
	}
	return s
}
