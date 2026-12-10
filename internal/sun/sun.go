// Package sun calculates sunrise and sunset times locally (no external service), using the
// sunrise equation (https://en.wikipedia.org/wiki/Sunrise_equation). Accuracy is about ±2 minutes.
package sun

import (
	"fmt"
	"math"
	"time"
)

// Location on Earth. Latitude north and longitude east are positive.
type Location struct {
	Lat, Lon float64
}

func (l Location) Validate() error {
	if l.Lat < -90 || l.Lat > 90 || l.Lon < -180 || l.Lon > 180 {
		return fmt.Errorf("ogiltig position %v, %v", l.Lat, l.Lon)
	}
	return nil
}

// Event is sunrise or sunset.
type Event string

const (
	Sunrise Event = "sunrise"
	Sunset  Event = "sunset"
)

func ParseEvent(s string) (Event, error) {
	switch s {
	case "sunrise", "soluppgång":
		return Sunrise, nil
	case "sunset", "solnedgång":
		return Sunset, nil
	}
	return "", fmt.Errorf("ogiltig sun %q (sunrise eller sunset)", s)
}

const (
	julianUnixEpoch = 2440587.5
	j2000           = 2451545.0
	deg             = math.Pi / 180
)

// Times returns sunrise and sunset for the calendar date of day (in day's location).
// ok is false when the sun doesn't rise or set that day (polar night / midnight sun).
func Times(day time.Time, loc Location) (sunrise, sunset time.Time, ok bool) {
	// Julian day at noon UTC of the calendar date.
	noon := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, time.UTC)
	jd := float64(noon.Unix())/86400 + julianUnixEpoch
	n := math.Ceil(jd - j2000 - 0.0009)

	jStar := n + 0.0009 - loc.Lon/360                                // mean solar noon
	m := math.Mod(357.5291+0.98560028*jStar, 360)                    // solar mean anomaly
	c := 1.9148*sin(m) + 0.0200*sin(2*m) + 0.0003*sin(3*m)           // equation of the center
	lambda := math.Mod(m+c+180+102.9372, 360)                        // ecliptic longitude
	jTransit := j2000 + jStar + 0.0053*sin(m) - 0.0069*sin(2*lambda) // solar noon
	sinDecl := sin(lambda) * sin(23.4397)
	cosDecl := math.Cos(math.Asin(sinDecl))

	// -0.833° accounts for refraction and the sun's radius.
	cosOmega := (sin(-0.833) - sin(loc.Lat)*sinDecl) / (cos(loc.Lat) * cosDecl)
	if cosOmega < -1 || cosOmega > 1 {
		return time.Time{}, time.Time{}, false
	}
	omega := math.Acos(cosOmega) / deg

	zone := day.Location()
	return fromJulian(jTransit - omega/360).In(zone), fromJulian(jTransit + omega/360).In(zone), true
}

// At returns the time of the event on day's date, or ok=false if it doesn't happen that day.
func At(day time.Time, loc Location, e Event) (time.Time, bool) {
	rise, set, ok := Times(day, loc)
	if !ok {
		return time.Time{}, false
	}
	if e == Sunrise {
		return rise, true
	}
	return set, true
}

func fromJulian(j float64) time.Time {
	sec := (j - julianUnixEpoch) * 86400
	return time.Unix(int64(math.Round(sec)), 0)
}

func sin(d float64) float64 { return math.Sin(d * deg) }
func cos(d float64) float64 { return math.Cos(d * deg) }
