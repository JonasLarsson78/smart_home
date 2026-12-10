// Package color adds ANSI colours to terminal output.
//
// Colours are turned on only when stdout is a terminal, and can be
// controlled with NO_COLOR (disable) or FORCE_COLOR (enable).
package color

import "os"

const (
	reset  = "\033[0m"
	bold   = "\033[1m"
	dim    = "\033[2m"
	red    = "\033[31m"
	green  = "\033[32m"
	yellow = "\033[33m"
	blue   = "\033[34m"
	purple = "\033[35m"
	cyan   = "\033[36m"
)

var enabled = detect()

func detect() bool {
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return false
	}
	if _, ok := os.LookupEnv("FORCE_COLOR"); ok {
		return true
	}
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func wrap(code, s string) string {
	if !enabled {
		return s
	}
	return code + s + reset
}

func Bold(s string) string   { return wrap(bold, s) }
func Dim(s string) string    { return wrap(dim, s) }
func Red(s string) string    { return wrap(red, s) }
func Green(s string) string  { return wrap(green, s) }
func Yellow(s string) string { return wrap(yellow, s) }
func Blue(s string) string   { return wrap(blue, s) }
func Purple(s string) string { return wrap(purple, s) }
func Cyan(s string) string   { return wrap(cyan, s) }

// Status colours an HTTP status code: 2xx green, 3xx cyan, 4xx yellow, 5xx red.
func Status(code int, s string) string {
	switch {
	case code >= 500:
		return Red(s)
	case code >= 400:
		return Yellow(s)
	case code >= 300:
		return Cyan(s)
	default:
		return Green(s)
	}
}

// Method colours an HTTP method.
func Method(m, s string) string {
	switch m {
	case "GET":
		return Blue(s)
	case "POST":
		return Green(s)
	case "PUT", "PATCH":
		return Yellow(s)
	case "DELETE":
		return Red(s)
	default:
		return Purple(s)
	}
}
