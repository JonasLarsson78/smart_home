// Package db opens the MySQL connection and keeps the schema up to date.
package db

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Config for the MySQL connection.
type Config struct {
	Host     string
	Port     string
	User     string
	Password string
	Name     string
	// TLS: "true" (verify certificate and host name), "verify-ca" (verify against CAFile,
	// ignore host name – for MySQL's auto-generated certificates), "skip-verify" or "false".
	TLS    string
	CAFile string
}

// Open connects, creates the database if needed and applies pending migrations.
func Open(ctx context.Context, c Config) (*sql.DB, error) {
	if c.Host == "" || c.User == "" || c.Name == "" {
		return nil, errors.New("DB_HOST, DB_USER och DB_NAME måste vara satta")
	}
	tlsName, err := registerTLS(c)
	if err != nil {
		return nil, err
	}

	mc := mysql.NewConfig()
	mc.Net = "tcp"
	mc.Addr = c.Host + ":" + cmpOr(c.Port, "3306")
	mc.User = c.User
	mc.Passwd = c.Password
	mc.TLSConfig = tlsName
	mc.ParseTime = true
	mc.Loc = time.UTC
	mc.Params = map[string]string{"time_zone": "'+00:00'"} // store all times in UTC
	mc.Timeout = 10 * time.Second
	mc.MultiStatements = true // migrations contain several statements

	// Create the database itself first.
	server, err := sql.Open("mysql", mc.FormatDSN())
	if err != nil {
		return nil, err
	}
	_, err = server.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS `"+strings.ReplaceAll(c.Name, "`", "")+
		"` DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci")
	server.Close()
	if err != nil {
		return nil, fmt.Errorf("kunde inte ansluta till MySQL på %s: %w", mc.Addr, err)
	}

	mc.DBName = c.Name
	db, err := sql.Open("mysql", mc.FormatDSN())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func registerTLS(c Config) (string, error) {
	switch c.TLS {
	case "", "true":
		if c.CAFile == "" {
			return "true", nil
		}
		pool, err := loadCA(c.CAFile)
		if err != nil {
			return "", err
		}
		return "custom", mysql.RegisterTLSConfig("custom", &tls.Config{RootCAs: pool, ServerName: c.Host, MinVersion: tls.VersionTLS12})
	case "verify-ca":
		if c.CAFile == "" {
			return "", errors.New("DB_TLS=verify-ca kräver DB_TLS_CA (sökväg till serverns ca.pem)")
		}
		pool, err := loadCA(c.CAFile)
		if err != nil {
			return "", err
		}
		// Verify the chain against our CA but not the host name, like MySQL's ssl-mode=VERIFY_CA.
		cfg := &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // replaced by VerifyPeerCertificate below
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("servern skickade inget certifikat")
				}
				certs := make([]*x509.Certificate, len(raw))
				for i, b := range raw {
					cert, err := x509.ParseCertificate(b)
					if err != nil {
						return err
					}
					certs[i] = cert
				}
				inter := x509.NewCertPool()
				for _, cert := range certs[1:] {
					inter.AddCert(cert)
				}
				_, err := certs[0].Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter})
				return err
			},
		}
		return "verify-ca", mysql.RegisterTLSConfig("verify-ca", cfg)
	case "skip-verify", "false", "preferred":
		return c.TLS, nil
	default:
		return "", fmt.Errorf("ogiltigt DB_TLS %q (true, verify-ca, skip-verify eller false)", c.TLS)
	}
}

func loadCA(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("kunde inte läsa DB_TLS_CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("inget certifikat i %s", path)
	}
	return pool, nil
}

// migrate applies migrations/NNN_*.sql that haven't been applied yet. A MySQL named lock
// keeps two API instances from migrating at the same time.
func migrate(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("kunde inte ansluta till databasen: %w", err)
	}
	defer conn.Close()

	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK('go_api_migrate', 30)").Scan(&got); err != nil || got.Int64 != 1 {
		return fmt.Errorf("kunde inte låsa för migrering: %v", err)
	}
	defer conn.ExecContext(context.Background(), "SELECT RELEASE_LOCK('go_api_migrate')")

	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INT NOT NULL PRIMARY KEY,
		applied_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3))`); err != nil {
		return err
	}
	applied := map[int]bool{}
	rows, err := conn.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return err
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return err
		}
		applied[v] = true
	}
	rows.Close()

	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, f := range files {
		base := strings.TrimPrefix(f, "migrations/")
		num, _, _ := strings.Cut(base, "_")
		v, err := strconv.Atoi(num)
		if err != nil {
			return fmt.Errorf("migrering %s: filnamnet måste börja med ett nummer", base)
		}
		if applied[v] {
			continue
		}
		sqlText, err := migrations.ReadFile(f)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, string(sqlText)); err != nil {
			return fmt.Errorf("migrering %s misslyckades: %w", base, err)
		}
		if _, err := conn.ExecContext(ctx, "INSERT INTO schema_migrations (version) VALUES (?)", v); err != nil {
			return err
		}
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
