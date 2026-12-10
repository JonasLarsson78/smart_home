// Package jobs runs background work: schedules, timers, status polling and plug reloading.
package jobs

import (
	"fmt"
	"strings"
	"time"

	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/sun"
)

// Weekday bit masks, bit 0 = Monday … bit 6 = Sunday.
var dayNames = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

var dayAliases = map[string]string{
	"mån": "mon", "tis": "tue", "ons": "wed", "tor": "thu", "fre": "fri", "lör": "sat", "sön": "sun",
}

// ParseDays turns ["mon","fri"], ["weekdays"], ["weekend"] or nothing (= every day) into a mask.
func ParseDays(days []string) (uint8, error) {
	if len(days) == 0 {
		return 0x7f, nil
	}
	var mask uint8
	for _, d := range days {
		d = strings.ToLower(strings.TrimSpace(d))
		if a, ok := dayAliases[d]; ok {
			d = a
		}
		switch d {
		case "all", "alla", "everyday":
			mask |= 0x7f
			continue
		case "weekdays", "vardagar":
			mask |= 0x1f
			continue
		case "weekend", "helg":
			mask |= 0x60
			continue
		}
		found := false
		for i, n := range dayNames {
			if d == n || (len(d) > 3 && strings.HasPrefix(d, n)) { // "monday"
				mask |= 1 << i
				found = true
			}
		}
		if !found {
			return 0, fmt.Errorf("okänd dag %q (mon–sun, weekdays, weekend eller all)", d)
		}
	}
	return mask, nil
}

// FormatDays turns a mask back into day names.
func FormatDays(mask uint8) []string {
	out := []string{}
	for i, n := range dayNames {
		if mask&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return out
}

func weekdayBit(t time.Time) uint8 {
	return 1 << ((int(t.Weekday()) + 6) % 7) // Go: Sunday = 0
}

// ParseTimeOfDay validates "HH:MM".
func ParseTimeOfDay(s string) (string, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return "", fmt.Errorf("ogiltig tid %q, använd HH:MM", s)
	}
	return t.Format("15:04"), nil
}

// catchUp is how late a schedule may still run, e.g. after a restart.
const catchUp = 10 * time.Minute

// MaxOffset limits offset_minutes for sun schedules.
const MaxOffset = 180

// TriggerAt returns when the schedule should run on the calendar date of day (in day's
// time zone). ok is false if it can't run that day: not one of its weekdays, no sunrise or
// sunset that day (midnight sun / polar night), or a sun schedule without a known location.
func TriggerAt(s store.Schedule, day time.Time, place *sun.Location) (time.Time, bool) {
	if s.Weekdays&weekdayBit(day) == 0 {
		return time.Time{}, false
	}
	loc := day.Location()
	if s.SunEvent != nil {
		if place == nil {
			return time.Time{}, false
		}
		e, err := sun.ParseEvent(*s.SunEvent)
		if err != nil {
			return time.Time{}, false
		}
		at, ok := sun.At(day, *place, e)
		if !ok {
			return time.Time{}, false
		}
		// Round to whole minutes, like a clock time.
		return at.Add(time.Duration(s.Offset) * time.Minute).Round(time.Minute).In(loc), true
	}
	if s.TimeOfDay == nil {
		return time.Time{}, false
	}
	hm, err := time.ParseInLocation("15:04", *s.TimeOfDay, loc)
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(day.Year(), day.Month(), day.Day(), hm.Hour(), hm.Minute(), 0, 0, loc), true
}

// scheduleDue reports whether the schedule should run now, and the date to claim it for.
func scheduleDue(s store.Schedule, now time.Time, place *sun.Location) (due bool, date string) {
	date = now.Format("2006-01-02")
	if s.LastRunDate != nil && *s.LastRunDate == date {
		return false, date
	}
	at, ok := TriggerAt(s, now, place)
	return ok && !now.Before(at) && now.Sub(at) < catchUp, date
}

// AlreadyPassedToday is used when creating a schedule so it doesn't fire immediately
// for a time that has just passed.
func AlreadyPassedToday(s store.Schedule, now time.Time, place *sun.Location) bool {
	s.Weekdays = 0x7f // only the time matters here
	at, ok := TriggerAt(s, now, place)
	return ok && !now.Before(at)
}

// NextRun returns the next time the schedule will run, looking up to 8 days ahead
// (more for sun schedules during polar night / midnight sun). nil if none found.
func NextRun(s store.Schedule, now time.Time, place *sun.Location) *time.Time {
	if !s.Enabled {
		return nil
	}
	today := now.Format("2006-01-02")
	for i := 0; i < 60; i++ {
		day := time.Date(now.Year(), now.Month(), now.Day()+i, 12, 0, 0, 0, now.Location())
		at, ok := TriggerAt(s, day, place)
		if !ok {
			continue
		}
		if i == 0 && (s.LastRunDate != nil && *s.LastRunDate == today || at.Before(now)) {
			continue
		}
		return &at
	}
	return nil
}
