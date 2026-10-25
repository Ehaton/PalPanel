// Package auth holds roles, password hashing, session tokens, and login throttling.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// Role is an account's permission level; higher includes everything below.
type Role int

const (
	Viewer Role = iota + 1
	Moderator
	Admin
	Owner
)

var roleNames = map[Role]string{Viewer: "viewer", Moderator: "moderator", Admin: "admin", Owner: "owner"}

func (r Role) String() string { return roleNames[r] }

// ParseRole converts a stored role name; unknown names are an error.
func ParseRole(s string) (Role, error) {
	for r, n := range roleNames {
		if n == strings.ToLower(s) {
			return r, nil
		}
	}
	return 0, errors.New("unknown role " + s)
}

// MinPasswordLength is the shortest password accepted.
const MinPasswordLength = 10

// CheckPasswordPolicy rejects passwords that are too short or too long for bcrypt.
func CheckPasswordPolicy(pw string) error {
	if utf8.RuneCountInString(pw) < MinPasswordLength {
		return errors.New("password must be at least 10 characters")
	}
	if len(pw) > 72 {
		return errors.New("password must be at most 72 bytes")
	}
	return nil
}

// HashPassword returns a bcrypt hash.
func HashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	return string(b), err
}

// CheckPassword compares pw against a bcrypt hash.
func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// dummyHash lets failed lookups take as long as real checks, hiding which usernames exist.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("palpanel-timing-equalizer"), 12)

// BurnPasswordCheck spends the same time as CheckPassword.
func BurnPasswordCheck(pw string) { _ = bcrypt.CompareHashAndPassword(dummyHash, []byte(pw)) }

// NewToken returns a random URL-safe token.
func NewToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the OS random source failing is unrecoverable
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is how session tokens are stored, so a leaked database can't be replayed.
func HashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// Limiter locks out keys (an IP or a username) after repeated failures.
type Limiter struct {
	mu      sync.Mutex
	entries map[string]*limitEntry
	max     int
	window  time.Duration
	lockout time.Duration
	nowFunc func() time.Time
}

type limitEntry struct {
	fails int
	first time.Time
	until time.Time
}

// NewLimiter allows max failures per window before locking a key out for lockout.
func NewLimiter(max int, window, lockout time.Duration) *Limiter {
	return &Limiter{entries: map[string]*limitEntry{}, max: max, window: window, lockout: lockout, nowFunc: time.Now}
}

// Blocked reports whether key is locked out, and for how long.
func (l *Limiter) Blocked(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil {
		return false, 0
	}
	if left := e.until.Sub(l.nowFunc()); left > 0 {
		return true, left
	}
	return false, 0
}

// Fail records a failure for key.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.nowFunc()
	e := l.entries[key]
	if e == nil || t.Sub(e.first) > l.window {
		e = &limitEntry{first: t}
		l.entries[key] = e
	}
	e.fails++
	if e.fails >= l.max {
		e.until = t.Add(l.lockout)
		e.fails, e.first = 0, t
	}
}

// Reset clears key after a success.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.entries, key)
	l.mu.Unlock()
}
