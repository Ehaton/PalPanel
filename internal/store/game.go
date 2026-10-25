package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// ---------- key/value settings ----------

// GetJSON loads a JSON value stored under key into v; a missing key leaves v unchanged.
func (s *Store) GetJSON(ctx context.Context, key string, v any) error {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), v)
}

// SetJSON stores v as JSON under key.
func (s *Store) SetJSON(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, string(b))
	return err
}

// ---------- allow list ----------

// AllowEntry is an approved player.
type AllowEntry struct {
	UserID  string `json:"userId"`
	Name    string `json:"name"`
	AddedAt int64  `json:"addedAt"`
}

// ListAllow returns approved players by name.
func (s *Store) ListAllow(ctx context.Context) ([]AllowEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, name, added_at FROM allowlist ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AllowEntry{}
	for rows.Next() {
		var e AllowEntry
		if err := rows.Scan(&e.UserID, &e.Name, &e.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AddAllow approves a player (or renames an existing entry).
func (s *Store) AddAllow(ctx context.Context, userID, name string, addedAt int64) error {
	if addedAt == 0 {
		addedAt = now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO allowlist (user_id, name, added_at) VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE allowlist.name END`, userID, name, addedAt)
	return err
}

// RemoveAllow revokes approval.
func (s *Store) RemoveAllow(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM allowlist WHERE user_id = ?`, userID)
	return err
}

// ---------- admins (in-game role) ----------

// Admin is a player granted in-game admin.
type Admin struct {
	PlayerID string `json:"playerId"`
	UserID   string `json:"userId"`
	Name     string `json:"name"`
	AddedAt  int64  `json:"addedAt"`
}

// ListAdmins returns players marked Admin.
func (s *Store) ListAdmins(ctx context.Context) ([]Admin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT player_id, user_id, name, added_at FROM admins ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Admin{}
	for rows.Next() {
		var a Admin
		if err := rows.Scan(&a.PlayerID, &a.UserID, &a.Name, &a.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetAdmin adds or removes a player from the admin role.
func (s *Store) SetAdmin(ctx context.Context, a Admin, admin bool) error {
	if !admin {
		_, err := s.db.ExecContext(ctx, `DELETE FROM admins WHERE player_id = ?`, a.PlayerID)
		return err
	}
	if a.AddedAt == 0 {
		a.AddedAt = now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO admins (player_id, user_id, name, added_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(player_id) DO UPDATE SET user_id = excluded.user_id, name = excluded.name`, a.PlayerID, a.UserID, a.Name, a.AddedAt)
	return err
}

// ---------- player history ----------

// Player is the panel's record of someone who has played.
type Player struct {
	PlayerID    string   `json:"playerId"`
	UserID      string   `json:"userId"`
	Name        string   `json:"name"`
	Names       []string `json:"names"`
	FirstSeen   *int64   `json:"firstSeen"`
	LastSeen    *int64   `json:"lastSeen"`
	PlayMinutes float64  `json:"playMinutes"`
	Sessions    int      `json:"sessions"`
	Level       *int     `json:"level"`
	Buildings   *int     `json:"buildings"`
	Ping        *int     `json:"ping"`
	IP          string   `json:"ip"`
	Note        string   `json:"note"`
	Banned      bool     `json:"banned"`
}

const playerCols = `player_id, user_id, name, names, first_seen, last_seen, play_minutes, sessions, level, buildings, ping, ip, note, banned`

func scanPlayer(row interface{ Scan(...any) error }) (Player, error) {
	var p Player
	var names string
	var first, last, level, buildings, ping sql.NullInt64
	err := row.Scan(&p.PlayerID, &p.UserID, &p.Name, &names, &first, &last, &p.PlayMinutes, &p.Sessions, &level, &buildings, &ping, &p.IP, &p.Note, &p.Banned)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	json.Unmarshal([]byte(names), &p.Names)
	if p.Names == nil {
		p.Names = []string{}
	}
	p.FirstSeen, p.LastSeen = nullInt64(first), nullInt64(last)
	p.Level, p.Buildings, p.Ping = nullInt(level), nullInt(buildings), nullInt(ping)
	return p, nil
}

func nullInt64(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

func nullInt(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

// ListPlayers returns every player record.
func (s *Store) ListPlayers(ctx context.Context) ([]Player, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+playerCols+` FROM players`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Player{}
	for rows.Next() {
		p, err := scanPlayer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPlayer loads one record.
func (s *Store) GetPlayer(ctx context.Context, playerID string) (Player, error) {
	return scanPlayer(s.db.QueryRowContext(ctx, `SELECT `+playerCols+` FROM players WHERE player_id = ?`, playerID))
}

// PutPlayer inserts or replaces a record.
func (s *Store) PutPlayer(ctx context.Context, p Player) error {
	if p.Names == nil {
		p.Names = []string{}
	}
	names, _ := json.Marshal(p.Names)
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO players (`+playerCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.PlayerID, p.UserID, p.Name, string(names), p.FirstSeen, p.LastSeen, p.PlayMinutes, p.Sessions, p.Level, p.Buildings, p.Ping, p.IP, p.Note, p.Banned)
	return err
}

// DeletePlayer forgets a record.
func (s *Store) DeletePlayer(ctx context.Context, playerID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM players WHERE player_id = ?`, playerID)
	return err
}

// SetBannedByUser flags every record for a user ID as banned or not.
func (s *Store) SetBannedByUser(ctx context.Context, userID string, banned bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE players SET banned = ? WHERE user_id = ?`, banned, userID)
	return err
}

// PlayerEvent is a join or leave.
type PlayerEvent struct {
	At       int64  `json:"at"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	PlayerID string `json:"playerId"`
}

// AddPlayerEvent records a join or leave; at = 0 means now.
func (s *Store) AddPlayerEvent(ctx context.Context, e PlayerEvent) error {
	if e.At == 0 {
		e.At = now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO player_events (at, kind, name, player_id) VALUES (?, ?, ?, ?)`, e.At, e.Kind, e.Name, e.PlayerID)
	return err
}

// ListPlayerEvents returns the newest events first.
func (s *Store) ListPlayerEvents(ctx context.Context, limit int) ([]PlayerEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, kind, name, player_id FROM player_events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlayerEvent{}
	for rows.Next() {
		var e PlayerEvent
		if err := rows.Scan(&e.At, &e.Kind, &e.Name, &e.PlayerID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- manual mods ----------

// ModFile maps a file in the staged archive to where it's installed.
type ModFile struct {
	Src  string `json:"src"`
	Dest string `json:"dest"`
}

// ManualMod is a Nexus/Vortex-style mod installed by file layout.
type ManualMod struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	File        string    `json:"file"`
	Types       []string  `json:"types"`
	Needs       []string  `json:"needs"`
	Files       []ModFile `json:"files"`
	Ignored     int       `json:"ignored"`
	Enabled     bool      `json:"enabled"`
	Removed     bool      `json:"removed"`
	RemoveFiles []string  `json:"removeFiles"`
	Note        string    `json:"note"`
	AddedAt     int64     `json:"addedAt"`
}

const modCols = `id, name, file, types, needs, files, ignored, enabled, removed, remove_files, note, added_at`

func scanMod(row interface{ Scan(...any) error }) (ManualMod, error) {
	var m ManualMod
	var types, needs, files, remove string
	err := row.Scan(&m.ID, &m.Name, &m.File, &types, &needs, &files, &m.Ignored, &m.Enabled, &m.Removed, &remove, &m.Note, &m.AddedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	json.Unmarshal([]byte(types), &m.Types)
	json.Unmarshal([]byte(needs), &m.Needs)
	json.Unmarshal([]byte(files), &m.Files)
	json.Unmarshal([]byte(remove), &m.RemoveFiles)
	return m, nil
}

// ListManualMods returns installed manual mods (including ones pending removal).
func (s *Store) ListManualMods(ctx context.Context) ([]ManualMod, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+modCols+` FROM manual_mods ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ManualMod{}
	for rows.Next() {
		m, err := scanMod(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetManualMod loads one mod.
func (s *Store) GetManualMod(ctx context.Context, id string) (ManualMod, error) {
	return scanMod(s.db.QueryRowContext(ctx, `SELECT `+modCols+` FROM manual_mods WHERE id = ?`, id))
}

// PutManualMod inserts or replaces a mod.
func (s *Store) PutManualMod(ctx context.Context, m ManualMod) error {
	j := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if m.AddedAt == 0 {
		m.AddedAt = now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO manual_mods (`+modCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.Name, m.File, j(orEmpty(m.Types)), j(orEmpty(m.Needs)), j(m.Files), m.Ignored, m.Enabled, m.Removed, j(orEmpty(m.RemoveFiles)), m.Note, m.AddedAt)
	return err
}

// DeleteManualMod removes a mod record.
func (s *Store) DeleteManualMod(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM manual_mods WHERE id = ?`, id)
	return err
}

func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
