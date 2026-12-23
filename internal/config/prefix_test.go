package config

import (
	"os"
	"strings"
	"testing"
)

func TestLoadPrefixes(t *testing.T) {
	cases := []struct {
		prefix, old string
		oldSet      bool
		want        string // joined with " ", or "error"
	}{
		{"", "", false, "/api/home/v1 /api/v1"},
		{"/api/hem/v1/", "", false, "/api/hem/v1 /api/v1"},
		{"", "", true, "/api/home/v1"},
		{"", " /api/v1 , /old ", true, "/api/home/v1 /api/v1 /old"},
		{"/api/home/v1", "/api/home/v1", true, "/api/home/v1"},
		{"api/v1", "", false, "error"},
		{"/api v1", "", false, "error"},
		{"", "/a//b", true, "error"},
	}
	for _, c := range cases {
		t.Setenv("API_PREFIX", c.prefix)
		if c.oldSet {
			t.Setenv("API_OLD_PREFIXES", c.old)
		} else {
			t.Setenv("API_OLD_PREFIXES", "x") // registered for cleanup, then removed
			unsetenv(t, "API_OLD_PREFIXES")
		}
		got, err := loadPrefixes()
		s := strings.Join(got, " ")
		if err != nil {
			s = "error"
		}
		if s != c.want {
			t.Errorf("API_PREFIX=%q API_OLD_PREFIXES=%q (set %v): %q, want %q", c.prefix, c.old, c.oldSet, s, c.want)
		}
	}
}

func unsetenv(t *testing.T, k string) {
	t.Helper()
	if err := os.Unsetenv(k); err != nil {
		t.Fatal(err)
	}
}
