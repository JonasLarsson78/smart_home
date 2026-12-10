package sun

import (
	"testing"
	"time"
)

func TestTimes(t *testing.T) {
	sthlm, _ := time.LoadLocation("Europe/Stockholm")
	stockholm := Location{Lat: 59.3293, Lon: 18.0686}
	tests := []struct {
		name      string
		day       time.Time
		loc       Location
		rise, set string // local HH:MM, from published almanacs
	}{
		{"Stockholm midsommar", time.Date(2026, 6, 21, 0, 0, 0, 0, sthlm), stockholm, "03:31", "22:08"},
		{"Stockholm vintersolstånd", time.Date(2026, 12, 21, 0, 0, 0, 0, sthlm), stockholm, "08:44", "14:48"},
		{"Stockholm vårdagjämning", time.Date(2026, 3, 20, 0, 0, 0, 0, sthlm), stockholm, "05:52", "18:02"},
		{"Ekvatorn/Greenwich", time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC), Location{0, 0}, "06:04", "18:11"},
	}
	for _, tc := range tests {
		rise, set, ok := Times(tc.day, tc.loc)
		if !ok {
			t.Errorf("%s: no sunrise/sunset", tc.name)
			continue
		}
		check := func(what string, got time.Time, want string) {
			w, _ := time.ParseInLocation("15:04", want, tc.day.Location())
			wantT := time.Date(tc.day.Year(), tc.day.Month(), tc.day.Day(), w.Hour(), w.Minute(), 0, 0, tc.day.Location())
			if d := got.Sub(wantT); d < -3*time.Minute || d > 3*time.Minute {
				t.Errorf("%s %s = %s, want ~%s", tc.name, what, got.Format("15:04"), want)
			}
		}
		check("sunrise", rise, tc.rise)
		check("sunset", set, tc.set)
	}
}

func TestPolar(t *testing.T) {
	sthlm, _ := time.LoadLocation("Europe/Stockholm")
	kiruna := Location{Lat: 67.8558, Lon: 20.2253}
	if _, _, ok := Times(time.Date(2026, 6, 21, 0, 0, 0, 0, sthlm), kiruna); ok {
		t.Error("Kiruna midsommar: expected midnight sun (no sunset)")
	}
	if _, _, ok := Times(time.Date(2026, 12, 21, 0, 0, 0, 0, sthlm), kiruna); ok {
		t.Error("Kiruna vintersolstånd: expected polar night (no sunrise)")
	}
	if _, _, ok := Times(time.Date(2026, 3, 20, 0, 0, 0, 0, sthlm), kiruna); !ok {
		t.Error("Kiruna vårdagjämning: expected normal day")
	}
}

func TestParseEvent(t *testing.T) {
	for in, want := range map[string]Event{"sunset": Sunset, "solnedgång": Sunset, "sunrise": Sunrise, "soluppgång": Sunrise} {
		if got, err := ParseEvent(in); err != nil || got != want {
			t.Errorf("ParseEvent(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseEvent("noon"); err == nil {
		t.Error("expected error")
	}
}
