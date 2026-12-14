package main

import (
	"errors"
	"testing"

	"portal.vuiki.com/host/internal/i18n"
)

func TestParseFlagsRejectsPositionalArgs(t *testing.T) {
	i18n.Set("en")
	for _, args := range [][]string{
		{"./dir", "--root", "./dir"},
		{"start", "--approve", "--access", "view"},
		{"--no-shell", "extra"},
	} {
		_, err := parseFlags(args)
		var ue *usageError
		if !errors.As(err, &ue) {
			t.Errorf("%q: err = %v, want a usage error", args, err)
		}
	}
}

func TestParseFlagsValidates(t *testing.T) {
	i18n.Set("en")
	for _, args := range [][]string{{"--access", "admin"}, {"--lang", "fr"}} {
		_, err := parseFlags(args)
		var ue *usageError
		if !errors.As(err, &ue) || ue.Error() == "" {
			t.Errorf("%q: err = %v, want a usage error with a message", args, err)
		}
	}
	o, err := parseFlags([]string{"--approve", "--access", "view", "--root", "/tmp"})
	if err != nil || !o.approve || o.access != "view" || o.root != "/tmp" {
		t.Fatalf("valid flags: %+v %v", o, err)
	}
}
