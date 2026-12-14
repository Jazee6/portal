// Package i18n 提供 Host CLI 的中英文文案。
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
)

//go:embed locales/*.json
var locales embed.FS

// Supported 是支持的语言。
var Supported = []string{"zh", "en"}

// 不用 go-i18n：它依赖的 text/template 会按名字反射调用方法，
// 使链接器保留所有可达类型的导出方法，二进制因此大约 3 MB。
var (
	messages = map[string]map[string]string{}
	// current 是当前语言；界面 goroutine 读、启动时写，用原子值。
	current atomic.Value
)

func init() {
	current.Store("en")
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
	current.Store(normalize(lang))
}

// Current 返回当前语言。
func Current() string { return current.Load().(string) }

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

// Detect 按 gettext 的规则取语言：LC_ALL、LC_MESSAGES、LANG 中第一个非空的是当前 locale；
// 它是 C / POSIX（含 C.UTF-8 这类）时用英文，否则先看 LANGUAGE（冒号分隔的优先列表），再用 locale；
// 都没有时回落到系统界面语言。
func Detect() string {
	locale := ""
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			locale = v
			break
		}
	}
	if base, _, _ := strings.Cut(locale, "."); base == "C" || base == "POSIX" {
		return "en"
	}
	for _, l := range strings.Split(os.Getenv("LANGUAGE"), ":") {
		if l != "" {
			return l
		}
	}
	if locale != "" {
		return locale
	}
	return systemLanguage()
}

// T 返回 id 对应的文案，当前语言缺失时回落到英文，都没有时返回 id。
// data 按 键、值 成对传入，替换文案中的 {{.键}}。
func T(id string, data ...any) string {
	s, ok := messages[Current()][id]
	if !ok {
		s, ok = messages["en"][id]
	}
	if !ok {
		return id
	}
	if len(data) < 2 {
		return s
	}
	// 一遍替换：参数值里的 {{.键}}（如对方起的名字）不会再被后面的参数展开。
	pairs := make([]string, 0, len(data))
	for i := 0; i+1 < len(data); i += 2 {
		pairs = append(pairs, "{{."+data[i].(string)+"}}", fmt.Sprint(data[i+1]))
	}
	return strings.NewReplacer(pairs...).Replace(s)
}
