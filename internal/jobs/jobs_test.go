package jobs

import (
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/sun"
)

func TestParseDays(t *testing.T) {
	cases := map[string]struct {
		in   []string
		want uint8
	}{
		"empty = all": {nil, 0x7f},
		"weekdays":    {[]string{"weekdays"}, 0x1f},
		"helg":        {[]string{"helg"}, 0x60},
		"mixed":       {[]string{"mon", "Friday", "sön"}, 1 | 1<<4 | 1<<6},
	}
	for name, c := range cases {
		got, err := ParseDays(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: got %07b, %v; want %07b", name, got, err, c.want)
		}
	}
	if _, err := ParseDays([]string{"blursday"}); err == nil {
		t.Error("expected error for unknown day")
	}
	if got := FormatDays(0x60); len(got) != 2 || got[0] != "sat" || got[1] != "sun" {
		t.Errorf("FormatDays = %v", got)
	}
}

func TestScheduleDue(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Stockholm")
	mon := time.Date(2026, 12, 7, 7, 3, 0, 0, loc) // a Monday
	yesterday, today := "2026-12-06", "2026-12-07"
	at := func(tod string, mask uint8, last *string) store.Schedule {
		return store.Schedule{TimeOfDay: &tod, Weekdays: mask, LastRunDate: last, Enabled: true}
	}
	tests := []struct {
		name    string
		s       store.Schedule
		wantDue bool
	}{
		{"just after", at("07:00", 0x7f, nil), true},
		{"before", at("07:10", 0x7f, nil), false},
		{"too late", at("06:30", 0x7f, nil), false},
		{"already ran today", at("07:00", 0x7f, &today), false},
		{"ran yesterday", at("07:00", 0x7f, &yesterday), true},
		{"not on mondays", at("07:00", 0x60, nil), false},
		{"monday only", at("07:00", 0x01, nil), true},
	}
	for _, tc := range tests {
		if due, _ := scheduleDue(tc.s, mon, nil); due != tc.wantDue {
			t.Errorf("%s: due = %v, want %v", tc.name, due, tc.wantDue)
		}
	}
}

func TestSunSchedules(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Stockholm")
	stockholm := &sun.Location{Lat: 59.3293, Lon: 18.0686}
	day := time.Date(2026, 12, 21, 12, 0, 0, 0, loc) // sunset ~14:48
	sunset := "sunset"
	s := store.Schedule{SunEvent: &sunset, Offset: -30, Weekdays: 0x7f, Enabled: true}

	at, ok := TriggerAt(s, day, stockholm)
	if !ok || at.Format("15:04") < "14:15" || at.Format("15:04") > "14:21" {
		t.Fatalf("sunset-30 = %s, ok=%v; want ~14:18", at.Format("15:04"), ok)
	}
	if due, _ := scheduleDue(s, at.Add(2*time.Minute), stockholm); !due {
		t.Error("should be due 2 min after trigger")
	}
	if due, _ := scheduleDue(s, at.Add(-time.Minute), stockholm); due {
		t.Error("should not be due before trigger")
	}
	if _, ok := TriggerAt(s, day, nil); ok {
		t.Error("sun schedule without location must not run")
	}

	// Midnight sun in Kiruna: no sunset at midsummer, so no trigger and NextRun skips ahead.
	kiruna := &sun.Location{Lat: 67.8558, Lon: 20.2253}
	midsummer := time.Date(2026, 6, 21, 12, 0, 0, 0, loc)
	if _, ok := TriggerAt(s, midsummer, kiruna); ok {
		t.Error("Kiruna midsummer has no sunset")
	}
	if next := NextRun(s, midsummer, kiruna); next == nil || next.Month() != time.July {
		t.Errorf("Kiruna next sunset after midsummer = %v, want sometime in July", next)
	}
}

func TestNextRun(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Stockholm")
	fri := time.Date(2026, 12, 11, 8, 0, 0, 0, loc) // a Friday
	tod := "07:00"
	weekdays := store.Schedule{TimeOfDay: &tod, Weekdays: 0x1f, Enabled: true}
	// 07:00 already passed on Friday; next weekday is Monday the 14th.
	if next := NextRun(weekdays, fri, nil); next == nil || next.Format("2006-01-02 15:04") != "2026-12-14 07:00" {
		t.Errorf("next = %v, want 2026-12-14 07:00", next)
	}
	later := "09:00"
	s := store.Schedule{TimeOfDay: &later, Weekdays: 0x7f, Enabled: true}
	if next := NextRun(s, fri, nil); next == nil || next.Format("2006-01-02 15:04") != "2026-12-11 09:00" {
		t.Errorf("next = %v, want today 09:00", next)
	}
	ranToday := "2026-12-11"
	s.LastRunDate = &ranToday
	if next := NextRun(s, fri, nil); next == nil || next.Day() != 12 {
		t.Errorf("already ran today: next = %v, want tomorrow", next)
	}
	s.Enabled = false
	if NextRun(s, fri, nil) != nil {
		t.Error("disabled schedule has no next run")
	}
}

func TestDailyStats(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Stockholm")
	at := func(h, m int) time.Time { return time.Date(2026, 12, 7, h, m, 0, 0, loc) }
	on, off := true, false
	samples := []store.StatusSample{
		{Online: true, IsOn: &on, CreatedAt: at(10, 0)},
		{Online: true, IsOn: &on, CreatedAt: at(10, 1)},
		{Online: true, IsOn: &off, CreatedAt: at(10, 2)},
		{Online: false, CreatedAt: at(10, 3)},
		// gap: API not running until 23:59
		{Online: true, IsOn: &on, CreatedAt: at(23, 59)},
	}
	days := DailyStats(samples, at(0, 0), at(23, 59).Add(2*time.Minute), loc, 2*time.Minute)
	if len(days) != 2 {
		t.Fatalf("days = %d, want 2", len(days))
	}
	d := days[0]
	// on: 10:00–10:02 (2 min) + 23:59–24:00 (1 min) = 3; online: 10:00–10:03 + 1 = 4; known: 3 + 2 (offline sample) + 1 = 6
	if d.OnMinutes != 3 || d.OnlineMinutes != 4 || d.KnownMinutes != 6 || d.Samples != 5 {
		t.Errorf("day 1 = %+v", d)
	}
	if days[1].OnMinutes != 1 { // 00:00–00:01 the next day
		t.Errorf("day 2 = %+v", days[1])
	}
}

func TestLogSunTimesOncePerDay(t *testing.T) {
	var buf strings.Builder
	loc, _ := time.LoadLocation("Europe/Stockholm")
	r := &Runner{Log: log.New(&buf, "", 0), Place: &sun.Location{Lat: 59.3293, Lon: 18.0686}}
	day1 := time.Date(2026, 12, 11, 0, 0, 10, 0, loc)
	r.logSunTimes(day1)
	r.logSunTimes(day1.Add(20 * time.Second))
	r.logSunTimes(day1.Add(24 * time.Hour))
	if n := strings.Count(buf.String(), "Sol "); n != 2 {
		t.Fatalf("logged %d times, want 2:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "Sol 2026-12-12") {
		t.Errorf("missing next day:\n%s", buf.String())
	}
}
