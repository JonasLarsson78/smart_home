package jobs

import (
	"time"

	"github.com/jonas/go_api/internal/store"
)

// DayStats summarises one local day of status samples.
type DayStats struct {
	Date          string  `json:"date"`
	OnMinutes     float64 `json:"on_minutes"`
	OnlineMinutes float64 `json:"online_minutes"`
	KnownMinutes  float64 `json:"measured_minutes"` // minutes covered by samples
	Samples       int     `json:"samples"`
}

// DailyStats assumes each sample's state lasted until the next sample, but at most maxGap
// (so periods where the API wasn't running don't count). Samples must be sorted by time.
func DailyStats(samples []store.StatusSample, from, to time.Time, loc *time.Location, maxGap time.Duration) []DayStats {
	from, to = from.In(loc), to.In(loc)
	var days []DayStats
	index := map[string]int{}
	for d := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc); !d.After(to); d = d.AddDate(0, 0, 1) {
		index[d.Format("2006-01-02")] = len(days)
		days = append(days, DayStats{Date: d.Format("2006-01-02")})
	}

	for i, s := range samples {
		start := s.CreatedAt.In(loc)
		end := start.Add(maxGap)
		if i+1 < len(samples) && samples[i+1].CreatedAt.Before(end) {
			end = samples[i+1].CreatedAt.In(loc)
		}
		if end.After(to) {
			end = to
		}
		if di, ok := index[start.Format("2006-01-02")]; ok {
			days[di].Samples++
		}
		// Split the interval at midnight boundaries.
		for start.Before(end) {
			midnight := time.Date(start.Year(), start.Month(), start.Day()+1, 0, 0, 0, 0, loc)
			segEnd := end
			if midnight.Before(segEnd) {
				segEnd = midnight
			}
			if di, ok := index[start.Format("2006-01-02")]; ok {
				m := segEnd.Sub(start).Minutes()
				days[di].KnownMinutes += m
				if s.Online {
					days[di].OnlineMinutes += m
				}
				if s.IsOn != nil && *s.IsOn {
					days[di].OnMinutes += m
				}
			}
			start = segEnd
		}
	}
	for i := range days {
		days[i].OnMinutes = round1(days[i].OnMinutes)
		days[i].OnlineMinutes = round1(days[i].OnlineMinutes)
		days[i].KnownMinutes = round1(days[i].KnownMinutes)
	}
	return days
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
