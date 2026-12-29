package httpapi_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"moodlemark/internal/att"
)

// newMultiUserMockMoodle supports distinct student logins on the exact same
// Moodle URL so two classmates sharing one university Moodle can be tested.
func newMultiUserMockMoodle(t *testing.T) (*httptest.Server, *sync.Mutex, map[string]int) {
	t.Helper()
	var mu sync.Mutex
	markedBy := map[string]int{} // cookie value -> count

	mux := http.NewServeMux()
	mux.HandleFunc("/login/index.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `<html><body><form method="post" action="/login/index.php">
<input type="hidden" name="logintoken" value="tok1"/>
<input type="text" name="username"/><input type="password" name="password"/>
<button type="submit">Log in</button></form></body></html>`)
			return
		}
		_ = r.ParseForm()
		u := r.FormValue("username")
		p := r.FormValue("password")
		switch {
		case u == "alice-moodle@uni.edu" && p == "AliceSecret1!":
			http.SetCookie(w, &http.Cookie{Name: "MoodleSession", Value: "sid-alice", Path: "/"})
			http.Redirect(w, r, "/my/", http.StatusSeeOther)
		case u == "bob-moodle@uni.edu" && p == "BobSecret1!":
			http.SetCookie(w, &http.Cookie{Name: "MoodleSession", Value: "sid-bob", Path: "/"})
			http.Redirect(w, r, "/my/", http.StatusSeeOther)
		default:
			fmt.Fprint(w, `<html><body><div class="loginerrors">Invalid username or password.</div></body></html>`)
		}
	})
	mux.HandleFunc("/my/", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("MoodleSession")
		if err != nil || (c.Value != "sid-alice" && c.Value != "sid-bob" && c.Value != "sid-alice-browser") {
			http.Redirect(w, r, "/login/index.php", http.StatusSeeOther)
			return
		}
		fmt.Fprint(w, `<html><body>Dashboard</body></html>`)
	})
	mux.HandleFunc("/att/mark", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("MoodleSession")
		if err != nil || (c.Value != "sid-alice" && c.Value != "sid-bob" && c.Value != "sid-alice-browser") {
			http.Redirect(w, r, "/login/index.php", http.StatusSeeOther)
			return
		}
		mu.Lock()
		markedBy[c.Value]++
		mu.Unlock()
		fmt.Fprint(w, `<html><body><p>Your attendance has been recorded successfully.</p></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &mu, markedBy
}

func runSSEMark(t *testing.T, srv *httptest.Server, token, link string, moodleID int64) (att.Result, []att.Result) {
	t.Helper()
	payload := map[string]any{"link": link}
	if moodleID > 0 {
		payload["moodle_id"] = moodleID
	}
	bodyBytes, _ := json.Marshal(payload)
	req, _ := http.NewRequest("POST", srv.URL+"/api/attendance/mark", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected SSE, got %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), string(raw))
	}
	var finalResult att.Result
	var acctResults []att.Result
	sc := bufio.NewScanner(resp.Body)
	curEvent := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			switch curEvent {
			case "account_result":
				var ar att.Result
				if err := json.Unmarshal([]byte(data), &ar); err == nil {
					acctResults = append(acctResults, ar)
				}
			case "result":
				if err := json.Unmarshal([]byte(data), &finalResult); err != nil {
					t.Fatalf("unmarshal result: %v", err)
				}
			}
		}
	}
	return finalResult, acctResults
}

func TestMoodleAccountSharingFullLifecycle(t *testing.T) {
	srv, _ := newTestServer(t, true)
	moodleSrv, markMu, markedBy := newMultiUserMockMoodle(t)

	// Register Alice, Bob, and Charlie.
	register := func(email string) (string, int64) {
		code, reg, _ := doJSON(t, srv, "POST", "/api/auth/register", "", map[string]string{
			"email":    email,
			"password": "Password123!",
		})
		if code != http.StatusCreated {
			t.Fatalf("register %s = %d %+v", email, code, reg)
		}
		u := reg["user"].(map[string]any)
		return reg["token"].(string), int64(u["id"].(float64))
	}
	aliceToken, _ := register("alice@example.com")
	bobToken, bobID := register("bob@example.com")
	charlieToken, _ := register("charlie@example.com")

	// Alice connects her Moodle (password mode).
	code, aliceMoodle, _ := doJSON(t, srv, "POST", "/api/moodles", aliceToken, map[string]any{
		"url":             moodleSrv.URL,
		"name":            "Uni Moodle",
		"moodle_email":    "alice-moodle@uni.edu",
		"moodle_password": "AliceSecret1!",
	})
	if code != http.StatusCreated || aliceMoodle["is_owner"] != true || aliceMoodle["auto_mark"] != true {
		t.Fatalf("alice add moodle = %d %+v", code, aliceMoodle)
	}
	aliceMoodleID := int64(aliceMoodle["id"].(float64))
	aliceMoodleIDStr := strconv.FormatInt(aliceMoodleID, 10)

	// Bob ALSO connects his OWN Moodle at the exact same university URL!
	code, bobMoodle, _ := doJSON(t, srv, "POST", "/api/moodles", bobToken, map[string]any{
		"url":             moodleSrv.URL,
		"name":            "My Uni",
		"moodle_email":    "bob-moodle@uni.edu",
		"moodle_password": "BobSecret1!",
	})
	if code != http.StatusCreated {
		t.Fatalf("bob add moodle = %d %+v", code, bobMoodle)
	}

	// 1. Alice creates a single-use share invite link.
	code, inv, _ := doJSON(t, srv, "POST", "/api/moodles/"+aliceMoodleIDStr+"/shares/invites", aliceToken, nil)
	if code != http.StatusCreated || inv["token"] == "" || inv["share_url"] == "" || inv["deep_link"] == "" {
		t.Fatalf("create invite = %d %+v", code, inv)
	}
	shareToken := inv["token"].(string)

	// Public /share/{token} page renders active invite without leaking Alice's email or password.
	resp, err := http.Get(srv.URL + "/share/" + shareToken)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	pageHTML := string(pageBytes)
	if resp.StatusCode != http.StatusOK || !strings.Contains(pageHTML, "moodlemark://share/"+shareToken) {
		t.Fatalf("share landing page invalid: %d", resp.StatusCode)
	}
	if strings.Contains(pageHTML, "alice@example.com") || strings.Contains(pageHTML, "AliceSecret1!") {
		t.Fatalf("share landing page must not leak owner email or credentials")
	}

	// Alice cannot accept her own invite.
	code, selfErr, _ := doJSON(t, srv, "POST", "/api/shares/accept", aliceToken, map[string]any{
		"token": shareToken,
	})
	if code != http.StatusBadRequest || selfErr["code"] != "self_share" {
		t.Fatalf("expected self_share, got %d %+v", code, selfErr)
	}

	// 2. Bob accepts the invite (passing full share_url and a custom local alias).
	code, accepted, _ := doJSON(t, srv, "POST", "/api/shares/accept", bobToken, map[string]any{
		"token": inv["share_url"].(string),
		"alias": "Alice's Uni",
	})
	if code != http.StatusOK || accepted["is_owner"] != false || accepted["name"] != "Alice's Uni" || accepted["owner_email"] != "alice@example.com" {
		t.Fatalf("bob accept share = %d %+v", code, accepted)
	}

	// Single-use check: Charlie cannot reuse the same invite token.
	code, usedErr, _ := doJSON(t, srv, "POST", "/api/shares/accept", charlieToken, map[string]any{
		"token": shareToken,
	})
	if code != http.StatusConflict || usedErr["code"] != "invite_already_used" {
		t.Fatalf("expected invite_already_used, got %d %+v", code, usedErr)
	}

	// 3. Bob's GET /api/moodles shows BOTH his own Moodle and Alice's shared Moodle on the same URL.
	code, bobMoodlesResp, _ := doJSON(t, srv, "GET", "/api/moodles", bobToken, nil)
	if code != http.StatusOK {
		t.Fatalf("bob list moodles = %d %+v", code, bobMoodlesResp)
	}
	bobMoodles := bobMoodlesResp["moodles"].([]any)
	if len(bobMoodles) != 2 {
		t.Fatalf("expected Bob to see 2 moodles (own + shared), got %d: %+v", len(bobMoodles), bobMoodles)
	}

	// 4. Permission checks: Bob cannot edit Alice's credentials, delete, revoke session, or manage shares.
	code, _, _ = doJSON(t, srv, "PUT", "/api/moodles/"+aliceMoodleIDStr, bobToken, map[string]any{
		"moodle_password": "hacked",
	})
	if code != http.StatusForbidden {
		t.Fatalf("recipient credential edit must be 403, got %d", code)
	}
	code, _, _ = doJSON(t, srv, "DELETE", "/api/moodles/"+aliceMoodleIDStr, bobToken, nil)
	if code != http.StatusForbidden {
		t.Fatalf("recipient delete must be 403, got %d", code)
	}
	code, _, _ = doJSON(t, srv, "DELETE", "/api/moodles/"+aliceMoodleIDStr+"/session", bobToken, nil)
	if code != http.StatusForbidden {
		t.Fatalf("recipient clear session must be 403, got %d", code)
	}
	code, _, _ = doJSON(t, srv, "GET", "/api/moodles/"+aliceMoodleIDStr+"/shares", bobToken, nil)
	if code != http.StatusForbidden {
		t.Fatalf("recipient list shares must be 403, got %d", code)
	}

	// 5. Parallel multi-account marking: Bob scans ONE link -> BOTH Bob's and Alice's Moodles are marked!
	aggRes, acctResults := runSSEMark(t, srv, bobToken, moodleSrv.URL+"/att/mark?token=ok", 0)
	if aggRes.Status != att.StatusConfirmed || len(aggRes.Results) != 2 || len(acctResults) != 2 {
		t.Fatalf("expected 2/2 confirmed multi-mark, got agg=%+v accts=%+v", aggRes, acctResults)
	}
	markMu.Lock()
	aliceHits := markedBy["sid-alice"]
	bobHits := markedBy["sid-bob"]
	markMu.Unlock()
	if aliceHits != 1 || bobHits != 1 {
		t.Fatalf("expected 1 hit each for alice and bob, got alice=%d bob=%d", aliceHits, bobHits)
	}

	// 6. Shared attendance history & attribution:
	// Alice sees Bob's mark on Alice's Moodle with triggered_by_email="bob@example.com", triggered_by_self=false.
	code, aliceHist, _ := doJSON(t, srv, "GET", "/api/attendance/history?limit=10", aliceToken, nil)
	if code != http.StatusOK {
		t.Fatalf("alice history = %d", code)
	}
	aliceMarks := aliceHist["marks"].([]any)
	if len(aliceMarks) != 1 {
		t.Fatalf("expected Alice to see 1 mark (only her Moodle), got %+v", aliceMarks)
	}
	am0 := aliceMarks[0].(map[string]any)
	if am0["triggered_by_email"] != "bob@example.com" || am0["triggered_by_self"] == true {
		t.Fatalf("expected mark attributed to bob@example.com, got %+v", am0)
	}

	// Bob sees BOTH marks (his own + Alice's under his alias "Alice's Uni").
	code, bobHist, _ := doJSON(t, srv, "GET", "/api/attendance/history?limit=10", bobToken, nil)
	if code != http.StatusOK {
		t.Fatalf("bob history = %d", code)
	}
	bobMarks := bobHist["marks"].([]any)
	if len(bobMarks) != 2 {
		t.Fatalf("expected Bob to see 2 marks, got %+v", bobMarks)
	}

	// 7. Cross-device authentication: Bob uploads fresh browser cookies for Alice's password-mode Moodle;
	// Alice's auth_mode remains "password" and stored password stays intact, while live session uses Bob's cookies.
	code, reauthed, _ := doJSON(t, srv, "POST", "/api/moodles/"+aliceMoodleIDStr+"/session", bobToken, map[string]any{
		"cookies": []map[string]any{
			{"origin": moodleSrv.URL, "name": "MoodleSession", "value": "sid-alice-browser"},
		},
	})
	if code != http.StatusOK || reauthed["auth_mode"] != "password" || reauthed["session_state"] != "ready" {
		t.Fatalf("recipient browser re-auth = %d %+v", code, reauthed)
	}
	// Alice marks with her Moodle -> uses the live session Bob just refreshed!
	singleRes, _ := runSSEMark(t, srv, aliceToken, moodleSrv.URL+"/att/mark?token=ok", aliceMoodleID)
	if singleRes.Status != att.StatusConfirmed {
		t.Fatalf("alice mark after bob browser auth = %+v", singleRes)
	}
	markMu.Lock()
	browserHits := markedBy["sid-alice-browser"]
	markMu.Unlock()
	if browserHits != 1 {
		t.Fatalf("expected alice mark to reuse bob's refreshed browser session, got hits=%d", browserHits)
	}

	// 8. Bob toggles auto_mark=false on Alice's Moodle -> marking marks only Bob's Moodle.
	code, bobUpd, _ := doJSON(t, srv, "PUT", "/api/moodles/"+aliceMoodleIDStr, bobToken, map[string]any{
		"alias":     "Alice TAU",
		"auto_mark": false,
	})
	if code != http.StatusOK || bobUpd["name"] != "Alice TAU" || bobUpd["auto_mark"] != false {
		t.Fatalf("bob update preferences = %d %+v", code, bobUpd)
	}
	bobOnlyRes, _ := runSSEMark(t, srv, bobToken, moodleSrv.URL+"/att/mark?token=ok", 0)
	if bobOnlyRes.Status != att.StatusConfirmed || len(bobOnlyRes.Results) != 0 {
		t.Fatalf("expected single-account mark for Bob only when Alice auto_mark=false, got %+v", bobOnlyRes)
	}

	// 9. Multi-recipient (N accounts): Alice creates a 2nd invite and Charlie accepts.
	code, inv2, _ := doJSON(t, srv, "POST", "/api/moodles/"+aliceMoodleIDStr+"/shares/invites", aliceToken, nil)
	if code != http.StatusCreated {
		t.Fatalf("create invite 2 = %d", code)
	}
	code, _, _ = doJSON(t, srv, "POST", "/api/shares/accept", charlieToken, map[string]any{
		"token": inv2["token"].(string),
	})
	if code != http.StatusOK {
		t.Fatalf("charlie accept = %d", code)
	}
	code, sharesList, _ := doJSON(t, srv, "GET", "/api/moodles/"+aliceMoodleIDStr+"/shares", aliceToken, nil)
	if code != http.StatusOK || len(sharesList["shares"].([]any)) != 2 {
		t.Fatalf("expected 2 linked recipients, got %d %+v", code, sharesList)
	}

	// 10. Revoking Bob immediately hides Alice's Moodle AND all of its history from Bob,
	// while Alice retains the full history including Bob's past marks.
	code, _, _ = doJSON(t, srv, "DELETE", "/api/moodles/"+aliceMoodleIDStr+"/shares/"+strconv.FormatInt(bobID, 10), aliceToken, nil)
	if code != http.StatusNoContent {
		t.Fatalf("revoke bob = %d", code)
	}
	_, bobHistAfter, _ := doJSON(t, srv, "GET", "/api/attendance/history?limit=20", bobToken, nil)
	for _, rawM := range bobHistAfter["marks"].([]any) {
		m := rawM.(map[string]any)
		if int64(m["moodle_id"].(float64)) == aliceMoodleID {
			t.Fatalf("revoked recipient Bob must no longer see Alice's Moodle history: %+v", m)
		}
	}
	_, aliceHistAfter, _ := doJSON(t, srv, "GET", "/api/attendance/history?limit=20", aliceToken, nil)
	if len(aliceHistAfter["marks"].([]any)) != 2 {
		t.Fatalf("owner Alice must retain all 2 historical marks on her Moodle, got %+v", aliceHistAfter)
	}

	// 11. Charlie can leave the share cleanly.
	code, _, _ = doJSON(t, srv, "DELETE", "/api/moodles/"+aliceMoodleIDStr+"/leave", charlieToken, nil)
	if code != http.StatusNoContent {
		t.Fatalf("charlie leave = %d", code)
	}
	_, charlieMoodles, _ := doJSON(t, srv, "GET", "/api/moodles", charlieToken, nil)
	if len(charlieMoodles["moodles"].([]any)) != 0 {
		t.Fatalf("expected Charlie to have 0 moodles after leaving, got %+v", charlieMoodles)
	}
}
