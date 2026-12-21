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
	"strings"
	"sync"
	"testing"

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
	cfg := fmt.Sprintf(`{"tokens":[
		{"name":"reed","sha256":"%s","scopes":["jobs:read","jobs:create","jobs:approve","jobs:cancel"]},
		{"name":"win-worker","display_name":"MV","sha256":"%s","scopes":["worker"]},
		{"name":"muse","sha256":"%s","scopes":["jobs:read","jobs:propose"]}]}`,
		auth.HashToken(tokReed), auth.HashToken(tokWorker), auth.HashToken(tokMuse))
	ts, err := auth.Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"), store.Options{IsWorker: ts.IsWorker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := httptest.NewServer(New(st, ts, nil))
	t.Cleanup(srv.Close)
	return srv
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

// With workdirs in tokens.json, a job without target_worker is given the one
// worker that holds its folder; a folder two workers hold needs a target.
func TestCreateRoutesByWorkerWorkdirs(t *testing.T) {
	cfg := fmt.Sprintf(`{"tokens":[
		{"name":"reed","sha256":"%s","scopes":["jobs:read","jobs:create"]},
		{"name":"pc1","sha256":"%s","scopes":["worker"],"workdirs":["C:\\ajq\\work"]},
		{"name":"pc2","sha256":"%s","scopes":["worker"],"workdirs":["C:\\ajq\\work","/srv/x"]}]}`,
		auth.HashToken(tokReed), auth.HashToken("p1"), auth.HashToken("p2"))
	ts, err := auth.Parse([]byte(cfg))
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

	body := newJobBody("one")
	body["workdir"] = "/srv/x/repo"
	if code, j := call(t, srv, tokReed, "POST", "/jobs", body); code != 201 || j["target_worker"] != "pc2" {
		t.Fatalf("POST /jobs = %d target_worker=%v, want pc2", code, j["target_worker"])
	}
	body = newJobBody("both")
	body["workdir"] = `C:\ajq\work`
	if code, j := call(t, srv, tokReed, "POST", "/jobs", body); code != 400 {
		t.Fatalf("ambiguous folder = %d %v, want 400", code, j)
	}
	body["target_worker"] = "pc1"
	if code, j := call(t, srv, tokReed, "POST", "/jobs", body); code != 201 || j["target_worker"] != "pc1" {
		t.Fatalf("with target = %d %v", code, j["target_worker"])
	}
}

// GET /workers shows the server's workdirs for each worker next to the
// allowed_workdirs the worker reported, and what does not line up.
func TestWorkersShowWorkdirMismatch(t *testing.T) {
	srv, _ := newAdminServer(t)
	worker := func() map[string]any {
		_, body := call(t, srv, tokReed, "GET", "/workers", nil)
		return body["workers"].([]any)[0].(map[string]any)
	}
	w := worker()
	if fmt.Sprint(w["workdirs"]) != `[C:\ajq\work D:\data]` || w["allowed_workdirs"] != nil {
		t.Fatalf("before a poll: %v", w)
	}
	call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"codex"},
		"workdirs": []string{`C:\ajq\work`, `E:\x`, `E:\real\x`}, "allowed_workdirs": []string{`c:\AJQ\work`, `E:\x`}})
	w = worker()
	if fmt.Sprint(w["allowed_workdirs"]) != `[c:\AJQ\work E:\x]` {
		t.Fatalf("allowed_workdirs = %v, want what the worker's config says", w["allowed_workdirs"])
	}
	m, _ := w["workdirs_mismatch"].(map[string]any)
	if fmt.Sprint(m["not_allowed"]) != `[D:\data]` || fmt.Sprint(m["not_routed"]) != `[E:\x]` {
		t.Fatalf("workdirs_mismatch = %v", w["workdirs_mismatch"])
	}

	// Workers from before allowed_workdirs was added report their claim roots.
	call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"codex"},
		"workdirs": []string{`C:\ajq\work`, `D:\data`}})
	if w = worker(); w["workdirs_mismatch"] != nil || fmt.Sprint(w["allowed_workdirs"]) != `[C:\ajq\work D:\data]` {
		t.Fatalf("matching lists: %v", w)
	}
}

// Only a token with the admin scope may change a worker's server-side
// settings; the change applies to routing at once.
func TestUpdateWorkerNeedsAdmin(t *testing.T) {
	srv, path := newAdminServer(t)
	body := map[string]any{"display_name": "Main", "workdirs": []string{`C:\ajq\work`, `F:\new`}}
	if code, _ := call(t, srv, tokReed, "PUT", "/workers/win-worker", body); code != 403 {
		t.Fatalf("PUT without admin = %d, want 403", code)
	}
	code, w := call(t, srv, tokAdmin, "PUT", "/workers/win-worker", body)
	if code != 200 || w["display_name"] != "Main" || fmt.Sprint(w["workdirs"]) != `[C:\ajq\work F:\new]` {
		t.Fatalf("PUT = %d %v", code, w)
	}
	nb := newJobBody("routed")
	nb["workdir"] = `F:\new\repo`
	if code, j := call(t, srv, tokAdmin, "POST", "/jobs", nb); code != 201 || j["target_worker"] != "win-worker" {
		t.Fatalf("job after edit = %d %v", code, j["target_worker"])
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), `F:\\new`) {
		t.Fatalf("tokens file not updated:\n%s", b)
	}
	if code, _ := call(t, srv, tokAdmin, "PUT", "/workers/win-worker", map[string]any{"workdirs": []string{"relative"}}); code != 400 {
		t.Errorf("relative workdir = %d, want 400", code)
	}
	if code, _ := call(t, srv, tokAdmin, "PUT", "/workers/reed", body); code != 404 {
		t.Errorf("PUT on a non-worker = %d, want 404", code)
	}
	if code, _ := call(t, srv, tokAdmin, "PUT", "/workers/win-worker", map[string]any{"display_name": "Only"}); code != 200 {
		t.Errorf("display_name alone = %d", code)
	}
	if _, w := call(t, srv, tokAdmin, "GET", "/workers", nil); fmt.Sprint(w["workers"].([]any)[0].(map[string]any)["workdirs"]) != `[C:\ajq\work F:\new]` {
		t.Errorf("omitted workdirs changed: %v", w)
	}
}

const tokAdmin = "test-admin"

// newAdminServer is newTestServer with workdirs for the worker and an admin
// token, backed by a real tokens file so saving can be checked.
func newAdminServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	cfg := fmt.Sprintf(`{"tokens":[
		{"name":"reed","sha256":"%s","scopes":["jobs:read","jobs:create","jobs:approve","jobs:cancel"]},
		{"name":"boss","sha256":"%s","scopes":["jobs:read","jobs:create","admin"]},
		{"name":"win-worker","display_name":"MV","sha256":"%s","scopes":["worker"],"workdirs":["C:\\ajq\\work","D:\\data"]}]}`,
		auth.HashToken(tokReed), auth.HashToken(tokAdmin), auth.HashToken(tokWorker))
	path := filepath.Join(t.TempDir(), "tokens.json")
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
