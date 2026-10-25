// Package store keeps PalPanel's data in a single SQLite file.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, so builds need no C compiler
)

// ErrNotFound is returned when a row doesn't exist.
var ErrNotFound = errors.New("not found")

// Store wraps the database handle.
type Store struct{ db *sql.DB }

// migrations run in order; each index+1 becomes PRAGMA user_version once applied.
// Append only: never edit a migration that has shipped.
var migrations = []string{
	`CREATE TABLE users (
		id            INTEGER PRIMARY KEY,
		username      TEXT NOT NULL UNIQUE COLLATE NOCASE,
		password_hash TEXT NOT NULL,
		role          TEXT NOT NULL,
		disabled      INTEGER NOT NULL DEFAULT 0,
		created_at    INTEGER NOT NULL,
		last_login_at INTEGER
	);
	CREATE TABLE sessions (
		token_hash TEXT PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		csrf       TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		ip         TEXT NOT NULL,
		user_agent TEXT NOT NULL
	);
	CREATE INDEX sessions_user ON sessions(user_id);
	CREATE TABLE audit (
		id       INTEGER PRIMARY KEY,
		at       INTEGER NOT NULL,
		username TEXT NOT NULL,
		action   TEXT NOT NULL,
		target   TEXT NOT NULL,
		detail   TEXT NOT NULL,
		ip       TEXT NOT NULL
	);
	CREATE INDEX audit_at ON audit(at);
	CREATE TABLE jobs (
		id          INTEGER PRIMARY KEY,
		kind        TEXT NOT NULL,
		status      TEXT NOT NULL,
		message     TEXT NOT NULL,
		username    TEXT NOT NULL,
		created_at  INTEGER NOT NULL,
		finished_at INTEGER
	);`,
	`CREATE TABLE kv (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	CREATE TABLE allowlist (
		user_id  TEXT PRIMARY KEY,
		name     TEXT NOT NULL,
		added_at INTEGER NOT NULL
	);
	CREATE TABLE admins (
		player_id TEXT PRIMARY KEY,
		user_id   TEXT NOT NULL,
		name      TEXT NOT NULL,
		added_at  INTEGER NOT NULL
	);
	CREATE TABLE players (
		player_id    TEXT PRIMARY KEY,
		user_id      TEXT NOT NULL DEFAULT '',
		name         TEXT NOT NULL DEFAULT '',
		names        TEXT NOT NULL DEFAULT '[]',
		first_seen   INTEGER,
		last_seen    INTEGER,
		play_minutes REAL NOT NULL DEFAULT 0,
		sessions     INTEGER NOT NULL DEFAULT 0,
		level        INTEGER,
		buildings    INTEGER,
		ping         INTEGER,
		ip           TEXT NOT NULL DEFAULT '',
		note         TEXT NOT NULL DEFAULT '',
		banned       INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX players_user ON players(user_id);
	CREATE TABLE player_events (
		id        INTEGER PRIMARY KEY,
		at        INTEGER NOT NULL,
		kind      TEXT NOT NULL,
		name      TEXT NOT NULL,
		player_id TEXT NOT NULL
	);
	CREATE TABLE manual_mods (
		id           TEXT PRIMARY KEY,
		name         TEXT NOT NULL,
		file         TEXT NOT NULL,
		types        TEXT NOT NULL,
		needs        TEXT NOT NULL,
		files        TEXT NOT NULL,
		ignored      INTEGER NOT NULL DEFAULT 0,
		enabled      INTEGER NOT NULL DEFAULT 0,
		removed      INTEGER NOT NULL DEFAULT 0,
		remove_files TEXT NOT NULL DEFAULT '[]',
		note         TEXT NOT NULL DEFAULT '',
		added_at     INTEGER NOT NULL
	);`,
}

// Open opens (creating if needed) the database at path and applies migrations.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	// One writer at a time avoids SQLITE_BUSY; the panel's load is tiny.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func now() int64 { return time.Now().Unix() }

// ---------- users ----------

// User is an account that can sign in to the panel.
type User struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"`
	Disabled     bool   `json:"disabled"`
	CreatedAt    int64  `json:"createdAt"`
	LastLoginAt  *int64 `json:"lastLoginAt"`
}

const userCols = `id, username, password_hash, role, disabled, created_at, last_login_at`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	var last sql.NullInt64
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Disabled, &u.CreatedAt, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	if last.Valid {
		u.LastLoginAt = &last.Int64
	}
	return u, err
}

// CountUsers returns how many accounts exist.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// CreateUser inserts an account.
func (s *Store) CreateUser(ctx context.Context, username, hash, role string) (User, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, created_at) VALUES (?, ?, ?, ?)`,
		username, hash, role, now())
	if err != nil {
		return User{}, err
	}
	id, _ := res.LastInsertId()
	return s.UserByID(ctx, id)
}

// UserByID looks up an account by id.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

// UserByName looks up an account by username (case-insensitive).
func (s *Store) UserByName(ctx context.Context, name string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, name))
}

// ListUsers returns every account.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateUser saves role, disabled, and (if non-empty) a new password hash.
func (s *Store) UpdateUser(ctx context.Context, id int64, role string, disabled bool, hash string) error {
	if hash != "" {
		_, err := s.db.ExecContext(ctx, `UPDATE users SET role = ?, disabled = ?, password_hash = ? WHERE id = ?`, role, disabled, hash, id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE users SET role = ?, disabled = ? WHERE id = ?`, role, disabled, id)
	return err
}

// DeleteUser removes an account and its sessions.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	return err
}

// TouchLogin records a successful sign-in.
func (s *Store) TouchLogin(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, now(), id)
	return err
}

// ---------- sessions ----------

// Session is a signed-in browser.
type Session struct {
	TokenHash string
	UserID    int64
	CSRF      string
	ExpiresAt int64
}

// CreateSession stores a session keyed by the hash of its cookie token.
func (s *Store) CreateSession(ctx context.Context, tokenHash string, userID int64, csrf string, ttl time.Duration, ip, ua string) error {
	t := now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, csrf, created_at, expires_at, ip, user_agent) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tokenHash, userID, csrf, t, t+int64(ttl.Seconds()), ip, ua)
	return err
}

// SessionByHash returns an unexpired session.
func (s *Store) SessionByHash(ctx context.Context, tokenHash string) (Session, error) {
	var ss Session
	err := s.db.QueryRowContext(ctx, `SELECT token_hash, user_id, csrf, expires_at FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		tokenHash, now()).Scan(&ss.TokenHash, &ss.UserID, &ss.CSRF, &ss.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ss, ErrNotFound
	}
	return ss, err
}

// DeleteSession signs one browser out.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteUserSessions signs an account out everywhere.
func (s *Store) DeleteUserSessions(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// PruneSessions deletes expired sessions.
func (s *Store) PruneSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now())
	return err
}

// ---------- audit ----------

// AuditEntry is one recorded admin action.
type AuditEntry struct {
	ID       int64  `json:"id"`
	At       int64  `json:"at"`
	Username string `json:"username"`
	Action   string `json:"action"`
	Target   string `json:"target"`
	Detail   string `json:"detail"`
	IP       string `json:"ip"`
}

// Audit records an action. Failures are returned but callers usually only log them.
func (s *Store) Audit(ctx context.Context, username, action, target, detail, ip string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit (at, username, action, target, detail, ip) VALUES (?, ?, ?, ?, ?, ?)`,
		now(), username, action, target, detail, ip)
	return err
}

// ListAudit returns entries newest first, optionally filtered by a search term.
func (s *Store) ListAudit(ctx context.Context, q string, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	like := "%" + q + "%"
	rows, err := s.db.QueryContext(ctx, `SELECT id, at, username, action, target, detail, ip FROM audit
		WHERE ? = '' OR username LIKE ? OR action LIKE ? OR target LIKE ? OR detail LIKE ?
		ORDER BY id DESC LIMIT ?`, q, like, like, like, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.At, &e.Username, &e.Action, &e.Target, &e.Detail, &e.IP); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- jobs ----------

// Job is a background task such as a restart.
type Job struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	Status     string `json:"status"` // running, ok, failed
	Message    string `json:"message"`
	Username   string `json:"username"`
	CreatedAt  int64  `json:"createdAt"`
	FinishedAt *int64 `json:"finishedAt"`
}

// CreateJob records a job as running.
func (s *Store) CreateJob(ctx context.Context, kind, username, message string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO jobs (kind, status, message, username, created_at) VALUES (?, 'running', ?, ?, ?)`,
		kind, message, username, now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateJob sets a job's progress message, and its final status when done.
func (s *Store) UpdateJob(ctx context.Context, id int64, status, message string) error {
	if status == "running" {
		_, err := s.db.ExecContext(ctx, `UPDATE jobs SET message = ? WHERE id = ?`, message, id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ?, message = ?, finished_at = ? WHERE id = ?`, status, message, now(), id)
	return err
}

// ListJobs returns the most recent jobs, newest first.
func (s *Store) ListJobs(ctx context.Context, limit int) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, status, message, username, created_at, finished_at FROM jobs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		var j Job
		var fin sql.NullInt64
		if err := rows.Scan(&j.ID, &j.Kind, &j.Status, &j.Message, &j.Username, &j.CreatedAt, &fin); err != nil {
			return nil, err
		}
		if fin.Valid {
			j.FinishedAt = &fin.Int64
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FailOrphanedJobs marks jobs left "running" by a previous process as failed.
func (s *Store) FailOrphanedJobs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'failed', message = 'Interrupted: PalPanel restarted while this was running', finished_at = ? WHERE status = 'running'`, now())
	return err
}
