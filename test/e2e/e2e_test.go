// Package e2e runs the full v2 flow against a real local Moodle 4.5 instance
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
	Step   string `json:"step"`
	Detail string `json:"detail"`
}

type markResult struct {
	ID         int64  `json:"id"`
	MoodleID   int64  `json:"moodle_id"`
	MoodleName string `json:"moodle_name"`
	Status     string `json:"status"`
	Code       string `json:"code"`
	Method     string `json:"method"`
	Detail     string `json:"detail"`
	DurationMS int64  `json:"duration_ms"`
	CreatedAt  string `json:"created_at"`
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
		"-key-file", filepath.Join(tmp, "e2e.key"),
		"-allow-private-moodles")
	cmd.Env = append(os.Environ(), "DISABLE_RATE_LIMIT=1")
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
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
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

func register(t *testing.T, email string) string {
	t.Helper()
	code, out := apiCall(t, "POST", "/api/auth/register", "", map[string]string{"email": email, "password": apiPass})
	if code != http.StatusCreated {
		t.Fatalf("register %s: %d %s", email, code, out)
	}
	tok, _ := mustJSON(t, out)["token"].(string)
	if tok == "" {
		t.Fatal("no token in register response")
	}
	return tok
}

func connectMoodle(t *testing.T, token, moodleEmail, moodlePass string, skipVerify bool) int64 {
	t.Helper()
	code, out := apiCall(t, "POST", "/api/moodles", token, map[string]any{
		"url":             moodleBase,
		"name":            "Local Moodle",
		"moodle_email":    moodleEmail,
		"moodle_password": moodlePass,
		"skip_verify":     skipVerify,
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("connect moodle: %d %s", code, out)
	}
	return int64(mustJSON(t, out)["id"].(float64))
}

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

func TestE2E_MarkAutoWithWarmSessionUnderTTL(t *testing.T) {
	tok := register(t, "warm-owner@example.com")
	connectMoodle(t, tok, "student1@example.com", "Passw0rd!", false)

	created := time.Now()
	link, token := createSession(t, 15, "auto")
	steps, res := mark(t, tok, link)

	if res.Status != "confirmed" || res.Code != "confirmed" || res.Method != "auto" {
		t.Fatalf("want confirmed/auto, got %+v; steps %+v", res, steps)
	}
	if elapsed := time.Since(created); elapsed > 15*time.Second {
		t.Fatalf("confirmed but link TTL (15s) was exceeded: %s", elapsed)
	}
	if !markExists(t, token, "student1@example.com", "present") {
		t.Fatalf("ground truth missing: %v", markLines(t, token))
	}

	// Re-open returns already_marked.
	_, res2 := mark(t, tok, link)
	if res2.Status != "confirmed" || res2.Code != "already_marked" || res2.Method != "already" {
		t.Fatalf("want already_marked, got %+v", res2)
	}

	// History contains both marks.
	code, out := apiCall(t, "GET", "/api/attendance/history?limit=5", tok, nil)
	if code != http.StatusOK {
		t.Fatalf("history: %d %s", code, out)
	}
	if marks, _ := mustJSON(t, out)["marks"].([]any); len(marks) != 2 {
		t.Fatalf("expected 2 history items, got %s", out)
	}
}

func TestE2E_MarkColdLoginManualAndTimeout(t *testing.T) {
	tok := register(t, "cold-owner@example.com")
	connectMoodle(t, tok, "student2@example.com", "Passw0rd!", true)

	// Cold auto mark.
	link, token := createSession(t, 15, "auto")
	_, res := mark(t, tok, link)
	if res.Status != "confirmed" || res.Method != "auto" || !markExists(t, token, "student2@example.com", "present") {
		t.Fatalf("cold auto failed: %+v", res)
	}

	// Manual form fallback.
	linkM, tokenM := createSession(t, 15, "manual")
	_, resM := mark(t, tok, linkM)
	if resM.Status != "confirmed" || resM.Method != "form" || !markExists(t, tokenM, "student2@example.com", "present") {
		t.Fatalf("manual form failed: %+v", resM)
	}

	// Expired window.
	_, tokenT := createSession(t, 2, "auto")
	time.Sleep(3 * time.Second)
	_, resT := mark(t, tok, moodleBase+"/local/quickatt/mark.php?token="+tokenT)
	if resT.Status != "timeout" || resT.Code != "window_expired" || !noMarks(t, tokenT) {
		t.Fatalf("expired window unexpected: %+v", resT)
	}
}

func TestE2E_ConcurrentMarksWithSharedWarmSession(t *testing.T) {
	tok := register(t, "par-owner@example.com")
	connectMoodle(t, tok, "student1@example.com", "Passw0rd!", false)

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
		if results[i].Status != "confirmed" || !markExists(t, tokens[i], "student1@example.com", "present") {
			t.Errorf("parallel mark %d failed: %+v", i, results[i])
		}
	}
}
