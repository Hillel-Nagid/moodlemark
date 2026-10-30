// Package e2e runs the full flow against a real local Moodle 4.5 instance
// (see dev/moodle/setup.sh) with 15-second-TTL attendance links.
//
// Skipped unless E2E=1 is set; dev/run-e2e.sh wires everything up.
package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	moodleBase = "http://localhost:9622"
	serverAddr = "127.0.0.1:9631"
	cliDir     = "/var/www/moodle/local/quickatt/cli"
	apiURL     = "http://" + serverAddr
	apiPass    = "Passw0rd!"
)

var (
	serverBin string
	apiClient = &http.Client{Timeout: 90 * time.Second}
)

type stepEvent struct {
	Event      string `json:"event"`
	Phase      string `json:"phase"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	LatencyMS  int64  `json:"latency_ms"`
	HTTPStatus int    `json:"http_status"`
}

type markResult struct {
	Status  string `json:"status"`
	Marked  bool   `json:"marked"`
	Method  string `json:"method"`
	Detail  string `json:"detail"`
	TotalMS int64  `json:"total_ms"`
}

func TestMain(m *testing.M) {
	if os.Getenv("E2E") != "1" {
		fmt.Println("skipping e2e: set E2E=1 (or run dev/run-e2e.sh)")
		os.Exit(0)
	}
	if !moodleUp() {
		fmt.Printf("skipping e2e: local moodle not reachable at %s (run dev/moodle/setup.sh)\n", moodleBase)
		os.Exit(0)
	}

	tmp, err := os.MkdirTemp("", "moodlemark-e2e-")
	if err != nil {
		fmt.Println("tmpdir:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmp)

	repoRoot, _ := filepath.Abs(filepath.Join("..", ".."))
	serverBin = filepath.Join(tmp, "moodlemark")
	build := exec.Command("go", "build", "-C", repoRoot, "-o", serverBin, "./cmd/moodlemark")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Printf("build server: %v\n%s\n", err, out)
		os.Exit(1)
	}

	cmd := exec.Command(serverBin,
		"-addr", serverAddr,
		"-db", filepath.Join(tmp, "e2e.db"),
		"-key-file", filepath.Join(tmp, "e2e.key"))
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Println("start server:", err)
		os.Exit(1)
	}

	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get(apiURL + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			fmt.Println("api server did not come up")
			os.Exit(1)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Ensure test students exist (idempotent).
	for _, e := range []string{"student1@example.com", "student2@example.com"} {
		if out, err := moodleCLI("create_user.php", "--email="+e, "--password=Passw0rd!"); err != nil {
			fmt.Printf("create_user %s: %v\n%s\n", e, err, out)
			os.Exit(1)
		}
	}

	code := m.Run()
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	os.RemoveAll(tmp)
	os.Exit(code)
}

func moodleUp() bool {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(moodleBase + "/login/index.php")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func moodleCLI(script string, args ...string) (string, error) {
	cmdArgs := append([]string{"-n", "-u", "www-data", "php", filepath.Join(cliDir, script)}, args...)
	out, err := exec.Command("sudo", cmdArgs...).CombinedOutput()
	return string(out), err
}

// --- API helpers ---

func apiCall(t *testing.T, method, path string, token string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, apiURL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func mustJSON(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("bad json %q: %v", string(b), err)
	}
	return m
}

func registerAndLogin(t *testing.T, email string) string {
	t.Helper()
	code, out := apiCall(t, "POST", "/api/auth/register", "", map[string]string{"email": email, "password": apiPass})
	if code != http.StatusCreated && code != http.StatusConflict {
		t.Fatalf("register %s: %d %s", email, code, out)
	}
	code, out = apiCall(t, "POST", "/api/auth/login", "", map[string]string{"email": email, "password": apiPass})
	if code != http.StatusOK {
		t.Fatalf("login %s: %d %s", email, code, out)
	}
	m := mustJSON(t, out)
	tok, _ := m["token"].(string)
	if tok == "" {
		t.Fatal("no token in login response")
	}
	return tok
}

func ensureMoodle(t *testing.T, token string) int64 {
	t.Helper()
	code, out := apiCall(t, "POST", "/api/moodles", token, map[string]string{"url": moodleBase, "name": "Local Moodle"})
	if code != http.StatusCreated {
		t.Fatalf("add moodle: %d %s", code, out)
	}
	id := mustJSON(t, out)["id"].(float64)
	return int64(id)
}

func putCredential(t *testing.T, token string, moodleID int64, moodleEmail, moodlePass string) {
	t.Helper()
	code, out := apiCall(t, "POST", fmt.Sprintf("/api/moodles/%d/credentials", moodleID), token,
		map[string]string{"moodle_email": moodleEmail, "moodle_password": moodlePass})
	if code != http.StatusOK {
		t.Fatalf("put credential: %d %s", code, out)
	}
}

func warm(t *testing.T, token string) map[string]any {
	t.Helper()
	code, out := apiCall(t, "POST", "/api/warm", token, map[string]string{"moodle_url": moodleBase})
	if code != http.StatusOK {
		t.Fatalf("warm: %d %s", code, out)
	}
	return mustJSON(t, out)
}

// mark posts the link and consumes the SSE stream until the result event.
func mark(t *testing.T, token, link string) ([]stepEvent, markResult) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"link": link})
	req, err := http.NewRequest("POST", apiURL+"/api/attendance/mark", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := apiClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected SSE stream, got %s", ct)
	}

	var steps []stepEvent
	var result markResult
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	cur := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			cur = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data := strings.TrimPrefix(line, "data:")
			switch cur {
			case "step":
				var e stepEvent
				if err := json.Unmarshal([]byte(data), &e); err == nil {
					steps = append(steps, e)
				}
			case "result":
				if err := json.Unmarshal([]byte(data), &result); err != nil {
					t.Fatalf("bad result event: %v", err)
				}
				return steps, result
			}
		}
	}
	t.Fatalf("stream ended without a result event (steps so far: %+v)", steps)
	return nil, result
}

func hasStep(steps []stepEvent, phase, status string) bool {
	for _, s := range steps {
		if s.Phase == phase && s.Status == status {
			return true
		}
	}
	return false
}

func hasStepMsg(steps []stepEvent, substr string) bool {
	for _, s := range steps {
		if strings.Contains(strings.ToLower(s.Message), strings.ToLower(substr)) {
			return true
		}
	}
	return false
}

// --- Moodle helpers ---

// createSession creates a short-TTL attendance link in the real Moodle DB.
func createSession(t *testing.T, ttl int, mode string) (link string, token string) {
	t.Helper()
	out, err := moodleCLI("create_session.php", "--ttl="+fmt.Sprint(ttl), "--mode="+mode)
	if err != nil {
		t.Fatalf("create_session: %v\n%s", err, out)
	}
	link = strings.TrimSpace(out)
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("bad link %q: %v", link, err)
	}
	return link, u.Query().Get("token")
}

func markLines(t *testing.T, token string) []string {
	t.Helper()
	out, err := moodleCLI("check_marks.php", "--token="+token)
	if err != nil {
		t.Fatalf("check_marks: %v\n%s", err, out)
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "MARK ") || strings.HasPrefix(l, "COUNT ") {
			lines = append(lines, l)
		}
	}
	return lines
}

func markExists(t *testing.T, token, email, status string) bool {
	t.Helper()
	for _, l := range markLines(t, token) {
		if strings.HasPrefix(l, "MARK ") {
			f := strings.Fields(l)
			if len(f) == 4 && f[1] == email && f[2] == status {
				return true
			}
		}
	}
	return false
}

func noMarks(t *testing.T, token string) bool {
	t.Helper()
	for _, l := range markLines(t, token) {
		if strings.HasPrefix(l, "COUNT 0") {
			return true
		}
	}
	return false
}

// --- tests ---

func TestE2E_MarkAutoWithWarmSessionUnderTTL(t *testing.T) {
	tok := registerAndLogin(t, "warm-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")

	w := warm(t, tok)
	if w["state"] == "" {
		t.Fatalf("bad warm response: %v", w)
	}

	created := time.Now()
	link, token := createSession(t, 15, "auto")
	steps, res := mark(t, tok, link)

	if res.Status != "confirmed" || !res.Marked || res.Method != "auto" {
		t.Fatalf("want confirmed/auto, got %+v; steps %+v", res, steps)
	}
	if elapsed := time.Since(created); elapsed > 15*time.Second {
		t.Fatalf("confirmed but link TTL (15s) was exceeded: %s", elapsed)
	}
	if res.TotalMS > 10000 {
		t.Errorf("mark latency %dms is too slow for a warm session", res.TotalMS)
	}
	if !markExists(t, token, "student1@example.com", "present") {
		t.Fatalf("ground truth: student1 is NOT marked in the moodle DB; marks: %v", markLines(t, token))
	}
	// The warm session must have been reused, not re-logged-in.
	if !hasStep(steps, "session", "warm") {
		t.Errorf("expected warm session reuse, got %+v", steps)
	}
}

func TestE2E_MarkAutoColdLoginUnderTTL(t *testing.T) {
	tok := registerAndLogin(t, "cold-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	// student2 is never warmed: the mark must include a fresh login and
	// still confirm well inside the 15s TTL.
	putCredential(t, tok, moodleID, "student2@example.com", "Passw0rd!")

	created := time.Now()
	link, token := createSession(t, 15, "auto")
	steps, res := mark(t, tok, link)

	if res.Status != "confirmed" || res.Method != "auto" {
		t.Fatalf("want confirmed/auto, got %+v; steps %+v", res, steps)
	}
	if elapsed := time.Since(created); elapsed > 15*time.Second {
		t.Fatalf("confirmed but link TTL (15s) was exceeded: %s", elapsed)
	}
	if !hasStep(steps, "session", "logged_in") {
		t.Errorf("expected fresh login step, got %+v", steps)
	}
	if !markExists(t, token, "student2@example.com", "present") {
		t.Fatalf("ground truth: student2 not marked; marks: %v", markLines(t, token))
	}
}

func TestE2E_MarkManualFallback(t *testing.T) {
	tok := registerAndLogin(t, "manual-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")
	warm(t, tok)

	link, token := createSession(t, 15, "manual")
	steps, res := mark(t, tok, link)

	if res.Status != "confirmed" || res.Method != "manual" {
		t.Fatalf("want confirmed/manual, got %+v; steps %+v", res, steps)
	}
	if !hasStep(steps, "verify", "warn") || !hasStepMsg(steps, "did NOT mark attendance") {
		t.Errorf("sender must be alerted that opening alone was not enough, steps: %+v", steps)
	}
	if !hasStep(steps, "manual_submit", "ok") {
		t.Errorf("expected manual submit step, got %+v", steps)
	}
	if !markExists(t, token, "student1@example.com", "present") {
		t.Fatalf("ground truth: student1 not marked present; marks: %v", markLines(t, token))
	}
}

func TestE2E_MarkTimedOutWindowStops(t *testing.T) {
	tok := registerAndLogin(t, "timeout-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")
	warm(t, tok)

	_, token := createSession(t, 2, "auto")
	time.Sleep(3 * time.Second) // let the window expire

	link := moodleBase + "/local/quickatt/mark.php?token=" + token
	steps, res := mark(t, tok, link)

	if res.Status != "timeout" || res.Marked {
		t.Fatalf("want timeout, got %+v; steps %+v", res, steps)
	}
	if !hasStepMsg(steps, "timed out") {
		t.Errorf("sender must be told about the timeout, steps: %+v", steps)
	}
	// It must stop immediately: no manual fallback attempts after timeout.
	for _, s := range steps {
		if s.Phase == "manual_submit" {
			t.Errorf("must not attempt manual submit after timeout: %+v", steps)
		}
	}
	if !noMarks(t, token) {
		t.Errorf("no marks should exist for an expired window, got %v", markLines(t, token))
	}
}

func TestE2E_AlreadyMarkedIsStillConfirmed(t *testing.T) {
	tok := registerAndLogin(t, "idem-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")
	warm(t, tok)

	link, token := createSession(t, 15, "auto")
	steps1, res1 := mark(t, tok, link)
	if res1.Status != "confirmed" {
		t.Fatalf("first mark failed: %+v steps %+v", res1, steps1)
	}
	steps2, res2 := mark(t, tok, link)
	if res2.Status != "confirmed" {
		t.Fatalf("second mark of the same link must confirm (already recorded), got %+v steps %+v", res2, steps2)
	}
	if !noMarksDuplicate(t, token) {
		t.Errorf("duplicate marks should not exist: %v", markLines(t, token))
	}
}

func noMarksDuplicate(t *testing.T, token string) bool {
	t.Helper()
	count := 0
	for _, l := range markLines(t, token) {
		if strings.HasPrefix(l, "MARK student1@example.com") {
			count++
		}
	}
	return count == 1
}

func TestE2E_InvalidTokenIsFailure(t *testing.T) {
	tok := registerAndLogin(t, "invalid-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")
	warm(t, tok)

	link := moodleBase + "/local/quickatt/mark.php?token=zzznotarealtoken"
	steps, res := mark(t, tok, link)
	if res.Status != "failed" {
		t.Fatalf("want failed for invalid token, got %+v; steps %+v", res, steps)
	}
}

func TestE2E_BadCredentialFailsClearly(t *testing.T) {
	tok := registerAndLogin(t, "badcred-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "WrongPass1!")

	link, _ := createSession(t, 15, "auto")
	steps, res := mark(t, tok, link)
	if res.Status != "failed" {
		t.Fatalf("want failed, got %+v", res)
	}
	if !hasStepMsg(steps, "rejected the stored credentials") {
		t.Errorf("expected clear credential rejection, steps: %+v", steps)
	}
}

func TestE2E_ConcurrentMarksWithSharedWarmSession(t *testing.T) {
	tok := registerAndLogin(t, "par-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")
	warm(t, tok)

	const n = 4
	links := make([]string, n)
	tokens := make([]string, n)
	for i := 0; i < n; i++ {
		links[i], tokens[i] = createSession(t, 15, "auto")
	}

	results := make([]markResult, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = mark(t, tok, links[i])
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		if results[i].Status != "confirmed" {
			t.Errorf("parallel mark %d failed: %+v", i, results[i])
			continue
		}
		if !markExists(t, tokens[i], "student1@example.com", "present") {
			t.Errorf("parallel mark %d: ground truth missing, marks: %v", i, markLines(t, tokens[i]))
		}
	}
}

func TestE2E_WarmRouteIsIdempotentAndFast(t *testing.T) {
	tok := registerAndLogin(t, "warm2-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")

	first := warm(t, tok)
	start := time.Now()
	second := warm(t, tok)
	dur := time.Since(start)
	if second["state"] != "warm" {
		t.Fatalf("second warm should reuse the session: first=%v second=%v", first, second)
	}
	if dur > 2*time.Second {
		t.Errorf("second warm took %s; session freshness check should be near-instant", dur)
	}
}

// TestE2E_WarmDefaultPicksSingleMoodle: omitting moodle_url warms the only
// registered Moodle.
func TestE2E_WarmDefaultPicksSingleMoodle(t *testing.T) {
	tok := registerAndLogin(t, "warmall-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")

	code, out := apiCall(t, "POST", "/api/warm", tok, map[string]string{})
	if code != http.StatusOK {
		t.Fatalf("warm-default: %d %s", code, out)
	}
	m := mustJSON(t, out)
	warmed, ok := m["warmed"].([]any)
	if !ok || len(warmed) != 1 {
		t.Fatalf("expected one warmed moodle, got %v", m)
	}
	o := warmed[0].(map[string]any)
	if o["state"] == nil || o["error"] != nil {
		t.Fatalf("expected a successful warm outcome, got %v", o)
	}
	if o["moodle_url"] != moodleBase {
		t.Fatalf("expected %s, got %v", moodleBase, o["moodle_url"])
	}
}

// TestE2E_WarmDefaultRequiresChoice: with several registered Moodles the
// server answers 409 with the list so the client can let the user pick.
func TestE2E_WarmDefaultRequiresChoice(t *testing.T) {
	tok := registerAndLogin(t, "choicy-owner@example.com")
	moodleID := ensureMoodle(t, tok)
	putCredential(t, tok, moodleID, "student1@example.com", "Passw0rd!")

	code, out := apiCall(t, "POST", "/api/moodles", tok,
		map[string]string{"url": "http://localhost:9399", "name": "Second Uni"})
	if code != http.StatusCreated {
		t.Fatalf("add second moodle: %d %s", code, out)
	}
	secondID := int64(mustJSON(t, out)["id"].(float64))
	putCredential(t, tok, secondID, "student1@example.com", "Passw0rd!")

	code, out = apiCall(t, "POST", "/api/warm", tok, map[string]string{})
	if code != http.StatusConflict {
		t.Fatalf("want 409 choice-required, got %d %s", code, out)
	}
	m := mustJSON(t, out)
	moodles, _ := m["moodles"].([]any)
	if len(moodles) != 2 {
		t.Fatalf("want both moodles in the choice list, got %v", m)
	}
}
