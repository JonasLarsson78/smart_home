package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jonas/go_api/internal/auth"
)

// User is someone who can log in to the frontend app.
type User struct {
	ID           int        `json:"id"`
	Email        string     `json:"email"`
	Name         string     `json:"name"`
	PasswordHash string     `json:"-"`
	Disabled     bool       `json:"disabled,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	LastLoginAt  *time.Time `json:"last_login_at,omitempty"`
}

// ClientID is how a user appears in the event log (client_id), next to API keys.
func (u User) ClientID() string { return "u" + strconv.Itoa(u.ID) }

// NormalizeEmail lower-cases and trims an address so "Jonas@X.se " and "jonas@x.se" match.
func NormalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

const userCols = "id, email, name, password_hash, disabled, created_at, last_login_at"

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	var last sql.NullTime
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.Disabled, &u.CreatedAt, &last)
	if last.Valid {
		u.LastLoginAt = &last.Time
	}
	return u, err
}

func (s *Store) CreateUser(ctx context.Context, email, name, passwordHash string) (int, error) {
	res, err := s.DB.ExecContext(ctx, "INSERT INTO users (email, name, password_hash) VALUES (?, ?, ?)",
		NormalizeEmail(email), strings.TrimSpace(name), passwordHash)
	if isDuplicate(err) {
		return 0, ErrDuplicate
	}
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

// UserByEmail returns ErrNotFound if there is no such user.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, error) {
	u, err := scanUser(s.DB.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE email = ?", NormalizeEmail(email)))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *Store) UserByID(ctx context.Context, id int) (User, error) {
	u, err := scanUser(s.DB.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+userCols+" FROM users ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetUserPassword changes the password and logs the user out everywhere.
func (s *Store) SetUserPassword(ctx context.Context, id int, passwordHash string) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", passwordHash, id)
	if err != nil {
		return err
	}
	if err := mustExist(ctx, s.DB, res, "SELECT 1 FROM users WHERE id = ?", id); err != nil {
		return err
	}
	_, err = s.DeleteUserSessions(ctx, id)
	return err
}

// SetUserDisabled blocks or unblocks a user; blocking also logs them out everywhere.
func (s *Store) SetUserDisabled(ctx context.Context, id int, disabled bool) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE users SET disabled = ? WHERE id = ?", disabled, id)
	if err != nil {
		return err
	}
	if err := mustExist(ctx, s.DB, res, "SELECT 1 FROM users WHERE id = ?", id); err != nil {
		return err
	}
	if disabled {
		_, err = s.DeleteUserSessions(ctx, id)
	}
	return err
}

func (s *Store) DeleteUser(ctx context.Context, id int) error {
	res, err := s.DB.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- sessions ----------

// CreateSession stores a new login (only the token's hash) and marks the login time.
func (s *Store) CreateSession(ctx context.Context, userID int, tokenHash, userAgent string, ttl time.Duration) (time.Time, error) {
	now := time.Now().UTC()
	expires := now.Add(ttl)
	if len(userAgent) > 255 {
		userAgent = userAgent[:255]
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO user_sessions
		(user_id, token_hash, user_agent, created_at, last_used_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		userID, tokenHash, userAgent, now, now, expires)
	if err != nil {
		return time.Time{}, err
	}
	_, err = s.DB.ExecContext(ctx, "UPDATE users SET last_login_at = ? WHERE id = ?", now, userID)
	return expires, err
}

// SessionUser returns the user of a valid (not expired, user not disabled) session, and
// extends the session by ttl, at most once a minute.
func (s *Store) SessionUser(ctx context.Context, tokenHash string, ttl time.Duration) (User, bool) {
	var sessionID int64
	var lastUsed time.Time
	row := s.DB.QueryRowContext(ctx, `SELECT s.id, s.last_used_at, u.`+strings.ReplaceAll(userCols, ", ", ", u.")+`
		FROM user_sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ? AND NOT u.disabled`, tokenHash, time.Now().UTC())
	var u User
	var last sql.NullTime
	err := row.Scan(&sessionID, &lastUsed, &u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.Disabled, &u.CreatedAt, &last)
	if err != nil {
		return User{}, false
	}
	if last.Valid {
		u.LastLoginAt = &last.Time
	}
	if time.Since(lastUsed) > time.Minute {
		go func() { // best effort; don't slow down the request
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			now := time.Now().UTC()
			s.DB.ExecContext(ctx, "UPDATE user_sessions SET last_used_at = ?, expires_at = ? WHERE id = ?", now, now.Add(ttl), sessionID)
		}()
	}
	return u, true
}

// DeleteSession logs out one session.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM user_sessions WHERE token_hash = ?", tokenHash)
	return err
}

// DeleteUserSessions logs a user out everywhere.
func (s *Store) DeleteUserSessions(ctx context.Context, userID int) (int64, error) {
	res, err := s.DB.ExecContext(ctx, "DELETE FROM user_sessions WHERE user_id = ?", userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PruneSessions deletes expired sessions.
func (s *Store) PruneSessions(ctx context.Context) (int64, error) {
	res, err := s.DB.ExecContext(ctx, "DELETE FROM user_sessions WHERE expires_at < ?", time.Now().UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------- the auth middleware's view ----------

// LookupToken implements auth.KeyStore for both kinds of bearer tokens: API keys and
// login tokens from the frontend. A logged-in user appears as client "u<id>".
func (s *Store) LookupToken(ctx context.Context, hash string) (auth.Client, bool) {
	if c, ok := s.LookupByHash(ctx, hash); ok {
		return c, true
	}
	u, ok := s.SessionUser(ctx, hash, auth.SessionTTL)
	if !ok {
		return auth.Client{}, false
	}
	return auth.Client{ID: u.ClientID(), Name: cmpOr(u.Name, u.Email)}, true
}

// Tokens adapts the store to auth.KeyStore using LookupToken.
type Tokens struct{ *Store }

func (t Tokens) LookupByHash(ctx context.Context, hash string) (auth.Client, bool) {
	return t.Store.LookupToken(ctx, hash)
}
