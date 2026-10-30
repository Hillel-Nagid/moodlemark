// Package store persists users, API tokens, Moodle instances and the
// many-to-many Moodle credentials in SQLite.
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

type Moodle struct {
	ID   int64  `json:"id"`
	URL  string `json:"url"`
	Name string `json:"name"`
}

type Credential struct {
	ID          int64
	MoodleID    int64
	UserID      int64
	MoodleEmail string
	PasswordEnc []byte
	CreatedAt   int64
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
		return nil, fmt.Errorf("sqlite ping: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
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
CREATE TABLE IF NOT EXISTS moodles (
	id         INTEGER PRIMARY KEY,
	url        TEXT NOT NULL UNIQUE,
	name       TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS moodle_credentials (
	id                   INTEGER PRIMARY KEY,
	moodle_id            INTEGER NOT NULL REFERENCES moodles(id) ON DELETE CASCADE,
	user_id              INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	moodle_email         TEXT NOT NULL,
	moodle_password_enc  BLOB NOT NULL,
	created_at           INTEGER NOT NULL,
	UNIQUE(moodle_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_tokens_user ON auth_tokens(user_id);
`
	_, err := s.db.Exec(schema)
	return err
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

// --- moodles ---

// NormalizeURL canonicalizes a Moodle base URL so link matching is reliable.
func NormalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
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

func (s *Store) UpsertMoodle(rawURL, name string) (*Moodle, error) {
	norm, err := NormalizeURL(rawURL)
	if err != nil {
		return nil, err
	}
	_, err = s.db.Exec(
		`INSERT INTO moodles(url, name, created_at) VALUES(?,?,?)
		 ON CONFLICT(url) DO UPDATE SET name=excluded.name`,
		norm, name, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	return s.MoodleByURL(norm)
}

func (s *Store) MoodleByURL(norm string) (*Moodle, error) {
	m := &Moodle{}
	err := s.db.QueryRow(`SELECT id, url, name FROM moodles WHERE url = ?`, norm).
		Scan(&m.ID, &m.URL, &m.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) MoodleByID(id int64) (*Moodle, error) {
	m := &Moodle{}
	err := s.db.QueryRow(`SELECT id, url, name FROM moodles WHERE id = ?`, id).
		Scan(&m.ID, &m.URL, &m.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) ListMoodles() ([]Moodle, error) {
	rows, err := s.db.Query(`SELECT id, url, name FROM moodles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Moodle
	for rows.Next() {
		var m Moodle
		if err := rows.Scan(&m.ID, &m.URL, &m.Name); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MatchMoodle returns the stored Moodle instance whose base URL is a prefix
// of link. Longer (more specific) base URLs win.
func (s *Store) MatchMoodle(link string) (*Moodle, error) {
	lower := strings.ToLower(strings.TrimSpace(link))
	ms, err := s.ListMoodles()
	if err != nil {
		return nil, err
	}
	var best *Moodle
	bestLen := -1
	for i := range ms {
		base := strings.ToLower(ms[i].URL)
		if lower == base || strings.HasPrefix(lower, base+"/") {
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

// --- credentials (many-to-many between users and moodles) ---

func (s *Store) UpsertCredential(moodleID, userID int64, moodleEmail string, pwEnc []byte) error {
	_, err := s.db.Exec(`
		INSERT INTO moodle_credentials(moodle_id, user_id, moodle_email, moodle_password_enc, created_at)
		VALUES(?,?,?,?,?)
		ON CONFLICT(moodle_id, user_id) DO UPDATE
			SET moodle_email = excluded.moodle_email,
			    moodle_password_enc = excluded.moodle_password_enc`,
		moodleID, userID, moodleEmail, pwEnc, time.Now().Unix())
	return err
}

func (s *Store) CredentialFor(moodleID, userID int64) (*Credential, error) {
	c := &Credential{}
	err := s.db.QueryRow(`
		SELECT id, moodle_id, user_id, moodle_email, moodle_password_enc, created_at
		FROM moodle_credentials WHERE moodle_id = ? AND user_id = ?`,
		moodleID, userID).
		Scan(&c.ID, &c.MoodleID, &c.UserID, &c.MoodleEmail, &c.PasswordEnc, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}
