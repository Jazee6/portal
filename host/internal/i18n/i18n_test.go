package i18n

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

func keys(t *testing.T, lang string) []string {
	t.Helper()
	raw, err := os.ReadFile("locales/active." + lang + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(m))
}

func TestLocalesHaveSameKeys(t *testing.T) {
	if !slices.Equal(keys(t, "en"), keys(t, "zh")) {
		t.Fatal("中英文文案的键不一致")
	}
}

func TestTranslate(t *testing.T) {
	defer Set("en")
	Set("zh_CN.UTF-8")
	if got := T("controllers.title", "Count", 2); got != "Controller（2）" {
		t.Fatalf("zh: %q", got)
	}
	Set("en")
	if got := T("controllers.title", "Count", 2); got != "Controllers (2)" {
		t.Fatalf("en: %q", got)
	}
	if got := T("no.such.key"); got != "no.such.key" {
		t.Fatalf("missing: %q", got)
	}
}

// 参数值里的占位符不会被后面的参数展开。
func TestTranslateSinglePass(t *testing.T) {
	Set("en")
	got := T("notice.admitted", "Name", "{{.Location}}", "Location", "Tokyo")
	if !strings.Contains(got, "{{.Location}}") {
		t.Fatalf("T = %q", got)
	}
}

func TestDetect(t *testing.T) {
	for _, c := range []struct {
		lcAll, lang, language, want string
	}{
		{"", "zh_CN.UTF-8", "", "zh_CN.UTF-8"},
		{"C", "zh_CN.UTF-8", "", "en"},
		{"", "C.UTF-8", "zh_CN", "en"},
		{"", "en_US.UTF-8", "zh_CN:en", "zh_CN"},
		{"POSIX", "", "", "en"},
	} {
		t.Setenv("LC_ALL", c.lcAll)
		t.Setenv("LC_MESSAGES", "")
		t.Setenv("LANG", c.lang)
		t.Setenv("LANGUAGE", c.language)
		if got := Detect(); got != c.want {
			t.Errorf("LC_ALL=%q LANG=%q LANGUAGE=%q: Detect() = %q, want %q", c.lcAll, c.lang, c.language, got, c.want)
		}
	}
}
