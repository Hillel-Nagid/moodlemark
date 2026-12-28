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

func TestTokenAuthAndPrune(t *testing.T) {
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
	pruned, err := st.PruneExpiredTokens()
	if err != nil || pruned != 1 {
		t.Fatalf("want 1 pruned token, got %d err %v", pruned, err)
	}
	if u, err := st.UserByToken(hash); err != nil || u.ID != id {
		t.Fatalf("valid token should survive prune: %v %v", u, err)
	}
}

func TestUserMoodlesIsolationAndMatch(t *testing.T) {
	st, key := openTest(t)
	u1, _ := st.CreateUser("u1@example.com", "h1")
	u2, _ := st.CreateUser("u2@example.com", "h2")
	enc1, _ := Encrypt(key, []byte("secret1"))
	enc2, _ := Encrypt(key, []byte("secret2"))

	m1, created, err := st.UpsertUserMoodle(u1, "https://Moodle.Example.com/", "", "s1@uni.edu", enc1)
	if err != nil || !created {
		t.Fatalf("upsert m1: %v created=%v", err, created)
	}
	if m1.URL != "https://moodle.example.com" || m1.Name != "moodle.example.com" {
		t.Fatalf("unexpected normalization: %+v", m1)
	}

	// Same URL for u2 must be completely isolated with its own name.
	m2, created, err := st.UpsertUserMoodle(u2, "https://moodle.example.com", "My Uni", "s2@uni.edu", enc2)
	if err != nil || !created || m2.ID == m1.ID {
		t.Fatalf("u2 moodle should be distinct: %+v created=%v err=%v", m2, created, err)
	}

	// u1 cannot see or delete u2's Moodle.
	if _, err := st.UserMoodleByID(u1, m2.ID); err != ErrNotFound {
		t.Fatalf("want ErrNotFound across users, got %v", err)
	}
	if err := st.DeleteUserMoodle(u1, m2.ID); err != ErrNotFound {
		t.Fatalf("want ErrNotFound deleting another user's moodle, got %v", err)
	}

	// Longest prefix match for u1.
	mDeep, _, err := st.UpsertUserMoodle(u1, "https://moodle.example.com/deep/", "Deep", "s1@uni.edu", enc1)
	if err != nil {
		t.Fatalf("upsert deep: %v", err)
	}
	got, err := st.MatchUserMoodle(u1, "https://moodle.example.com/deep/mod/attendance/view.php?id=1")
	if err != nil || got.ID != mDeep.ID {
		t.Fatalf("want deep match, got %+v err %v", got, err)
	}
	got, err = st.MatchUserMoodle(u1, "https://moodle.example.com/deeper/x")
	if err != nil || got.ID != m1.ID {
		t.Fatalf("want root match across path boundary, got %+v err %v", got, err)
	}

	// Password decrypt roundtrip.
	dec, err := Decrypt(key, m1.PasswordEnc)
	if err != nil || string(dec) != "secret1" {
		t.Fatalf("decrypt: %q %v", dec, err)
	}
}

func TestAttendanceMarksHistory(t *testing.T) {
	st, _ := openTest(t)
	u1, _ := st.CreateUser("h1@example.com", "h")
	u2, _ := st.CreateUser("h2@example.com", "h")

	first, err := st.InsertAttendanceMark(&AttendanceMark{
		UserID: u1, MoodleID: 1, MoodleName: "Uni", Link: "https://uni/1",
		Status: "confirmed", Code: "confirmed", Method: "auto", Detail: "ok", DurationMS: 50,
	})
	if err != nil || first.ID == 0 || first.CreatedAt == "" {
		t.Fatalf("insert first: %+v %v", first, err)
	}
	second, err := st.InsertAttendanceMark(&AttendanceMark{
		UserID: u1, MoodleID: 1, MoodleName: "Uni", Link: "https://uni/2",
		Status: "timeout", Code: "window_expired", Detail: "expired", DurationMS: 30,
	})
	if err != nil {
		t.Fatalf("insert second: %v", err)
	}
	_, _ = st.InsertAttendanceMark(&AttendanceMark{
		UserID: u2, MoodleID: 2, MoodleName: "Other", Link: "https://other/1",
		Status: "confirmed", Code: "confirmed", Method: "auto",
	})

	list, err := st.ListAttendanceMarks(u1, 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("want 2 marks for u1, got %+v err %v", list, err)
	}
	if list[0].ID != second.ID || list[1].ID != first.ID {
		t.Fatalf("expected newest-first order, got %+v", list)
	}
}
