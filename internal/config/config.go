package config

import (
	"fmt"
	"os"
	"strconv"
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
}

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
	return c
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
