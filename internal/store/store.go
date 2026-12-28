// Package store persists users, API tokens, user-scoped Moodle connections,
// and attendance mark history in SQLite.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound   = errors.New("not found")
	ErrEmailTaken = errors.New("email already registered")
)

type Store struct {
	db *sql.DB
}

type User struct {
	ID           int64
	Email        string
	PasswordHash string
}

const (
	AuthModePassword = "password"
	AuthModeBrowser  = "browser"
)

// UserMoodle is one user's private Moodle connection and encrypted credentials
// and/or encrypted browser session cookie jar.
type UserMoodle struct {
	ID               int64
	UserID           int64
	URL              string
	Name             string
	MoodleEmail      string
	PasswordEnc      []byte
	AuthMode         string // password|browser
	CookiesEnc       []byte
	CookiesUpdatedAt int64
	CreatedAt        int64
	UpdatedAt        int64
}

// AttendanceMark is a persisted record of an attendance marking attempt.
type AttendanceMark struct {
	ID         int64  `json:"id"`
	UserID     int64  `json:"-"`
	MoodleID   int64  `json:"moodle_id"`
	MoodleName string `json:"moodle_name"`
	Link       string `json:"link"`
	Status     string `json:"status"` // confirmed|timeout|failed
	Code       string `json:"code"`
	Method     string `json:"method"` // auto|form|already|""
	Detail     string `json:"detail"`
	DurationMS int64  `json:"duration_ms"`
	CreatedAt  string `json:"created_at"` // RFC3339 UTC
}

func Open(path string) (*Store, error) {
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One writer connection avoids SQLITE_BUSY churn entirely; reads are
	// fast and the workload is tiny.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite ping: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY,
	email         TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	created_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS auth_tokens (
	id         INTEGER PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token_hash TEXT NOT NULL UNIQUE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS user_moodles (
	id                 INTEGER PRIMARY KEY,
	user_id            INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	url                TEXT NOT NULL,
	name               TEXT NOT NULL,
	moodle_email       TEXT NOT NULL,
	password_enc       BLOB NOT NULL,
	auth_mode          TEXT NOT NULL DEFAULT 'password',
	cookies_enc        BLOB,
	cookies_updated_at INTEGER NOT NULL DEFAULT 0,
	created_at         INTEGER NOT NULL,
	updated_at         INTEGER NOT NULL,
	UNIQUE(user_id, url)
);
CREATE TABLE IF NOT EXISTS attendance_marks (
	id          INTEGER PRIMARY KEY,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	moodle_id   INTEGER NOT NULL DEFAULT 0,
	moodle_name TEXT NOT NULL DEFAULT '',
	link        TEXT NOT NULL,
	status      TEXT NOT NULL,
	code        TEXT NOT NULL,
	method      TEXT NOT NULL DEFAULT '',
	detail      TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tokens_user ON auth_tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_tokens_expires ON auth_tokens(expires_at);
CREATE INDEX IF NOT EXISTS idx_user_moodles_user ON user_moodles(user_id);
CREATE INDEX IF NOT EXISTS idx_att_marks_user_created ON attendance_marks(user_id, created_at DESC, id DESC);
`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	return s.ensureUserMoodleColumns()
}

func (s *Store) ensureUserMoodleColumns() error {
	rows, err := s.db.Query(`PRAGMA table_info(user_moodles)`)
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		cols[strings.ToLower(name)] = true
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	alters := []struct {
		col string
		sql string
	}{
		{"auth_mode", `ALTER TABLE user_moodles ADD COLUMN auth_mode TEXT NOT NULL DEFAULT 'password'`},
		{"cookies_enc", `ALTER TABLE user_moodles ADD COLUMN cookies_enc BLOB`},
		{"cookies_updated_at", `ALTER TABLE user_moodles ADD COLUMN cookies_updated_at INTEGER NOT NULL DEFAULT 0`},
	}
	for _, a := range alters {
		if !cols[a.col] {
			if _, err := s.db.Exec(a.sql); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- users & tokens ---

func (s *Store) CreateUser(email, passwordHash string) (int64, error) {
	res, err := s.db.Exec(
		`INSERT INTO users(email, password_hash, created_at) VALUES(?,?,?)`,
		email, passwordHash, time.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return 0, ErrEmailTaken
		}
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UserByEmail(email string) (*User, error) {
	u := &User{}
	err := s.db.QueryRow(`SELECT id, email, password_hash FROM users WHERE email = ?`, email).
		Scan(&u.ID, &u.Email, &u.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) CreateToken(userID int64, tokenHash string, ttl time.Duration) error {
	now := time.Now()
	_, err := s.db.Exec(
		`INSERT INTO auth_tokens(user_id, token_hash, created_at, expires_at) VALUES(?,?,?,?)`,
		userID, tokenHash, now.Unix(), now.Add(ttl).Unix())
	return err
}

func (s *Store) UserByToken(tokenHash string) (*User, error) {
	u := &User{}
	err := s.db.QueryRow(`
		SELECT u.id, u.email, u.password_hash
		FROM auth_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ? AND t.expires_at > ?`,
		tokenHash, time.Now().Unix()).
		Scan(&u.ID, &u.Email, &u.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) DeleteToken(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM auth_tokens WHERE token_hash = ?`, tokenHash)
	return err
}

// PruneExpiredTokens removes expired rows from auth_tokens.
func (s *Store) PruneExpiredTokens() (int64, error) {
	res, err := s.db.Exec(`DELETE FROM auth_tokens WHERE expires_at <= ?`, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- user-scoped moodles ---

// NormalizeURL canonicalizes a Moodle base URL so link matching is reliable.
func NormalizeURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid moodle url %q", raw)
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	return u.String(), nil
}

// DefaultMoodleName derives a clean display label from a normalized Moodle URL.
func DefaultMoodleName(normURL string) string {
	u, err := url.Parse(normURL)
	if err != nil || u.Hostname() == "" {
		return normURL
	}
	return u.Hostname()
}

// UpsertUserMoodle creates or updates one user's password-authenticated Moodle
// connection by (user_id, normalized_url).
func (s *Store) UpsertUserMoodle(userID int64, rawURL, name, moodleEmail string, pwEnc []byte) (*UserMoodle, bool, error) {
	return s.UpsertUserMoodleWithAuth(userID, rawURL, name, moodleEmail, AuthModePassword, pwEnc, nil)
}

// UpsertUserMoodleWithAuth creates or updates a user's Moodle connection with
// explicit auth_mode ("password" or "browser") and optional encrypted cookie jar.
func (s *Store) UpsertUserMoodleWithAuth(userID int64, rawURL, name, moodleEmail, authMode string, pwEnc, cookiesEnc []byte) (*UserMoodle, bool, error) {
	norm, err := NormalizeURL(rawURL)
	if err != nil {
		return nil, false, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = DefaultMoodleName(norm)
	}
	if authMode != AuthModeBrowser {
		authMode = AuthModePassword
	}
	if pwEnc == nil {
		pwEnc = []byte{}
	}
	now := time.Now().Unix()
	cookiesUpdatedAt := int64(0)
	if len(cookiesEnc) > 0 {
		cookiesUpdatedAt = now
	}

	existing, err := s.UserMoodleByURL(userID, norm)
	created := errors.Is(err, ErrNotFound)
	if err != nil && !created {
		return nil, false, err
	}

	if created {
		res, err := s.db.Exec(`
			INSERT INTO user_moodles(user_id, url, name, moodle_email, password_enc, auth_mode, cookies_enc, cookies_updated_at, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			userID, norm, name, moodleEmail, pwEnc, authMode, cookiesEnc, cookiesUpdatedAt, now, now)
		if err != nil {
			return nil, false, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, false, err
		}
		m, err := s.UserMoodleByID(userID, id)
		return m, true, err
	}

	_, err = s.db.Exec(`
		UPDATE user_moodles
		SET name = ?, moodle_email = ?, password_enc = ?, auth_mode = ?, cookies_enc = ?, cookies_updated_at = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		name, moodleEmail, pwEnc, authMode, cookiesEnc, cookiesUpdatedAt, now, existing.ID, userID)
	if err != nil {
		return nil, false, err
	}
	m, err := s.UserMoodleByID(userID, existing.ID)
	return m, false, err
}

func (s *Store) UpdateUserMoodle(userID, id int64, name, moodleEmail string, pwEnc []byte) (*UserMoodle, error) {
	if pwEnc == nil {
		pwEnc = []byte{}
	}
	now := time.Now().Unix()
	res, err := s.db.Exec(`
		UPDATE user_moodles
		SET name = ?, moodle_email = ?, password_enc = ?, auth_mode = ?, cookies_enc = NULL, cookies_updated_at = 0, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		name, moodleEmail, pwEnc, AuthModePassword, now, id, userID)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.UserMoodleByID(userID, id)
}

// UpdateUserMoodleMetadata updates display name (and optionally email) without
// changing auth_mode or credentials.
func (s *Store) UpdateUserMoodleMetadata(userID, id int64, name, moodleEmail string) (*UserMoodle, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec(`
		UPDATE user_moodles
		SET name = ?, moodle_email = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		name, moodleEmail, now, id, userID)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.UserMoodleByID(userID, id)
}

// UpdateUserMoodleBrowserSession saves a newly verified browser cookie jar for
// an existing Moodle connection and switches its auth_mode to "browser".
func (s *Store) UpdateUserMoodleBrowserSession(userID, id int64, name, moodleEmail string, cookiesEnc []byte) (*UserMoodle, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec(`
		UPDATE user_moodles
		SET name = ?, moodle_email = ?, auth_mode = ?, cookies_enc = ?, cookies_updated_at = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		name, moodleEmail, AuthModeBrowser, cookiesEnc, now, now, id, userID)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.UserMoodleByID(userID, id)
}

// UpdateUserMoodleCookies updates only the encrypted cookie jar blob (e.g. when
// a live session refreshes Moodle or IdP cookies).
func (s *Store) UpdateUserMoodleCookies(userID, id int64, cookiesEnc []byte) error {
	now := time.Now().Unix()
	ts := now
	if len(cookiesEnc) == 0 {
		ts = 0
	}
	_, err := s.db.Exec(`
		UPDATE user_moodles
		SET cookies_enc = ?, cookies_updated_at = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		cookiesEnc, ts, now, id, userID)
	return err
}

// ClearUserMoodleCookies removes any persisted cookie jar for the Moodle connection.
func (s *Store) ClearUserMoodleCookies(userID, id int64) error {
	return s.UpdateUserMoodleCookies(userID, id, nil)
}

func (s *Store) DeleteUserMoodle(userID, id int64) error {
	res, err := s.db.Exec(`DELETE FROM user_moodles WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanUserMoodle(scan func(dest ...any) error) (*UserMoodle, error) {
	m := &UserMoodle{}
	err := scan(&m.ID, &m.UserID, &m.URL, &m.Name, &m.MoodleEmail, &m.PasswordEnc, &m.AuthMode, &m.CookiesEnc, &m.CookiesUpdatedAt, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if m.AuthMode == "" {
		m.AuthMode = AuthModePassword
	}
	return m, nil
}

func (s *Store) UserMoodleByID(userID, id int64) (*UserMoodle, error) {
	row := s.db.QueryRow(`
		SELECT id, user_id, url, name, moodle_email, password_enc, auth_mode, cookies_enc, cookies_updated_at, created_at, updated_at
		FROM user_moodles WHERE id = ? AND user_id = ?`,
		id, userID)
	m, err := scanUserMoodle(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) UserMoodleByURL(userID int64, normURL string) (*UserMoodle, error) {
	row := s.db.QueryRow(`
		SELECT id, user_id, url, name, moodle_email, password_enc, auth_mode, cookies_enc, cookies_updated_at, created_at, updated_at
		FROM user_moodles WHERE user_id = ? AND url = ?`,
		userID, normURL)
	m, err := scanUserMoodle(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) ListUserMoodles(userID int64) ([]UserMoodle, error) {
	rows, err := s.db.Query(`
		SELECT id, user_id, url, name, moodle_email, password_enc, auth_mode, cookies_enc, cookies_updated_at, created_at, updated_at
		FROM user_moodles WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserMoodle, 0)
	for rows.Next() {
		m, err := scanUserMoodle(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// MatchUserMoodle returns the user's Moodle whose base URL is the longest
// path-boundary prefix of link.
func (s *Store) MatchUserMoodle(userID int64, link string) (*UserMoodle, error) {
	lower := strings.ToLower(strings.TrimSpace(link))
	ms, err := s.ListUserMoodles(userID)
	if err != nil {
		return nil, err
	}
	var best *UserMoodle
	bestLen := -1
	for i := range ms {
		base := strings.ToLower(ms[i].URL)
		if lower == base || strings.HasPrefix(lower, base+"/") || strings.HasPrefix(lower, base+"?") {
			if len(base) > bestLen {
				best = &ms[i]
				bestLen = len(base)
			}
		}
	}
	if best == nil {
		return nil, ErrNotFound
	}
	return best, nil
}

// --- attendance mark history ---

func (s *Store) InsertAttendanceMark(m *AttendanceMark) (*AttendanceMark, error) {
	now := time.Now().UTC()
	res, err := s.db.Exec(`
		INSERT INTO attendance_marks(user_id, moodle_id, moodle_name, link, status, code, method, detail, duration_ms, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		m.UserID, m.MoodleID, m.MoodleName, m.Link, m.Status, m.Code, m.Method, m.Detail, m.DurationMS, now.Unix())
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	cp := *m
	cp.ID = id
	cp.CreatedAt = now.Format(time.RFC3339)
	return &cp, nil
}

func (s *Store) ListAttendanceMarks(userID int64, limit int) ([]AttendanceMark, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`
		SELECT id, user_id, moodle_id, moodle_name, link, status, code, method, detail, duration_ms, created_at
		FROM attendance_marks
		WHERE user_id = ?
		ORDER BY created_at DESC, id DESC
		LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AttendanceMark, 0)
	for rows.Next() {
		var m AttendanceMark
		var ts int64
		if err := rows.Scan(&m.ID, &m.UserID, &m.MoodleID, &m.MoodleName, &m.Link, &m.Status, &m.Code, &m.Method, &m.Detail, &m.DurationMS, &ts); err != nil {
			return nil, err
		}
		m.CreatedAt = time.Unix(ts, 0).UTC().Format(time.RFC3339)
		out = append(out, m)
	}
	return out, rows.Err()
}
