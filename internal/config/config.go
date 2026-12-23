package config

import (
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/db"
	"github.com/jonas/go_api/internal/sun"
)

// Dev certificate created by `make certs`; used automatically when present.
const (
	DevCertFile = "certs/cert.pem"
	DevKeyFile  = "certs/key.pem"
)

// Config holds runtime configuration, read from environment variables (and .env).
type Config struct {
	Port     string
	CertFile string // TLS certificate; HTTPS is used when both CertFile and KeyFile are set
	KeyFile  string // TLS private key

	DB           db.Config
	PollInterval time.Duration // how often plug status is saved; 0 = off
	Retention    time.Duration // how long status history is kept
	Place        *sun.Location // LATITUDE/LONGITUDE, for sunrise/sunset schedules
	PlaceErr     error         // set if LATITUDE/LONGITUDE are present but invalid

	Tuya            Tuya
	SyncInterval    time.Duration  // how often plugs are synced from the Tuya account; 0 = off
	SensorInterval  time.Duration  // how often sensors are read from the Tuya cloud; 0 = off
	CORSOrigins     []string       // CORS_ORIGINS: frontend addresses allowed to call the API from a browser
	SensorRetention time.Duration  // how long sensor readings are kept
	LANSubnets      []netip.Prefix // LAN_SUBNET: where to look for plugs (needed in Docker before the first plug)
	LANErr          error

	GoveeAPIKey string // GOVEE_API_KEY: enables lights from the Govee Home app

	// APIPrefixes: API_PREFIX (the main one) and then API_OLD_PREFIXES, e.g. /api/home/v1 and
	// /api/v1. Nil = the server's defaults. PrefixErr is set if one of them is invalid.
	APIPrefixes []string
	PrefixErr   error

	AlexaSkillID    string // ALEXA_SKILL_ID: enables POST /alexa
	AlexaSkipVerify bool   // ALEXA_SKIP_VERIFY: skip Amazon's signature check (local curl testing only)
}

// Tuya holds the Tuya IoT project credentials (used to fetch plugs and their keys).
type Tuya struct {
	AccessID, AccessSecret, Region, DeviceHint string
}

// Enabled reports whether the Tuya cloud can be used.
func (t Tuya) Enabled() bool { return t.AccessID != "" && t.AccessSecret != "" }

var dotenvOnce sync.Once

func Load() Config {
	dotenvOnce.Do(func() { loadDotEnv(".env") })

	c := Config{
		Port:     getEnv("PORT", "3000"),
		CertFile: getEnv("TLS_CERT_FILE", ifExists(DevCertFile)),
		KeyFile:  getEnv("TLS_KEY_FILE", ifExists(DevKeyFile)),
		DB: db.Config{
			Host:     os.Getenv("DB_HOST"),
			Port:     getEnv("DB_PORT", "3306"),
			User:     os.Getenv("DB_USER"),
			Password: os.Getenv("DB_PASSWORD"),
			Name:     getEnv("DB_NAME", "smart_home"),
			TLS:      getEnv("DB_TLS", "true"),
			CAFile:   os.Getenv("DB_TLS_CA"),
		},
		PollInterval: getDuration("POLL_INTERVAL", time.Minute),
		Retention:    time.Duration(getInt("STATUS_RETENTION_DAYS", 90)) * 24 * time.Hour,
	}
	c.Place, c.PlaceErr = loadPlace()
	c.Tuya = Tuya{
		AccessID:     os.Getenv("TUYA_ACCESS_ID"),
		AccessSecret: os.Getenv("TUYA_ACCESS_SECRET"),
		Region:       getEnv("TUYA_REGION", "us"),
		DeviceHint:   os.Getenv("TUYA_DEVICE_ID"),
	}
	c.SyncInterval = getDuration("TUYA_SYNC_INTERVAL", 10*time.Minute)
	c.SensorInterval = getDuration("SENSOR_INTERVAL", 5*time.Minute)
	c.SensorRetention = time.Duration(getInt("SENSOR_RETENTION_DAYS", 365)) * 24 * time.Hour
	c.LANSubnets, c.LANErr = loadSubnets(os.Getenv("LAN_SUBNET"))
	for _, o := range strings.Split(os.Getenv("CORS_ORIGINS"), ",") {
		if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
			c.CORSOrigins = append(c.CORSOrigins, o)
		}
	}
	c.GoveeAPIKey = strings.TrimSpace(os.Getenv("GOVEE_API_KEY"))
	c.APIPrefixes, c.PrefixErr = loadPrefixes()
	c.AlexaSkillID = strings.TrimSpace(os.Getenv("ALEXA_SKILL_ID"))
	c.AlexaSkipVerify, _ = strconv.ParseBool(os.Getenv("ALEXA_SKIP_VERIFY"))
	return c
}

// Default API prefixes; server.Prefix and server.LegacyPrefix are the same.
const (
	defaultPrefix      = "/api/home/v1"
	defaultOldPrefixes = "" // /api/v1 was turned off once the frontend and Alexa had moved
)

// loadPrefixes reads API_PREFIX (default /api/home/v1) and API_OLD_PREFIXES, the old prefixes
// that still work (default none; e.g. /api/v1), comma separated.
func loadPrefixes() ([]string, error) {
	old, set := os.LookupEnv("API_OLD_PREFIXES")
	if !set {
		old = defaultOldPrefixes
	}
	raw := append([]string{getEnv("API_PREFIX", defaultPrefix)}, strings.Split(old, ",")...)
	var out []string
	seen := map[string]bool{}
	for i, p := range raw {
		p = strings.TrimRight(strings.TrimSpace(p), "/")
		if p == "" && i > 0 {
			continue
		}
		if !validPrefix(p) {
			return nil, fmt.Errorf("API_PREFIX/API_OLD_PREFIXES: %q ska se ut som /api/home/v1", p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

func validPrefix(p string) bool {
	if len(p) < 2 || p[0] != '/' || strings.Contains(p, "//") {
		return false
	}
	for _, r := range p {
		if !(r == '/' || r == '-' || r == '_' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// loadSubnets parses LAN_SUBNET, e.g. "192.168.1.0/24" (several separated by commas).
func loadSubnets(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil || !p.Addr().Is4() {
			return nil, fmt.Errorf("LAN_SUBNET %q är inte ett IPv4-nät, t.ex. 192.168.1.0/24", part)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func loadPlace() (*sun.Location, error) {
	latS, lonS := os.Getenv("LATITUDE"), os.Getenv("LONGITUDE")
	if latS == "" && lonS == "" {
		return nil, nil
	}
	lat, err1 := strconv.ParseFloat(latS, 64)
	lon, err2 := strconv.ParseFloat(lonS, 64)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("LATITUDE/LONGITUDE måste vara decimaltal, t.ex. 59.33 och 18.07")
	}
	p := sun.Location{Lat: lat, Lon: lon}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// TLS reports whether HTTPS is configured.
func (c Config) TLS() bool { return c.CertFile != "" && c.KeyFile != "" }

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func getDuration(key string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(key)); err == nil {
		return d
	}
	return fallback
}

func getInt(key string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return n
	}
	return fallback
}

func ifExists(path string) string {
	if _, err := os.Stat(path); err == nil {
		return path
	}
	return ""
}
