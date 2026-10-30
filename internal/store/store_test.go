package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) (*Store, []byte) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := LoadOrCreateKey(filepath.Join(t.TempDir(), "test.key"))
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	return st, key
}

func TestUserRoundtrip(t *testing.T) {
	st, _ := openTest(t)
	id, err := st.CreateUser("a@b.co", "hash")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := st.CreateUser("a@b.co", "hash2"); err != ErrEmailTaken {
		t.Fatalf("want ErrEmailTaken, got %v", err)
	}
	u, err := st.UserByEmail("a@b.co")
	if err != nil || u.ID != id {
		t.Fatalf("by email: %v %v", err, u)
	}
}

func TestTokenAuth(t *testing.T) {
	st, _ := openTest(t)
	id, _ := st.CreateUser("a@b.co", "hash")
	hash := "tokenhash1"
	if err := st.CreateToken(id, hash, time.Minute); err != nil {
		t.Fatalf("create token: %v", err)
	}
	if u, err := st.UserByToken(hash); err != nil || u.ID != id {
		t.Fatalf("want user %d, got %v err %v", id, u, err)
	}
	if err := st.CreateToken(id, "expired", -time.Minute); err != nil {
		t.Fatalf("create expired token: %v", err)
	}
	if _, err := st.UserByToken("expired"); err != ErrNotFound {
		t.Fatalf("expired token must not authenticate, got %v", err)
	}
}

func TestMoodleMatch(t *testing.T) {
	st, _ := openTest(t)
	m1, err := st.UpsertMoodle("http://Moodle.Example.com/", "One")
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if m1.URL != "http://moodle.example.com" {
		t.Fatalf("url not normalized: %s", m1.URL)
	}
	m2, _ := st.UpsertMoodle("http://moodle.example.com/deep/", "Two")
	if m2.URL != "http://moodle.example.com/deep" {
		t.Fatalf("url not normalized: %s", m2.URL)
	}

	got, err := st.MatchMoodle("http://moodle.example.com/deep/local/quickatt/mark.php?token=x")
	if err != nil || got.ID != m2.ID {
		t.Fatalf("want deep match, got %+v err %v", got, err)
	}
	got, err = st.MatchMoodle("http://moodle.example.com/course/view.php?id=1")
	if err != nil || got.ID != m1.ID {
		t.Fatalf("want base match, got %+v err %v", got, err)
	}
	if _, err := st.MatchMoodle("http://other.example.com/x"); err != ErrNotFound {
		t.Fatalf("want not found, got %v", err)
	}
	// prefix must not match across a path boundary: /deeper/x is not part of
	// the "deep" moodle, but it still belongs to the root moodle host.
	got, err = st.MatchMoodle("http://moodle.example.com/deeper/x")
	if err != nil || got.ID != m1.ID {
		t.Fatalf("want root moodle match, got %+v err %v", got, err)
	}
}

func TestCredentialRoundtrip(t *testing.T) {
	st, key := openTest(t)
	uid, _ := st.CreateUser("a@b.co", "hash")
	m, _ := st.UpsertMoodle("http://moodle.example.com", "One")
	enc, err := Encrypt(key, []byte("s3cret"))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if err := st.UpsertCredential(m.ID, uid, "student@moodle.example.com", enc); err != nil {
		t.Fatalf("upsert cred: %v", err)
	}
	c, err := st.CredentialFor(m.ID, uid)
	if err != nil || c.MoodleEmail != "student@moodle.example.com" {
		t.Fatalf("get cred: %+v %v", c, err)
	}
	dec, err := Decrypt(key, c.PasswordEnc)
	if err != nil || string(dec) != "s3cret" {
		t.Fatalf("decrypt: %s %v", dec, err)
	}
	// update path
	enc2, _ := Encrypt(key, []byte("newpass"))
	_ = st.UpsertCredential(m.ID, uid, "student@moodle.example.com", enc2)
	c2, _ := st.CredentialFor(m.ID, uid)
	dec2, _ := Decrypt(key, c2.PasswordEnc)
	if string(dec2) != "newpass" {
		t.Fatalf("update failed: %s", dec2)
	}
	if _, err := st.CredentialFor(m.ID, uid+999); err != ErrNotFound {
		t.Fatalf("want not found, got %v", err)
	}
}
