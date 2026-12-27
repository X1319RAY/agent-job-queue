package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// Dummy tokens used only in tests.
const (
	tokReed   = "test-reed"
	tokWorker = "test-worker"
	tokMuse   = "test-muse"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return testServerAt(t, filepath.Join(t.TempDir(), "jobs.db"))
}

func testServerAt(t *testing.T, path string) *httptest.Server {
	return policyServer(t, path, func(cfg string) string { return cfg })
}

func policyServer(t *testing.T, path string, edit func(string) string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(policyHandler(t, path, edit, nil))
	t.Cleanup(srv.Close)
	return srv
}

func policyHandler(t *testing.T, path string, edit func(string) string, now func() time.Time) http.Handler {
	t.Helper()
	cfg := fmt.Sprintf(`{"version":1,"tokens":[
		{"name":"external","profile":"mcp","max_pending":1,"sha256":"%s","scopes":["jobs:read","jobs:propose"]},
		{"name":"delegate","sha256":"%s","scopes":["jobs:read","jobs:approve"],"approve_limits":{"requesters":["external"],"permissions":["read_only"],"require_reason":true,"destinations":{"external":[{"target_worker":"win-worker","workdir":"/work/x"}]},"tiers":["standard"],"agents":["claude"],"max_attempts":3}},
		{"name":"reed","sha256":"%s","scopes":["jobs:read","jobs:create","jobs:approve","jobs:cancel"],"approve_unlimited":true},
		{"name":"admin","sha256":"%s","scopes":["models:write"]},
		{"name":"win-worker","display_name":"MV","sha256":"%s","scopes":["worker"]},
		{"name":"muse","sha256":"%s","scopes":["jobs:read","jobs:propose"]}]}`,
		auth.HashToken("test-mcp"), auth.HashToken("test-delegate"), auth.HashToken(tokReed), auth.HashToken("test-admin"), auth.HashToken(tokWorker), auth.HashToken(tokMuse))
	ts, err := auth.Parse([]byte(edit(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(path, store.Options{IsWorker: ts.IsWorker, Route: ts.Route, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, ts, nil)
}

func call(t *testing.T, srv *httptest.Server, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, srv.URL+path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	raw, _ := io.ReadAll(resp.Body)
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return resp.StatusCode, out
}

func newJobBody(key string) map[string]any {
	return map[string]any{
		"idempotency_key": key, "kind": "produce", "agent": "claude", "mode": "new",
		"permission": "workspace_write", "workdir": "/work/x", "prompt": "do it",
		"auto_review": false,
	}
}

func TestAuthRequired(t *testing.T) {
	srv := newTestServer(t)
	if code, _ := call(t, srv, "", "GET", "/jobs", nil); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := call(t, srv, "nope", "GET", "/jobs", nil); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	if code, _ := call(t, srv, "", "GET", "/healthz", nil); code != 200 {
		t.Fatalf("healthz: %d", code)
	}
}

func TestScopes(t *testing.T) {
	srv := newTestServer(t)
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs", newJobBody("k")); code != 403 {
		t.Fatalf("worker creating a job: %d", code)
	}
	_, j := call(t, srv, tokReed, "POST", "/jobs", newJobBody("k"))
	id := j["id"].(string)
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs/"+id+"/cancel", nil); code != 403 {
		t.Fatalf("worker cancelling: %d", code)
	}
	if code, _ := call(t, srv, tokMuse, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}); code != 403 {
		t.Fatalf("muse claiming: %d", code)
	}
	if code, _ := call(t, srv, tokWorker, "GET", "/jobs", nil); code != 403 {
		t.Fatalf("worker listing: %d", code)
	}
}

func TestCreateIsIdempotentOverHTTP(t *testing.T) {
	srv := newTestServer(t)
	c1, a := call(t, srv, tokReed, "POST", "/jobs", newJobBody("same"))
	c2, b := call(t, srv, tokReed, "POST", "/jobs", newJobBody("same"))
	if c1 != 201 || c2 != 200 {
		t.Fatalf("status codes %d %d", c1, c2)
	}
	if a["id"] != b["id"] {
		t.Fatalf("ids differ: %v %v", a["id"], b["id"])
	}
}

func TestMuseProposalsAwaitApproval(t *testing.T) {
	srv := newTestServer(t)
	_, j := call(t, srv, tokMuse, "POST", "/jobs", newJobBody("m"))
	if j["state"] != "awaiting_approval" {
		t.Fatalf("state = %v", j["state"])
	}
	if code, _ := call(t, srv, tokMuse, "POST", "/jobs/"+j["id"].(string)+"/approve", nil); code != 403 {
		t.Fatalf("muse approving its own proposal: %d", code)
	}
	code, a := call(t, srv, tokReed, "POST", "/jobs/"+j["id"].(string)+"/approve", nil)
	if code != 200 || a["state"] != "queued" {
		t.Fatalf("approve: %d %v", code, a["state"])
	}
}

func TestValidationAndNotFound(t *testing.T) {
	srv := newTestServer(t)
	b := newJobBody("")
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", b); code != 400 {
		t.Fatalf("missing key: %d", code)
	}
	b = newJobBody("u")
	b["unknown_field"] = 1
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", b); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	if code, _ := call(t, srv, tokReed, "GET", "/jobs/nope", nil); code != 404 {
		t.Fatalf("unknown job: %d", code)
	}
}

func TestWorkerFlowAndStaleRejection(t *testing.T) {
	srv := newTestServer(t)
	call(t, srv, tokReed, "POST", "/jobs", newJobBody("k"))
	code, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}})
	if code != 200 {
		t.Fatalf("claim: %d", code)
	}
	id := j["id"].(string)
	if j["lease_owner"] != "win-worker" {
		t.Fatalf("lease owner must come from the token, got %v", j["lease_owner"])
	}
	code, hb := call(t, srv, tokWorker, "POST", "/jobs/"+id+"/heartbeat", map[string]any{"attempt": 1, "started": true})
	if code != 200 || hb["started_at"] == nil {
		t.Fatalf("heartbeat: %d %v", code, hb)
	}
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs/"+id+"/complete", map[string]any{"attempt": 2, "result": map[string]any{}}); code != 409 {
		t.Fatalf("wrong attempt: %d", code)
	}
	code, done := call(t, srv, tokWorker, "POST", "/jobs/"+id+"/complete", map[string]any{"attempt": 1, "result": map[string]any{"text": "ok"}})
	if code != 200 || done["state"] != "succeeded" {
		t.Fatalf("complete: %d %v", code, done)
	}
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}); code != 204 {
		t.Fatalf("empty queue claim: %d", code)
	}
	code, evs := call(t, srv, tokReed, "GET", "/jobs/"+id+"/events", nil)
	if code != 200 || len(evs["events"].([]any)) < 4 {
		t.Fatalf("events: %d %v", code, evs)
	}
}

func TestFailOverHTTP(t *testing.T) {
	srv := newTestServer(t)
	b := newJobBody("k")
	b["max_attempts"] = 1
	call(t, srv, tokReed, "POST", "/jobs", b)
	_, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}})
	code, f := call(t, srv, tokWorker, "POST", "/jobs/"+j["id"].(string)+"/fail",
		map[string]any{"attempt": 1, "error_class": "nonzero_exit", "error_message": "exit 2"})
	if code != 200 || f["state"] != "dead" {
		t.Fatalf("fail: %d %v", code, f)
	}
}

func TestConcurrentClaimOverHTTP(t *testing.T) {
	srv := newTestServer(t)
	call(t, srv, tokReed, "POST", "/jobs", newJobBody("only"))
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}})
			mu.Lock()
			codes[code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[200] != 1 || codes[204] != 11 {
		t.Fatalf("codes = %v", codes)
	}
}

func TestListFilter(t *testing.T) {
	srv := newTestServer(t)
	call(t, srv, tokReed, "POST", "/jobs", newJobBody("a"))
	call(t, srv, tokMuse, "POST", "/jobs", newJobBody("b"))
	_, out := call(t, srv, tokReed, "GET", "/jobs?state=awaiting_approval", nil)
	if n := len(out["jobs"].([]any)); n != 1 {
		t.Fatalf("filtered list has %d jobs", n)
	}
}

func TestCreateAcceptsTitle(t *testing.T) {
	srv := newTestServer(t)
	body := newJobBody("titled")
	body["title"] = "README を直す"
	code, j := call(t, srv, tokReed, "POST", "/jobs", body)
	if code != 201 || j["title"] != "README を直す" {
		t.Fatalf("POST /jobs = %d title=%v", code, j["title"])
	}
	body = newJobBody("bad-title")
	body["title"] = "two\nlines"
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", body); code != 400 {
		t.Errorf("multi-line title = %d, want 400", code)
	}
}

func TestWorkersListsDisplayNames(t *testing.T) {
	srv := newTestServer(t)
	code, body := call(t, srv, tokReed, "GET", "/workers", nil)
	if code != 200 {
		t.Fatalf("GET /workers = %d", code)
	}
	ws, _ := body["workers"].([]any)
	if len(ws) != 1 {
		t.Fatalf("workers = %v", body["workers"])
	}
	w := ws[0].(map[string]any)
	if w["name"] != "win-worker" || w["display_name"] != "MV" {
		t.Fatalf("worker = %v", w)
	}
}

func TestCreateWithTargetWorker(t *testing.T) {
	srv := newTestServer(t)
	body := newJobBody("aimed")
	body["target_worker"] = "win-worker"
	code, j := call(t, srv, tokReed, "POST", "/jobs", body)
	if code != 201 || j["target_worker"] != "win-worker" {
		t.Fatalf("POST /jobs = %d target_worker=%v", code, j["target_worker"])
	}
	body = newJobBody("typo")
	body["target_worker"] = "win-wroker"
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", body); code != 400 {
		t.Errorf("unknown target_worker = %d, want 400", code)
	}
	body = newJobBody("not-a-worker")
	body["target_worker"] = "reed"
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", body); code != 400 {
		t.Errorf("target_worker naming a non-worker token = %d, want 400", code)
	}
}

// A worker counts as connected once it polls for work, and the agents it
// asked for are shown, so people can see who can run what.
func TestWorkersShowPresence(t *testing.T) {
	srv := newTestServer(t)
	worker := func() map[string]any {
		_, body := call(t, srv, tokReed, "GET", "/workers", nil)
		return body["workers"].([]any)[0].(map[string]any)
	}
	if w := worker(); w["online"] != false || w["last_seen"] != nil {
		t.Fatalf("before any poll: %v", w)
	}
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"codex", "claude"}}); code != 204 {
		t.Fatalf("claim = %d", code)
	}
	w := worker()
	if w["online"] != true || w["last_seen"] == nil || fmt.Sprint(w["agents"]) != "[claude codex]" {
		t.Fatalf("after a poll: %v", w)
	}
}

// A worker may send the workdir roots it can use; the server then skips jobs
// outside them instead of handing them out to fail.
func TestClaimHonoursWorkdirs(t *testing.T) {
	srv := newTestServer(t)
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", newJobBody("w")); code != 201 {
		t.Fatalf("create = %d", code)
	}
	code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim",
		map[string]any{"agents": []string{"claude"}, "workdirs": []string{`C:\ajq\work`}})
	if code != 204 {
		t.Fatalf("claim outside workdirs = %d, want 204", code)
	}
	code, j := call(t, srv, tokWorker, "POST", "/jobs/claim",
		map[string]any{"agents": []string{"claude"}, "workdirs": []string{"/work"}})
	if code != 200 || j["workdir"] != "/work/x" {
		t.Fatalf("claim inside workdirs = %d %v", code, j["workdir"])
	}
}

// A worker may ask for some permissions only (its write slots are full).
func TestClaimHonoursPermissions(t *testing.T) {
	srv := newTestServer(t)
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", newJobBody("w")); code != 201 {
		t.Fatalf("create = %d", code)
	}
	code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim",
		map[string]any{"agents": []string{"claude"}, "permissions": []string{"read_only"}})
	if code != 204 {
		t.Fatalf("read_only claim of a write job = %d, want 204", code)
	}
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim",
		map[string]any{"agents": []string{"claude"}, "permissions": []string{"root"}}); code != 400 {
		t.Fatalf("unknown permission = %d, want 400", code)
	}
	code, j := call(t, srv, tokWorker, "POST", "/jobs/claim",
		map[string]any{"agents": []string{"claude"}, "permissions": []string{"read_only", "workspace_write"}})
	if code != 200 || j["permission"] != "workspace_write" {
		t.Fatalf("write claim = %d %v", code, j["permission"])
	}
}

// One registered worker: target_worker may be left out and that worker is
// filled in. Two or more: it is required, and the error lists the workers.
func TestCreateTargetRequiredWithSeveralWorkers(t *testing.T) {
	srv := newTestServer(t) // one worker: win-worker
	if code, j := call(t, srv, tokReed, "POST", "/jobs", newJobBody("single")); code != 201 || j["target_worker"] != "win-worker" {
		t.Fatalf("single worker, no target = %d %v", code, j["target_worker"])
	}

	cfg := fmt.Sprintf(`{"version":1,"tokens":[
		{"name":"reed","sha256":"%s","scopes":["jobs:read","jobs:create"]},
		{"name":"win-worker","display_name":"MV","sha256":"%s","scopes":["worker"]},
		{"name":"ubuntu-worker","display_name":"DW","sha256":"%s","scopes":["worker"]}]}`,
		auth.HashToken(tokReed), auth.HashToken(tokWorker), auth.HashToken("dw"))
	ts, err := auth.Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"), store.Options{IsWorker: ts.IsWorker, Route: ts.Route})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	two := httptest.NewServer(New(st, ts, nil))
	t.Cleanup(two.Close)
	code, e := call(t, two, tokReed, "POST", "/jobs", newJobBody("none"))
	msg, _ := e["message"].(string)
	if code != 400 || !strings.Contains(msg, "MV (win-worker)") || !strings.Contains(msg, "DW (ubuntu-worker)") {
		t.Fatalf("two workers, no target = %d %q", code, msg)
	}
	body := newJobBody("aimed")
	body["target_worker"] = "ubuntu-worker"
	if code, j := call(t, two, tokReed, "POST", "/jobs", body); code != 201 || j["target_worker"] != "ubuntu-worker" {
		t.Fatalf("two workers, with target = %d %v", code, j)
	}
}

// GET /workers shows the allowed_workdirs each worker reported, for people to
// read; the server keeps no folder list of its own.
func TestWorkersShowReportedAllowedWorkdirs(t *testing.T) {
	srv := newTestServer(t)
	worker := func() map[string]any {
		_, body := call(t, srv, tokReed, "GET", "/workers", nil)
		return body["workers"].([]any)[0].(map[string]any)
	}
	if w := worker(); w["allowed_workdirs"] != nil {
		t.Fatalf("before a poll: %v", w)
	}
	call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"codex"},
		"workdirs": []string{`C:\ajq\work`, `E:\real`}, "allowed_workdirs": []string{`C:\ajq\work`}})
	w := worker()
	if fmt.Sprint(w["allowed_workdirs"]) != `[C:\ajq\work]` {
		t.Fatalf("allowed_workdirs = %v", w["allowed_workdirs"])
	}
	if _, ok := w["workdirs"]; ok {
		t.Errorf("server-side workdirs still shown: %v", w)
	}
	if code, _ := call(t, srv, tokReed, "PUT", "/workers/win-worker", map[string]any{"display_name": "x"}); code != 405 && code != 404 {
		t.Errorf("PUT /workers still exists: %d", code)
	}
}

func TestModels(t *testing.T) {
	srv := newTestServer(t)
	m := store.Models{"claude": {"light": "haiku"}}
	if code, _ := call(t, srv, tokMuse, "PUT", "/models", m); code != 403 {
		t.Fatal(code)
	}
	if code, _ := call(t, srv, "test-admin", "PUT", "/models", m); code != 200 {
		t.Fatal(code)
	}
	if code, got := call(t, srv, tokMuse, "GET", "/models", nil); code != 200 || got["claude"].(map[string]any)["light"] != "haiku" {
		t.Fatal(code, got)
	}
	for _, tier := range []string{"", "invalid", "light"} {
		b := newJobBody("tier")
		b["tier"] = tier
		code, got := call(t, srv, tokReed, "POST", "/jobs", b)
		if tier == "light" {
			if code != 201 || got["tier"] != tier {
				t.Fatal(code, got)
			}
		} else if code != 400 {
			t.Fatal(code, got)
		}
	}
}

func TestTokens(t *testing.T) {
	srv := newTestServer(t)
	for _, tc := range []struct {
		token  string
		status int
	}{{"", 401}, {tokWorker, 403}, {tokReed, 200}} {
		req, _ := http.NewRequest("GET", srv.URL+"/tokens", nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tc.status {
			t.Fatalf("GET /tokens: status %d, error %v", resp.StatusCode, err)
		}
		if bytes.Contains(raw, []byte("sha256")) {
			t.Fatal("response contains hash field")
		}
		for _, token := range []string{tokReed, tokMuse, tokWorker, "test-admin", "test-delegate", "test-mcp"} {
			if bytes.Contains(raw, []byte(token)) || bytes.Contains(raw, []byte(auth.HashToken(token))) {
				t.Fatal("response contains credential data")
			}
		}
		if tc.status == 200 {
			var body struct{ Tokens []struct{ Name string } }
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal("invalid token list")
			}
			if len(body.Tokens) != 6 || body.Tokens[0].Name != "admin" || body.Tokens[1].Name != "delegate" || body.Tokens[2].Name != "external" || body.Tokens[3].Name != "muse" || body.Tokens[4].Name != "reed" || body.Tokens[5].Name != "win-worker" {
				t.Fatal("unexpected token list")
			}
		}
	}
}

// newFileServer serves a tokens file on disk, so POST /tokens can write to it.
func newFileServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tokens.json")
	cfg := fmt.Sprintf(`{"version":1,"tokens":[
		{"name":"owner","sha256":"%s","scopes":["jobs:read","tokens:write"]},
		{"name":"reed","sha256":"%s","scopes":["jobs:read","jobs:create","jobs:approve","jobs:cancel"],"approve_unlimited":true},
        {"name":"win-worker","sha256":"%s","scopes":["worker"]}]}`,
		auth.HashToken("test-owner"), auth.HashToken(tokReed), auth.HashToken(tokWorker))
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ts, err := auth.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"), store.Options{IsWorker: ts.IsWorker, Route: ts.Route})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := httptest.NewServer(New(st, ts, nil))
	t.Cleanup(srv.Close)
	return srv, path
}

func TestIssueToken(t *testing.T) {
	srv, path := newFileServer(t)
	req := map[string]any{"name": "muse", "display_name": "Muse", "scopes": []string{"jobs:read", "jobs:propose"}, "color": "#8e44ad"}
	for _, tc := range []struct {
		token  string
		status int
	}{{"", 401}, {tokReed, 403}} {
		if code, _ := call(t, srv, tc.token, "POST", "/tokens", req); code != tc.status {
			t.Fatalf("POST /tokens with %q: %d, want %d", tc.token, code, tc.status)
		}
	}

	b, _ := json.Marshal(req)
	r, _ := http.NewRequest("POST", srv.URL+"/tokens", bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer test-owner")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Token string         `json:"token"`
		Info  auth.TokenInfo `json:"info"`
	}
	err = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("POST /tokens: %d %v", resp.StatusCode, err)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("issued token response may be cached")
	}
	if got.Info.Name != "muse" || got.Info.DisplayName != "Muse" || got.Info.Color != "#8e44ad" || strings.Join(got.Info.Scopes, ",") != "jobs:propose,jobs:read" {
		t.Fatalf("info = %+v", got.Info)
	}
	// The new token works at once, and only its hash is on disk.
	if code, me := call(t, srv, got.Token, "GET", "/whoami", nil); code != 200 || me["name"] != "muse" {
		t.Fatalf("whoami with the new token: %d %v", code, me)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), got.Token) || !strings.Contains(string(raw), auth.HashToken(got.Token)) {
		t.Fatal("tokens file must hold the hash and not the value")
	}
	if code, _ := call(t, srv, "test-owner", "GET", "/tokens", nil); code != 200 {
		t.Fatalf("GET /tokens: %d", code)
	}

	for _, tc := range []struct {
		body   map[string]any
		status int
	}{
		{req, 409},
		{map[string]any{"name": "x", "scopes": []string{"admin"}}, 400},
		{map[string]any{"name": "x", "scopes": []string{"jobs:read"}, "token": "chosen"}, 400},
	} {
		if code, _ := call(t, srv, "test-owner", "POST", "/tokens", tc.body); code != tc.status {
			t.Errorf("POST /tokens %v: %d, want %d", tc.body, code, tc.status)
		}
	}
}

func TestEditDisplayName(t *testing.T) {
	srv, path := newFileServer(t)
	code, job := call(t, srv, tokReed, "POST", "/jobs", newJobBody("rename-history"))
	if code != 201 {
		t.Fatal("fixture job creation failed")
	}
	jobPath := "/jobs/" + job["id"].(string)
	_, eventsBefore := call(t, srv, tokReed, "GET", jobPath+"/events", nil)
	for _, tc := range []struct {
		token, name string
		body        map[string]any
		status      int
	}{
		{"", "reed", map[string]any{"display_name": "Claude@DW"}, 401},
		{tokReed, "reed", map[string]any{"display_name": "Claude@DW"}, 403},
		{"test-owner", "missing", map[string]any{"display_name": "Claude@DW"}, 404},
		{"test-owner", "reed", map[string]any{"display_name": nil}, 400},
		{"test-owner", "reed", map[string]any{"display_name": "x", "name": "new"}, 400},
		{"test-owner", "reed", map[string]any{"display_name": "Claude@DW"}, 200},
	} {
		if code, _ := call(t, srv, tc.token, "PUT", "/tokens/"+tc.name+"/display-name", tc.body); code != tc.status {
			t.Errorf("rename status = %d, want %d", code, tc.status)
		}
	}
	if code, me := call(t, srv, tokReed, "GET", "/whoami", nil); code != 200 || me["name"] != "reed" {
		t.Fatal("identity changed")
	}
	if code, _ := call(t, srv, "test-owner", "PUT", "/tokens/win-worker/display-name", map[string]any{"display_name": "DW"}); code != 200 {
		t.Fatal("worker rename failed")
	}
	if code, after := call(t, srv, tokReed, "GET", jobPath, nil); code != 200 || after["created_by"] != "reed" || after["target_worker"] != "win-worker" {
		t.Fatal("existing job references changed")
	}
	if code, eventsAfter := call(t, srv, tokReed, "GET", jobPath+"/events", nil); code != 200 || !reflect.DeepEqual(eventsBefore, eventsAfter) {
		t.Fatal("audit history changed")
	}
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}); code != 200 {
		t.Fatal("renamed worker cannot claim existing job")
	}

	ts, err := auth.LoadFile(path)
	if err != nil || ts.Tokens()[1].DisplayName != "Claude@DW" {
		t.Fatal("rename not persisted")
	}
}

func TestListIncludeReviews(t *testing.T) {
	srv := newTestServer(t)
	body := newJobBody("reviewed")
	body["auto_review"] = true
	code, root := call(t, srv, tokReed, "POST", "/jobs", body)
	if code != 201 {
		t.Fatalf("create: %d", code)
	}
	id := root["id"].(string)
	code, _ = call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}})
	if code != 200 {
		t.Fatalf("claim: %d", code)
	}
	code, _ = call(t, srv, tokWorker, "POST", "/jobs/"+id+"/complete", map[string]any{"attempt": 1, "result": map[string]any{"text": "ok"}})
	if code != 200 {
		t.Fatalf("complete: %d", code)
	}
	code, out := call(t, srv, tokReed, "GET", "/jobs?limit=1&include_reviews=true", nil)
	if code != 200 || len(out["jobs"].([]any)) != 2 {
		t.Fatalf("review-inclusive listing: %d %v", code, out)
	}
	code, out = call(t, srv, tokReed, "GET", "/jobs?limit=1", nil)
	if code != 200 || len(out["jobs"].([]any)) != 1 {
		t.Fatalf("legacy listing: %d %v", code, out)
	}
}

func TestGetJobBudgetUsage(t *testing.T) {
	now := time.Now()
	handler := policyHandler(t, filepath.Join(t.TempDir(), "jobs.db"), func(cfg string) string { return cfg }, func() time.Time { return now })
	body := newJobBody("budget-usage")
	body["auto_review"] = true
	body["review_agent"] = "codex"
	callOK := func(token, method, path string, body any, want int) map[string]any {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	root := callOK(tokReed, "POST", "/jobs", body, 201)
	rootPath := "/jobs/" + root["id"].(string)
	empty := callOK(tokReed, "GET", rootPath, nil, 200)
	wantEmpty := map[string]any{"runtime_ms": float64(0), "claims": float64(0), "same_cause": map[string]any{}}
	if !reflect.DeepEqual(empty["budget_usage"], wantEmpty) {
		t.Fatalf("empty budget usage: %v, want %v", empty["budget_usage"], wantEmpty)
	}

	callOK(tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}, 200)
	now = now.Add(1250 * time.Millisecond)
	callOK(tokWorker, "POST", rootPath+"/complete", map[string]any{"attempt": 1, "result": map[string]any{"text": "ok"}}, 200)
	review := callOK(tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"codex"}}, 200)
	reviewPath := "/jobs/" + review["id"].(string)
	now = now.Add(250 * time.Millisecond)
	callOK(tokWorker, "POST", reviewPath+"/fail", map[string]any{"attempt": 1, "error_class": "nonzero_exit", "error_message": "exit 2"}, 200)

	for _, path := range []string{rootPath, reviewPath} {
		out := callOK(tokReed, "GET", path, nil, 200)
		usage, ok := out["budget_usage"].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing budget usage in %v", path, out)
		}
		if usage["runtime_ms"] != float64(1500) || usage["claims"] != float64(2) ||
			!reflect.DeepEqual(usage["same_cause"], map[string]any{"nonzero_exit": float64(1)}) {
			t.Fatalf("%s: unexpected budget usage %v", path, usage)
		}
	}
}

// mcpServer lets the MCP participant keep several proposals pending.
func mcpServer(t *testing.T, path string, edit func(string) string) *httptest.Server {
	return policyServer(t, path, func(cfg string) string {
		return edit(strings.Replace(cfg, `"max_pending":1`, `"max_pending":20`, 1))
	})
}

const tokMCP = "test-mcp"

func TestApprovalLimits(t *testing.T) {
	srv := mcpServer(t, filepath.Join(t.TempDir(), "jobs.db"), func(cfg string) string { return cfg })
	const delegate = "test-delegate"
	if code, _ := call(t, srv, delegate, "POST", "/jobs", newJobBody("denied")); code != 403 {
		t.Errorf("create = %d", code)
	}
	propose := func(key, owner, permission string) string {
		b := newJobBody(key)
		b["permission"], b["require_approval"] = permission, true
		code, j := call(t, srv, owner, "POST", "/jobs", b)
		if code != 201 {
			t.Fatalf("create %s = %d %v", key, code, j)
		}
		return "/jobs/" + j["id"].(string)
	}
	check := func(path, actor string, body any, want int) {
		t.Helper()
		if code, _ := call(t, srv, actor, "POST", path+"/approve", body); code != want {
			t.Errorf("approve = %d, want %d", code, want)
		}
	}
	audit := func(path, actor, basis, reason string) {
		_, r := call(t, srv, tokReed, "GET", path+"/events", nil)
		events := r["events"].([]any)
		e := events[len(events)-1].(map[string]any)
		if len(events) != 2 || e["type"] != "approved" || e["actor"] != actor || !reflect.DeepEqual(e["detail"], map[string]any{"basis": basis, "reason": reason}) {
			t.Errorf("events = %v", events)
		}
	}
	reason := strings.Repeat("あ", 500)
	body := map[string]string{"basis": "auto:readonly", "reason": reason}
	own := propose("own", tokReed, "read_only")
	check(own, delegate, body, 403)
	check(own, tokReed, nil, 403)
	write := propose("write", tokMCP, "workspace_write")
	check(write, delegate, body, 403)
	check(write, tokReed, nil, 200)
	audit(write, "reed", "manual", "")
	// A non-MCP requester is never delegated, even for read_only.
	muse := propose("muse", tokMuse, "read_only")
	check(muse, delegate, body, 403)
	read := propose("read", tokMCP, "read_only")
	check(read, delegate, nil, 400)
	check(read, delegate, map[string]string{"basis": "auto:ok", "reason": "  "}, 400)
	check(read, delegate, map[string]string{"reason": "  "}, 400)
	for _, basis := range []string{"manual", "auto:bad rule", "auto:!", "other", "auto:", "auto:" + strings.Repeat("a", 496)} {
		check(read, delegate, map[string]string{"basis": basis, "reason": "ok"}, 400)
	}
	check(read, delegate, map[string]string{"reason": reason + "x"}, 400)
	check(read, delegate, body, 200)
	audit(read, "delegate", "auto:readonly", reason)
}

func TestGlobalEvents(t *testing.T) {
	srv := newTestServer(t)
	check := func(path string, wantIDs ...int) {
		t.Helper()
		code, body := call(t, srv, tokMuse, "GET", path, nil)
		events, ok := body["events"].([]any)
		if code != 200 || !ok || len(events) != len(wantIDs) {
			t.Fatalf("%s: %d %v, want event IDs %v", path, code, body, wantIDs)
		}
		for i, id := range wantIDs {
			if got := events[i].(map[string]any)["id"]; got != float64(id) {
				t.Fatalf("%s: event %d has ID %v, want %d", path, i, got, id)
			}
		}
	}
	check("/events")
	for _, token := range []string{tokReed, tokMuse} {
		if code, body := call(t, srv, token, "POST", "/jobs", newJobBody(token)); code != 201 {
			t.Fatalf("create: %d %v", code, body)
		}
	}
	code, body := call(t, srv, tokReed, "GET", "/jobs?created_by=reed", nil)
	jobs, ok := body["jobs"].([]any)
	if code != 200 || !ok || len(jobs) != 1 || jobs[0].(map[string]any)["created_by"] != "reed" {
		t.Fatalf("creator filter: %d %v", code, body)
	}
	id := jobs[0].(map[string]any)["id"].(string)
	if code, body := call(t, srv, tokReed, "POST", "/jobs/"+id+"/cancel", nil); code != 200 {
		t.Fatalf("cancel: %d %v", code, body)
	}
	check("/events", 1, 2, 3)
	check("/events?after=1&limit=1", 2)
	check("/events?after=2", 3)
	check("/events?after=3")
	check("/events?type=approved,cancelled&limit=1", 3)
	check("/events?type=created,cancelled&after=1", 2, 3)
	for _, path := range []string{"/events", "/jobs?created_by=reed"} {
		if code, _ := call(t, srv, tokWorker, "GET", path, nil); code != 403 {
			t.Errorf("worker reading %s: %d", path, code)
		}
		if code, _ := call(t, srv, "", "GET", path, nil); code != 401 {
			t.Errorf("unauthenticated read %s: %d", path, code)
		}
	}
	for _, query := range []string{"after=-1", "after=x", "limit=0", "limit=x"} {
		if code, _ := call(t, srv, tokMuse, "GET", "/events?"+query, nil); code != 400 {
			t.Errorf("%s: %d", query, code)
		}
	}
}

func TestDelegateProposal(t *testing.T) {
	srv := mcpServer(t, filepath.Join(t.TempDir(), "jobs.db"), func(cfg string) string { return cfg })
	// MCP participants cannot propose a model, a session or a resume at all.
	for field, v := range map[string]any{"model": "override", "session": map[string]string{"project": "demo"}, "mode": "resume"} {
		b := newJobBody("bad-" + field)
		b["permission"] = "read_only"
		b[field] = v
		if field == "mode" {
			b["agent_session_id"] = "previous"
		}
		if code, j := call(t, srv, tokMCP, "POST", "/jobs", b); code != 400 {
			t.Errorf("%s create %d %v", field, code, j)
		}
	}
	for field, v := range map[string]any{"workdir": "/other", "agent": "codex", "tier": "deep", "max_attempts": 4} {
		b := newJobBody(field)
		b["permission"] = "read_only"
		b[field] = v
		code, j := call(t, srv, tokMCP, "POST", "/jobs", b)
		if code != 201 {
			t.Errorf("%s create %d %v", field, code, j)
			continue
		}
		code, _ = call(t, srv, "test-delegate", "POST", "/jobs/"+j["id"].(string)+"/approve", map[string]string{"basis": "auto:rule", "reason": "ok"})
		if code != 403 {
			t.Errorf("%s approve %d", field, code)
		}
	}
}

func TestDelegateRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	start := func(allowed string) *httptest.Server {
		return mcpServer(t, path, func(cfg string) string {
			cfg = strings.Replace(cfg, `"win-worker","workdir"`, `"`+allowed+`","workdir"`, 1)
			return strings.Replace(cfg, `"tokens":[`, `"tokens":[{"name":"second","sha256":"`+auth.HashToken("dummy-second")+`","scopes":["worker"]},`, 1)
		})
	}
	var first, second string
	t.Run("register", func(t *testing.T) {
		srv := start("win-worker")
		for _, worker := range []string{"win-worker", "second"} {
			b := newJobBody(worker)
			b["permission"], b["target_worker"] = "read_only", worker
			code, j := call(t, srv, tokMCP, "POST", "/jobs", b)
			if code != 201 {
				t.Fatal(code, j)
			}
			endpoint := "/jobs/" + j["id"].(string) + "/approve"
			if worker == "win-worker" {
				first = endpoint
			} else {
				second = endpoint
			}
		}
	})
	srv := start("second")
	for _, endpoint := range []string{first, second} {
		if code, _ := call(t, srv, "test-delegate", "POST", endpoint, map[string]string{"basis": "auto:rule", "reason": "ok"}); code != 403 {
			t.Errorf("approval after restart = %d", code)
		}
		if code, _ := call(t, srv, tokReed, "POST", endpoint, nil); code != 200 {
			t.Errorf("manual approval = %d", code)
		}
	}
}
