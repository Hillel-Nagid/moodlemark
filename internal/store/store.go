// Package store persists users, API tokens, user-scoped and shared Moodle
// connections, share invites, and attendance mark history in SQLite.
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
	ErrNotFound              = errors.New("not found")
	ErrEmailTaken            = errors.New("email already registered")
	ErrInviteInvalid         = errors.New("share invite is invalid or expired")
	ErrInviteAlreadyRedeemed = errors.New("share invite has already been used")
	ErrAlreadyShared         = errors.New("moodle is already shared with this account")
	ErrSelfShare             = errors.New("cannot accept your own share invite")
	ErrForbidden             = errors.New("forbidden")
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

// UserMoodle is one owner's Moodle connection and encrypted credentials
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
	AutoMark         bool
	CreatedAt        int64
	UpdatedAt        int64
}

// AccessibleMoodle is a Moodle connection visible to a specific MoodleMark user,
// either as its owner or as an active linked recipient via moodle_shares.
type AccessibleMoodle struct {
	Moodle     UserMoodle
	IsOwner    bool
	OwnerEmail string
	Alias      string // recipient-local display label override
	AutoMark   bool   // caller's per-Moodle auto-mark setting
	ShareCount int    // active recipients (populated for owner)
}

// DisplayName returns the recipient's local alias if set, otherwise the Moodle name.
func (a *AccessibleMoodle) DisplayName() string {
	if !a.IsOwner && strings.TrimSpace(a.Alias) != "" {
		return strings.TrimSpace(a.Alias)
	}
	return a.Moodle.Name
}

// MoodleShare represents an active linked recipient on a shared Moodle.
type MoodleShare struct {
	ID        int64  `json:"id"`
	MoodleID  int64  `json:"moodle_id"`
	UserID    int64  `json:"user_id"`
	UserEmail string `json:"email"`
	Alias     string `json:"-"`
	AutoMark  bool   `json:"-"`
	CreatedAt string `json:"created_at"` // RFC3339 UTC
}

// MoodleShareInvite represents a single-use expiring invite link for a Moodle.
type MoodleShareInvite struct {
	ID              int64  `json:"id"`
	MoodleID        int64  `json:"moodle_id"`
	CreatedByUserID int64  `json:"-"`
	CreatedAt       string `json:"created_at"` // RFC3339 UTC
	ExpiresAt       string `json:"expires_at"` // RFC3339 UTC
}

// AttendanceMark is a persisted record of an attendance marking attempt.
type AttendanceMark struct {
	ID                int64  `json:"id"`
	UserID            int64  `json:"-"`
	TriggeredByUserID int64  `json:"-"`
	TriggeredByEmail  string `json:"triggered_by_email,omitempty"`
	TriggeredBySelf   bool   `json:"triggered_by_self,omitempty"`
	MoodleID          int64  `json:"moodle_id"`
	MoodleName        string `json:"moodle_name"`
	Link              string `json:"link"`
	Status            string `json:"status"` // confirmed|timeout|failed
	Code              string `json:"code"`
	Method            string `json:"method"` // auto|form|already|""
	Detail            string `json:"detail"`
	DurationMS        int64  `json:"duration_ms"`
	CreatedAt         string `json:"created_at"` // RFC3339 UTC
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
	auto_mark          INTEGER NOT NULL DEFAULT 1,
	created_at         INTEGER NOT NULL,
	updated_at         INTEGER NOT NULL,
	UNIQUE(user_id, url)
);
CREATE TABLE IF NOT EXISTS moodle_shares (
	id         INTEGER PRIMARY KEY,
	moodle_id  INTEGER NOT NULL REFERENCES user_moodles(id) ON DELETE CASCADE,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	alias      TEXT NOT NULL DEFAULT '',
	auto_mark  INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	UNIQUE(moodle_id, user_id)
);
CREATE TABLE IF NOT EXISTS moodle_share_invites (
	id                  INTEGER PRIMARY KEY,
	moodle_id           INTEGER NOT NULL REFERENCES user_moodles(id) ON DELETE CASCADE,
	created_by_user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token_hash          TEXT NOT NULL UNIQUE,
	created_at          INTEGER NOT NULL,
	expires_at          INTEGER NOT NULL,
	redeemed_by_user_id INTEGER NOT NULL DEFAULT 0,
	redeemed_at         INTEGER NOT NULL DEFAULT 0,
	revoked_at          INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS attendance_marks (
	id                   INTEGER PRIMARY KEY,
	user_id              INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	triggered_by_user_id INTEGER NOT NULL DEFAULT 0,
	moodle_id            INTEGER NOT NULL DEFAULT 0,
	moodle_name          TEXT NOT NULL DEFAULT '',
	link                 TEXT NOT NULL,
	status               TEXT NOT NULL,
	code                 TEXT NOT NULL,
	method               TEXT NOT NULL DEFAULT '',
	detail               TEXT NOT NULL DEFAULT '',
	duration_ms          INTEGER NOT NULL DEFAULT 0,
	created_at           INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tokens_user ON auth_tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_tokens_expires ON auth_tokens(expires_at);
CREATE INDEX IF NOT EXISTS idx_user_moodles_user ON user_moodles(user_id);
CREATE INDEX IF NOT EXISTS idx_moodle_shares_user ON moodle_shares(user_id);
CREATE INDEX IF NOT EXISTS idx_moodle_shares_moodle ON moodle_shares(moodle_id);
CREATE INDEX IF NOT EXISTS idx_share_invites_moodle ON moodle_share_invites(moodle_id);
CREATE INDEX IF NOT EXISTS idx_share_invites_expires ON moodle_share_invites(expires_at);
CREATE INDEX IF NOT EXISTS idx_att_marks_user_created ON attendance_marks(user_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_att_marks_moodle_created ON attendance_marks(moodle_id, created_at DESC, id DESC);
`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	if err := s.ensureTableColumns("user_moodles", []columnAlter{
		{"auth_mode", `ALTER TABLE user_moodles ADD COLUMN auth_mode TEXT NOT NULL DEFAULT 'password'`},
		{"cookies_enc", `ALTER TABLE user_moodles ADD COLUMN cookies_enc BLOB`},
		{"cookies_updated_at", `ALTER TABLE user_moodles ADD COLUMN cookies_updated_at INTEGER NOT NULL DEFAULT 0`},
		{"auto_mark", `ALTER TABLE user_moodles ADD COLUMN auto_mark INTEGER NOT NULL DEFAULT 1`},
	}); err != nil {
		return err
	}
	return s.ensureTableColumns("attendance_marks", []columnAlter{
		{"triggered_by_user_id", `ALTER TABLE attendance_marks ADD COLUMN triggered_by_user_id INTEGER NOT NULL DEFAULT 0`},
	})
}

type columnAlter struct {
	col string
	sql string
}

func (s *Store) ensureTableColumns(table string, alters []columnAlter) error {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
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
	for _, a := range alters {
		if !cols[a.col] {
			if _, err := s.db.Exec(a.sql); err != nil {
				return err
			}
		}
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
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

func (s *Store) UserByID(id int64) (*User, error) {
	u := &User{}
	err := s.db.QueryRow(`SELECT id, email, password_hash FROM users WHERE id = ?`, id).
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
			INSERT INTO user_moodles(user_id, url, name, moodle_email, password_enc, auth_mode, cookies_enc, cookies_updated_at, auto_mark, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,1,?,?)`,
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

// UpdateOwnerMoodleAutoMark sets the owner's per-Moodle auto_mark toggle.
func (s *Store) UpdateOwnerMoodleAutoMark(ownerID, id int64, autoMark bool) error {
	now := time.Now().Unix()
	res, err := s.db.Exec(`
		UPDATE user_moodles
		SET auto_mark = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		boolToInt(autoMark), now, id, ownerID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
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

// UpdateMoodleCookiesByID updates only the encrypted cookie jar on a Moodle
// connection while preserving its auth_mode and encrypted password intact.
// Used when a linked recipient refreshes browser cookies on a shared Moodle.
func (s *Store) UpdateMoodleCookiesByID(moodleID int64, cookiesEnc []byte) error {
	now := time.Now().Unix()
	ts := now
	if len(cookiesEnc) == 0 {
		ts = 0
	}
	res, err := s.db.Exec(`
		UPDATE user_moodles
		SET cookies_enc = ?, cookies_updated_at = ?, updated_at = ?
		WHERE id = ?`,
		cookiesEnc, ts, now, moodleID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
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

const userMoodleSelectCols = `id, user_id, url, name, moodle_email, password_enc, auth_mode, cookies_enc, cookies_updated_at, auto_mark, created_at, updated_at`

func scanUserMoodle(scan func(dest ...any) error) (*UserMoodle, error) {
	m := &UserMoodle{}
	var autoMark int
	err := scan(&m.ID, &m.UserID, &m.URL, &m.Name, &m.MoodleEmail, &m.PasswordEnc, &m.AuthMode, &m.CookiesEnc, &m.CookiesUpdatedAt, &autoMark, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if m.AuthMode == "" {
		m.AuthMode = AuthModePassword
	}
	m.AutoMark = autoMark != 0
	return m, nil
}

func (s *Store) UserMoodleByID(userID, id int64) (*UserMoodle, error) {
	row := s.db.QueryRow(
		`SELECT `+userMoodleSelectCols+` FROM user_moodles WHERE id = ? AND user_id = ?`,
		id, userID)
	m, err := scanUserMoodle(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) UserMoodleByURL(userID int64, normURL string) (*UserMoodle, error) {
	row := s.db.QueryRow(
		`SELECT `+userMoodleSelectCols+` FROM user_moodles WHERE user_id = ? AND url = ?`,
		userID, normURL)
	m, err := scanUserMoodle(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) ListUserMoodles(userID int64) ([]UserMoodle, error) {
	rows, err := s.db.Query(
		`SELECT `+userMoodleSelectCols+` FROM user_moodles WHERE user_id = ? ORDER BY id`, userID)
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

// MatchUserMoodle returns the user's owned Moodle whose base URL is the longest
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

// --- accessible & shared moodles ---

func (s *Store) AccessibleMoodleByID(userID, moodleID int64) (*AccessibleMoodle, error) {
	row := s.db.QueryRow(`
		SELECT
			um.id, um.user_id, um.url, um.name, um.moodle_email, um.password_enc,
			um.auth_mode, um.cookies_enc, um.cookies_updated_at, um.auto_mark,
			um.created_at, um.updated_at,
			owner.email,
			CASE WHEN um.user_id = ? THEN 1 ELSE 0 END AS is_owner,
			COALESCE(ms.alias, ''),
			CASE WHEN um.user_id = ? THEN um.auto_mark ELSE ms.auto_mark END AS eff_auto_mark,
			CASE WHEN um.user_id = ? THEN (SELECT COUNT(*) FROM moodle_shares s2 WHERE s2.moodle_id = um.id) ELSE 0 END AS share_count
		FROM user_moodles um
		JOIN users owner ON owner.id = um.user_id
		LEFT JOIN moodle_shares ms ON ms.moodle_id = um.id AND ms.user_id = ?
		WHERE um.id = ? AND (um.user_id = ? OR ms.user_id IS NOT NULL)`,
		userID, userID, userID, userID, moodleID, userID)

	a, err := scanAccessibleMoodle(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

func (s *Store) ListAccessibleMoodles(userID int64) ([]AccessibleMoodle, error) {
	rows, err := s.db.Query(`
		SELECT
			um.id, um.user_id, um.url, um.name, um.moodle_email, um.password_enc,
			um.auth_mode, um.cookies_enc, um.cookies_updated_at, um.auto_mark,
			um.created_at, um.updated_at,
			owner.email,
			CASE WHEN um.user_id = ? THEN 1 ELSE 0 END AS is_owner,
			COALESCE(ms.alias, ''),
			CASE WHEN um.user_id = ? THEN um.auto_mark ELSE ms.auto_mark END AS eff_auto_mark,
			CASE WHEN um.user_id = ? THEN (SELECT COUNT(*) FROM moodle_shares s2 WHERE s2.moodle_id = um.id) ELSE 0 END AS share_count
		FROM user_moodles um
		JOIN users owner ON owner.id = um.user_id
		LEFT JOIN moodle_shares ms ON ms.moodle_id = um.id AND ms.user_id = ?
		WHERE um.user_id = ? OR ms.user_id IS NOT NULL
		ORDER BY is_owner DESC, um.id ASC`,
		userID, userID, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AccessibleMoodle, 0)
	for rows.Next() {
		a, err := scanAccessibleMoodle(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func scanAccessibleMoodle(scan func(dest ...any) error) (*AccessibleMoodle, error) {
	a := &AccessibleMoodle{}
	var ownerAutoMark, isOwner, effAutoMark int
	err := scan(
		&a.Moodle.ID, &a.Moodle.UserID, &a.Moodle.URL, &a.Moodle.Name, &a.Moodle.MoodleEmail, &a.Moodle.PasswordEnc,
		&a.Moodle.AuthMode, &a.Moodle.CookiesEnc, &a.Moodle.CookiesUpdatedAt, &ownerAutoMark,
		&a.Moodle.CreatedAt, &a.Moodle.UpdatedAt,
		&a.OwnerEmail, &isOwner, &a.Alias, &effAutoMark, &a.ShareCount,
	)
	if err != nil {
		return nil, err
	}
	if a.Moodle.AuthMode == "" {
		a.Moodle.AuthMode = AuthModePassword
	}
	a.Moodle.AutoMark = ownerAutoMark != 0
	a.IsOwner = isOwner != 0
	a.AutoMark = effAutoMark != 0
	return a, nil
}

// MatchAccessibleMoodles returns all accessible Moodles (owned + shared) whose
// base URL is the longest path-boundary prefix matching link.
func (s *Store) MatchAccessibleMoodles(userID int64, link string) ([]AccessibleMoodle, error) {
	lower := strings.ToLower(strings.TrimSpace(link))
	all, err := s.ListAccessibleMoodles(userID)
	if err != nil {
		return nil, err
	}
	bestLen := -1
	var matched []AccessibleMoodle
	for i := range all {
		base := strings.ToLower(all[i].Moodle.URL)
		if lower == base || strings.HasPrefix(lower, base+"/") || strings.HasPrefix(lower, base+"?") {
			if len(base) > bestLen {
				bestLen = len(base)
				matched = []AccessibleMoodle{all[i]}
			} else if len(base) == bestLen {
				matched = append(matched, all[i])
			}
		}
	}
	if len(matched) == 0 {
		return nil, ErrNotFound
	}
	return matched, nil
}

// UpdateSharedMoodlePreferences updates a linked recipient's local display alias
// and/or auto_mark toggle for a shared Moodle.
func (s *Store) UpdateSharedMoodlePreferences(userID, moodleID int64, alias *string, autoMark *bool) (*AccessibleMoodle, error) {
	var curAlias string
	var curAutoMark int
	err := s.db.QueryRow(
		`SELECT alias, auto_mark FROM moodle_shares WHERE moodle_id = ? AND user_id = ?`,
		moodleID, userID).Scan(&curAlias, &curAutoMark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	nextAlias := curAlias
	if alias != nil {
		nextAlias = strings.TrimSpace(*alias)
	}
	nextAuto := curAutoMark
	if autoMark != nil {
		nextAuto = boolToInt(*autoMark)
	}
	if _, err := s.db.Exec(
		`UPDATE moodle_shares SET alias = ?, auto_mark = ? WHERE moodle_id = ? AND user_id = ?`,
		nextAlias, nextAuto, moodleID, userID); err != nil {
		return nil, err
	}
	return s.AccessibleMoodleByID(userID, moodleID)
}

// HasActiveShares reports whether a Moodle connection currently has at least one linked recipient.
func (s *Store) HasActiveShares(moodleID int64) (bool, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM moodle_shares WHERE moodle_id = ?`, moodleID).Scan(&count)
	return count > 0, err
}

// --- share invites & share memberships ---

func (s *Store) CreateShareInvite(ownerID, moodleID int64, tokenHash string, ttl time.Duration) (*MoodleShareInvite, error) {
	if _, err := s.UserMoodleByID(ownerID, moodleID); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := time.Now().UTC()
	exp := now.Add(ttl)
	res, err := s.db.Exec(`
		INSERT INTO moodle_share_invites(moodle_id, created_by_user_id, token_hash, created_at, expires_at)
		VALUES(?,?,?,?,?)`,
		moodleID, ownerID, tokenHash, now.Unix(), exp.Unix())
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &MoodleShareInvite{
		ID:              id,
		MoodleID:        moodleID,
		CreatedByUserID: ownerID,
		CreatedAt:       now.Format(time.RFC3339),
		ExpiresAt:       exp.Format(time.RFC3339),
	}, nil
}

// ShareInviteStatus inspects an invite token hash for public status rendering
// without revealing private Moodle or owner details.
// Returns one of: "active", "used", "revoked", "expired", "not_found".
func (s *Store) ShareInviteStatus(tokenHash string) (string, time.Time, error) {
	var expiresAt, redeemedAt, revokedAt int64
	err := s.db.QueryRow(`
		SELECT expires_at, redeemed_at, revoked_at
		FROM moodle_share_invites
		WHERE token_hash = ?`, tokenHash).
		Scan(&expiresAt, &redeemedAt, &revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "not_found", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	exp := time.Unix(expiresAt, 0).UTC()
	switch {
	case revokedAt > 0:
		return "revoked", exp, nil
	case redeemedAt > 0:
		return "used", exp, nil
	case time.Now().Unix() >= expiresAt:
		return "expired", exp, nil
	default:
		return "active", exp, nil
	}
}

// ListMoodleShares returns active recipients and active pending invites for an owner's Moodle.
func (s *Store) ListMoodleShares(ownerID, moodleID int64) ([]MoodleShare, []MoodleShareInvite, error) {
	if _, err := s.UserMoodleByID(ownerID, moodleID); err != nil {
		return nil, nil, err
	}
	shareRows, err := s.db.Query(`
		SELECT ms.id, ms.moodle_id, ms.user_id, u.email, ms.alias, ms.auto_mark, ms.created_at
		FROM moodle_shares ms
		JOIN users u ON u.id = ms.user_id
		WHERE ms.moodle_id = ?
		ORDER BY ms.created_at ASC, ms.id ASC`, moodleID)
	if err != nil {
		return nil, nil, err
	}
	defer shareRows.Close()
	shares := make([]MoodleShare, 0)
	for shareRows.Next() {
		var sh MoodleShare
		var autoMark int
		var ts int64
		if err := shareRows.Scan(&sh.ID, &sh.MoodleID, &sh.UserID, &sh.UserEmail, &sh.Alias, &autoMark, &ts); err != nil {
			return nil, nil, err
		}
		sh.AutoMark = autoMark != 0
		sh.CreatedAt = time.Unix(ts, 0).UTC().Format(time.RFC3339)
		shares = append(shares, sh)
	}
	if err := shareRows.Err(); err != nil {
		return nil, nil, err
	}

	now := time.Now().Unix()
	invRows, err := s.db.Query(`
		SELECT id, moodle_id, created_by_user_id, created_at, expires_at
		FROM moodle_share_invites
		WHERE moodle_id = ? AND redeemed_at = 0 AND revoked_at = 0 AND expires_at > ?
		ORDER BY created_at DESC, id DESC`, moodleID, now)
	if err != nil {
		return nil, nil, err
	}
	defer invRows.Close()
	invites := make([]MoodleShareInvite, 0)
	for invRows.Next() {
		var inv MoodleShareInvite
		var createdTS, expTS int64
		if err := invRows.Scan(&inv.ID, &inv.MoodleID, &inv.CreatedByUserID, &createdTS, &expTS); err != nil {
			return nil, nil, err
		}
		inv.CreatedAt = time.Unix(createdTS, 0).UTC().Format(time.RFC3339)
		inv.ExpiresAt = time.Unix(expTS, 0).UTC().Format(time.RFC3339)
		invites = append(invites, inv)
	}
	return shares, invites, invRows.Err()
}

func (s *Store) RevokeShareInvite(ownerID, moodleID, inviteID int64) error {
	if _, err := s.UserMoodleByID(ownerID, moodleID); err != nil {
		return err
	}
	res, err := s.db.Exec(`
		UPDATE moodle_share_invites
		SET revoked_at = ?
		WHERE id = ? AND moodle_id = ? AND revoked_at = 0 AND redeemed_at = 0`,
		time.Now().Unix(), inviteID, moodleID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RevokeMoodleShare(ownerID, moodleID, recipientUserID int64) error {
	if _, err := s.UserMoodleByID(ownerID, moodleID); err != nil {
		return err
	}
	res, err := s.db.Exec(`
		DELETE FROM moodle_shares
		WHERE moodle_id = ? AND user_id = ?`,
		moodleID, recipientUserID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) LeaveMoodleShare(recipientUserID, moodleID int64) error {
	res, err := s.db.Exec(`
		DELETE FROM moodle_shares
		WHERE moodle_id = ? AND user_id = ?`,
		moodleID, recipientUserID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RedeemShareInvite atomically redeems a single-use invite token for recipientUserID
// and links them to the shared Moodle connection.
func (s *Store) RedeemShareInvite(recipientUserID int64, tokenHash, alias string) (*AccessibleMoodle, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var invID, moodleID, ownerID, expiresAt, redeemedAt, revokedAt int64
	err = tx.QueryRow(`
		SELECT i.id, i.moodle_id, um.user_id, i.expires_at, i.redeemed_at, i.revoked_at
		FROM moodle_share_invites i
		JOIN user_moodles um ON um.id = i.moodle_id
		WHERE i.token_hash = ?`, tokenHash).
		Scan(&invID, &moodleID, &ownerID, &expiresAt, &redeemedAt, &revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteInvalid
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if revokedAt > 0 || now >= expiresAt {
		return nil, ErrInviteInvalid
	}
	if redeemedAt > 0 {
		return nil, ErrInviteAlreadyRedeemed
	}
	if ownerID == recipientUserID {
		return nil, ErrSelfShare
	}

	var existing int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM moodle_shares WHERE moodle_id = ? AND user_id = ?`,
		moodleID, recipientUserID).Scan(&existing); err != nil {
		return nil, err
	}
	if existing > 0 {
		return nil, ErrAlreadyShared
	}

	res, err := tx.Exec(`
		UPDATE moodle_share_invites
		SET redeemed_by_user_id = ?, redeemed_at = ?
		WHERE id = ? AND redeemed_at = 0 AND revoked_at = 0 AND expires_at > ?`,
		recipientUserID, now, invID, now)
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return nil, ErrInviteAlreadyRedeemed
	}

	if _, err := tx.Exec(`
		INSERT INTO moodle_shares(moodle_id, user_id, alias, auto_mark, created_at)
		VALUES(?,?,?,1,?)`,
		moodleID, recipientUserID, strings.TrimSpace(alias), now); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return nil, ErrAlreadyShared
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.AccessibleMoodleByID(recipientUserID, moodleID)
}

// PruneExpiredShareInvites removes expired or long-revoked share invite rows.
func (s *Store) PruneExpiredShareInvites() (int64, error) {
	cutoff := time.Now().Add(-7 * 24 * time.Hour).Unix()
	res, err := s.db.Exec(`
		DELETE FROM moodle_share_invites
		WHERE (expires_at <= ? AND redeemed_at = 0) OR (revoked_at > 0 AND revoked_at <= ?)`,
		time.Now().Unix(), cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- attendance mark history ---

func (s *Store) InsertAttendanceMark(m *AttendanceMark) (*AttendanceMark, error) {
	now := time.Now().UTC()
	trigID := m.TriggeredByUserID
	if trigID <= 0 {
		trigID = m.UserID
	}
	res, err := s.db.Exec(`
		INSERT INTO attendance_marks(user_id, triggered_by_user_id, moodle_id, moodle_name, link, status, code, method, detail, duration_ms, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		m.UserID, trigID, m.MoodleID, m.MoodleName, m.Link, m.Status, m.Code, m.Method, m.Detail, m.DurationMS, now.Unix())
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	cp := *m
	cp.ID = id
	cp.TriggeredByUserID = trigID
	cp.CreatedAt = now.Format(time.RFC3339)
	return &cp, nil
}

// ListAttendanceMarks returns recent attendance history visible to userID:
// - All marks on Moodles currently owned by userID
// - All marks on Moodles currently shared with userID (with recipient alias applied)
// - Historical marks for deleted Moodles that belonged to userID
// - Unmatched-link marks (moodle_id = 0) triggered by userID
func (s *Store) ListAttendanceMarks(userID int64, limit int) ([]AttendanceMark, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`
		SELECT
			a.id, a.user_id, a.moodle_id,
			COALESCE(NULLIF(ms.alias, ''), NULLIF(um.name, ''), a.moodle_name) AS display_name,
			a.link, a.status, a.code, a.method, a.detail, a.duration_ms, a.created_at,
			CASE WHEN a.triggered_by_user_id > 0 THEN a.triggered_by_user_id ELSE a.user_id END AS trig_uid,
			COALESCE(tu.email, '') AS trig_email
		FROM attendance_marks a
		LEFT JOIN user_moodles um ON um.id = a.moodle_id
		LEFT JOIN moodle_shares ms ON ms.moodle_id = a.moodle_id AND ms.user_id = ?
		LEFT JOIN users tu ON tu.id = (CASE WHEN a.triggered_by_user_id > 0 THEN a.triggered_by_user_id ELSE a.user_id END)
		WHERE
			(a.moodle_id > 0 AND (um.user_id = ? OR ms.user_id IS NOT NULL))
			OR (a.moodle_id > 0 AND um.id IS NULL AND a.user_id = ?)
			OR (a.moodle_id = 0 AND (CASE WHEN a.triggered_by_user_id > 0 THEN a.triggered_by_user_id ELSE a.user_id END) = ?)
		ORDER BY a.created_at DESC, a.id DESC
		LIMIT ?`, userID, userID, userID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AttendanceMark, 0)
	for rows.Next() {
		var m AttendanceMark
		var ts int64
		if err := rows.Scan(
			&m.ID, &m.UserID, &m.MoodleID, &m.MoodleName, &m.Link,
			&m.Status, &m.Code, &m.Method, &m.Detail, &m.DurationMS, &ts,
			&m.TriggeredByUserID, &m.TriggeredByEmail,
		); err != nil {
			return nil, err
		}
		m.TriggeredBySelf = m.TriggeredByUserID == userID
		m.CreatedAt = time.Unix(ts, 0).UTC().Format(time.RFC3339)
		out = append(out, m)
	}
	return out, rows.Err()
}
