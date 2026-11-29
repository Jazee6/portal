package i18n

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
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
