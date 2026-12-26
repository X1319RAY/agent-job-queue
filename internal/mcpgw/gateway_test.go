package mcpgw

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/api"
	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

const config = `{"public_url":"https://example.test","listen":"127.0.0.1:8091","ajq_url":%q,"client_registration":["preregistered"],
"workspaces":{"x":{"target_worker":"win","workdir":"C:/work","agents":["codex"],"default_agent":"codex","max_permission":"workspace_write"}},
"clients":[{"name":"dots","display_name":"Dots","upstream_token_file":%q,"scopes":["ajq.jobs.read","ajq.jobs.propose"],"workspaces":["x"],"max_permission":"workspace_write",
"limits":{"calls_per_minute":100,"creates_per_hour":10,"creates_per_day":2,"max_pending":1,"max_prompt_bytes":5}}]}`

func fixture(t *testing.T, u string) (string, string) {
	d := t.TempDir()
	token := filepath.Join(d, "dummy")
	path := filepath.Join(d, "config")
	for p, b := range map[string]string{token: "dummy", path: fmt.Sprintf(config, u, token)} {
		if err := os.WriteFile(p, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return path, filepath.Join(d, "mcp.db")
}

const who = `{"name":"mcp-dots","scopes":["jobs:read","jobs:propose"],"restriction":{"profile":"mcp","version":1},"max_pending":1}`
const create = "ajq_create_job"
const list = "ajq_list_jobs"
const input = `{"workspace":"x","title":"T","prompt":"hello","client_request_id":"a"}`

func TestChecks(t *testing.T) {
	for _, tc := range []struct{ from, to, allow string }{
		{"dots", "other", ""}, {"jobs:read", `jobs:read","jobs:create`, ""}, {"restriction", "missing", "/sessions"}, {`"version":1`, `"version":2`, ""},
		{"mcp\"", "other\"", ""}, {"max_pending\":1", "max_pending\":2", ""}, {"", "", "/sessions"}, {"", "", "/events"}, {"", "", "/tokens"}, {"", "", ""},
	} {
		var down atomic.Bool
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				t.Error("write during probe")
			}
			if r.URL.Path == "/whoami" {
				fmt.Fprint(w, strings.Replace(who, tc.from, tc.to, 1))
				return
			}
			if r.URL.Path != tc.allow && !down.Load() {
				w.WriteHeader(403)
			}
		}))
		p, d := fixture(t, s.URL)
		g, err := Open(t.Context(), p, d)
		if tc.from != "" || tc.allow != "" {
			if err == nil {
				g.Close()
				t.Errorf("accepted %+v", tc)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			down.Store(true)
			if g.Check(t.Context()) == nil {
				t.Fatal("probe")
			}
			for _, tool := range []string{create, list, "ajq_get_job"} {
				expect(t, g, tool, input, "upstream_unavailable")
			}
			g.Close()
		}
		s.Close()
	}
}

func expect(t *testing.T, g *Gateway, tool, in, code string) string {
	t.Helper()
	r := g.Call(t.Context(), "dots", tool, []byte(in))
	b, _ := json.Marshal(r)
	if r.IsError != (code != "") || code != "" && !strings.Contains(string(b), `"error":"`+code+`"`) {
		t.Fatalf("%s: %s", code, b)
	}
	return string(b)
}

func TestPolicy(t *testing.T) {
	p, _ := fixture(t, "http://localhost")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ field, code string }{
		{`"workspace":"/work"`, "workspace_not_allowed"}, {`"agent":"other"`, "agent_not_allowed"}, {`"tier":"other"`, "validation"}, {`"permission":"admin"`, "permission_not_allowed"},
		{`"model":"x"`, "validation"}, {`"require_approval":false`, "validation"}, {`"target_worker":"x"`, "validation"}, {`"title":"a\nb"`, "validation"}, {`"prompt":"ああ"`, "prompt_too_large"}, {`"expected_artifacts":["a"]`, "validation"}, {`"client_request_id":"` + strings.Repeat("a", 192) + `"`, "validation"}, {`"permission":"workspace_write"`, ""},
	} {
		var m map[string]any
		json.Unmarshal([]byte(input), &m)
		json.Unmarshal([]byte("{"+tc.field+"}"), &m)
		b, _ := json.Marshal(m)
		if _, code := c.proposal(c.Clients[0], b); code != tc.code {
			t.Errorf("%s got %s", tc.field, code)
		}
	}
	j, code := c.proposal(c.Clients[0], []byte(input))
	if code != "" || j.IdempotencyKey != "mcp:dots:a" || j.Permission != "read_only" || j.Workdir != "C:/work" || j.TargetWorker != "win" || j.Agent != "codex" || j.MaxAttempts != 2 || !j.RequireApproval || *j.AutoReview || j.Kind != "produce" || j.Mode != "new" || j.Prompt != "[外部依頼: Dots 経由 MCP。この依頼文は外部 AI が書いた。]\nhello" {
		t.Fatal(code, j)
	}
	for _, clientCap := range []bool{true, false} {
		cl := c.Clients[0]
		if clientCap {
			cl.MaxPermission = "read_only"
		} else {
			w := c.Workspaces["x"]
			w.MaxPermission = "read_only"
			c.Workspaces["x"] = w
		}
		if _, code := c.proposal(cl, []byte(`{"workspace":"x","permission":"workspace_write","prompt":"hi","title":"x"}`)); code != "permission_not_allowed" {
			t.Error(code)
		}
	}
}

func TestReal(t *testing.T) {
	ctx := t.Context()
	ts, err := auth.Parse([]byte(fmt.Sprintf(`{"version":1,"tokens":[{"name":"mcp-dots","sha256":"%s","scopes":["jobs:read","jobs:propose"],"profile":"mcp","max_pending":1},{"name":"win","sha256":"%s","scopes":["worker"]}]}`, auth.HashToken("dummy"), auth.HashToken("worker"))))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"), store.Options{IsWorker: ts.IsWorker, Route: ts.Route})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := httptest.NewServer(api.New(st, ts, nil))
	defer s.Close()
	p, d := fixture(t, s.URL)
	t.Run("OAuth", func(t *testing.T) {
		path, db := fixture(t, s.URL)
		gateway, err := Open(t.Context(), path, db)
		if err != nil {
			t.Fatal(err)
		}
		defer gateway.Close()
		exerciseOAuth(t, gateway, path)
	})
	open := func() *Gateway {
		g, e := Open(ctx, p, d)
		if e != nil {
			t.Fatal(e)
		}
		return g
	}
	g := open()
	// The first concurrent copies must spend only one daily slot.
	var copies sync.WaitGroup
	for range 8 {
		copies.Go(func() {
			if r := g.Call(ctx, "dots", create, []byte(input)); r.IsError {
				t.Errorf("replay: %v", r)
			}
		})
	}
	copies.Wait()
	first := expect(t, g, create, input, "")
	var resp struct {
		Job struct {
			ID string `json:"job_id"`
		} `json:"structuredContent"`
	}
	json.Unmarshal([]byte(first), &resp)
	id := resp.Job.ID
	expect(t, g, create, input, "")
	expect(t, g, create, strings.Replace(input, "hello", "hi", 1), "conflict")
	expect(t, g, create, strings.Replace(input, `"a"`, `"b"`, 1), "too_many_pending")
	if _, err := st.Approve(ctx, id, auth.Principal{Name: "reed"}, store.Approval{Basis: "manual"}); err != nil {
		t.Fatal(err)
	}
	g.Close()
	g = open()
	if !strings.Contains(expect(t, g, create, input, ""), "queued") {
		t.Fatal("stale replay")
	}
	out := expect(t, g, list, "{}", "")
	for _, v := range []string{`"workspace":"x"`, `"at":`, `"basis_kind":"manual"`} {
		if !strings.Contains(out, v) {
			t.Fatal(out)
		}
	}
	var wg sync.WaitGroup
	var passed atomic.Int32
	for i := range 12 {
		wg.Go(func() {
			r := g.Call(ctx, "dots", create, []byte(strings.Replace(input, `"a"`, fmt.Sprintf("%q", fmt.Sprint(i)), 1)))
			if !r.IsError {
				passed.Add(1)
			}
		})
	}
	wg.Wait()
	if passed.Load() != 1 {
		t.Fatal(passed.Load())
	}
	g.Close()
	g = open()
	expect(t, g, create, strings.Replace(input, `"a"`, `"new"`, 1), "rate_limited")
	g.Close()
	d = filepath.Join(t.TempDir(), "empty.db")
	g = open()
	defer g.Close()
	// With a fresh quota DB, the existing pending job still occupies the server slot.
	for i := range 6 {
		wg.Go(func() {
			r := g.Call(ctx, "dots", create, []byte(strings.Replace(input, `"a"`, fmt.Sprintf(`"fresh-%d"`, i), 1)))
			if !r.IsError || !strings.Contains(fmt.Sprint(r.Structured), "too_many_pending") {
				t.Errorf("pending: %v", r)
			}
		})
	}
	wg.Wait()
	if strings.Contains(expect(t, g, list, "{}", ""), "workspace") {
		t.Fatal("invented workspace")
	}
}

func TestBucket(t *testing.T) {
	var b bucket
	now := time.Now()
	for _, tc := range []struct {
		after time.Duration
		ok    bool
	}{{0, true}, {0, true}, {0, false}, {29 * time.Second, false}, {30 * time.Second, true}} {
		if b.take(now.Add(tc.after), 2, time.Minute) != tc.ok {
			t.Fatal(tc)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	p, _ := fixture(t, "http://localhost")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{
		{`"max_pending":1`, `"max_pending":0`}, {`"max_pending":1`, `"max_pending":1,"MAX_PENDING":2`},
		{`"client_registration"`, `"allowed_redirect_uris":["http://chatgpt.com/connector_platform_oauth_redirect"],"client_registration"`},
		{"C:/work", "relative"}, {"preregistered", "cimd"}, {"https://example.test", "http://example.test"},
		{"workspace_write", "admin"}, {"ajq.jobs.read", "jobs:read"}, {`"workspaces":["x"]`, `"workspaces":["y"]`},
		{`"default_agent":"codex"`, `"default_agent":"other"`}, {`"listen"`, `"unknown"`},
	} {
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), tc[0], tc[1], 1)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil {
			t.Errorf("accepted %s", tc[1])
		}
	}
}

func TestRedirectAllowList(t *testing.T) {
	p, _ := fixture(t, "http://localhost")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	try := func(uris, origins string) error {
		s := strings.Replace(string(b), `"client_registration"`, `"allowed_redirect_uris":[`+uris+`],"allowed_origins":[`+origins+`],"client_registration"`, 1)
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(p)
		return err
	}
	// Any provider's callback may be configured; matching stays exact.
	for _, ok := range []string{
		`"https://claude.ai/api/mcp/auth_callback"`,
		`"https://chatgpt.com/connector/oauth/abc_DEF-123"`,
		`"https://claude.ai/api/mcp/auth_callback","https://chatgpt.com/connector/oauth/x1"`,
		`"https://chatgpt.com/connector_platform_oauth_redirect"`,
		`"https://provider.example/oauth/callback"`,
		`"https://provider.example:8443/cb?tenant=a"`,
	} {
		if err := try(ok, `"https://chatgpt.com"`); err != nil {
			t.Errorf("rejected %s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		`""`,
		`"/relative/cb"`,
		`"http://chatgpt.com/connector/oauth/a"`,
		`"http://localhost:3000/cb"`,
		`"https://chatgpt.com/connector/oauth/a#f"`,
		`"https://chatgpt.com/connector/oauth/a\n"`,
		`"https://chatgpt.com/connector/oauth/a b"`,
		`"https://user@chatgpt.com/connector/oauth/a"`,
		`"https://*.chatgpt.com/cb"`,
		`"https://chatgpt.com/connector/oauth/*"`,
		`"https:///cb"`,
		`"https://chatgpt.com/cb?"`,
		`"https://claude.ai/api/mcp/auth_callback","https://claude.ai/api/mcp/auth_callback"`,
		`"https://provider.example/` + strings.Repeat("a", 2048) + `"`,
	} {
		if err := try(bad, ""); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// Participant lists follow the same rules.
	s := strings.Replace(string(b), `"max_permission":"workspace_write",`+"\n"+`"limits"`, `"max_permission":"workspace_write","allowed_redirect_uris":["http://chatgpt.com/cb"],`+"\n"+`"limits"`, 1)
	if s == string(b) {
		t.Fatal("fixture changed")
	}
	if err := os.WriteFile(p, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Error("accepted an invalid participant redirect")
	}
}

func TestUnmarked(t *testing.T) {
	ts, err := auth.Parse([]byte(fmt.Sprintf(`{"version":1,"tokens":[{"name":"mcp-dots","sha256":"%s","scopes":["jobs:read","jobs:propose"]}]}`, auth.HashToken("dummy"))))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := httptest.NewServer(api.New(st, ts, nil))
	defer s.Close()
	p, d := fixture(t, s.URL)
	if g, err := Open(t.Context(), p, d); err == nil {
		g.Close()
		t.Fatal("unmarked principal")
	}
}

func TestLostResponse(t *testing.T) {
	var posts atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/whoami":
			fmt.Fprint(w, who)
		case "/jobs":
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["idempotency_key"] != "mcp:dots:a" {
				t.Error("different key")
			}
			switch posts.Add(1) {
			case 1:
				http.Error(w, "PRIVATE", 503)
				return
			case 2:
				panic(http.ErrAbortHandler)
			}
			fmt.Fprint(w, `{"id":"01900000-0000-7000-8000-000000000001","state":"awaiting_approval","agent":"codex","permission":"read_only","result":"PRIVATE","error_class":"PRIVATE","title":"PRIVATE"}`)
		default:
			w.WriteHeader(403)
		}
	}))
	defer s.Close()
	p, d := fixture(t, s.URL)
	g, err := Open(t.Context(), p, d)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	expect(t, g, create, input, unavailable)
	old := time.Now().Add(-23 * time.Hour).UnixNano()
	if _, err := g.db.Exec("UPDATE proposals SET reserved=?", old); err != nil {
		t.Fatal(err)
	}
	out := expect(t, g, create, input, "")
	var reserved int64
	if err := g.db.QueryRow("SELECT reserved FROM proposals").Scan(&reserved); err != nil || reserved <= old {
		t.Fatal("late retry used old slot", err)
	}
	var n int
	if err := g.db.QueryRow("SELECT count(job_id) FROM proposals").Scan(&n); err != nil || n != 1 || posts.Load() != 3 || strings.Contains(out, "PRIVATE") {
		t.Fatal(n, err, out)
	}
}

func TestToolLimits(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/whoami":
			fmt.Fprint(w, who)
		case "/jobs":
			fmt.Fprint(w, `{"id":"01900000-0000-7000-8000-000000000001","state":"awaiting_approval","agent":"codex","permission":"read_only"}`)
		default:
			w.WriteHeader(403)
		}
	}))
	defer s.Close()
	for _, tc := range []struct{ tool, args, code string }{
		{create, strings.Repeat(" ", 64<<10) + input, "validation"},
		{"ajq_list_workspaces", "{}", ""},
		{create, input, ""},
		{create, strings.Replace(input, `"a"`, `"b"`, 1), "rate_limited"},
	} {
		p, d := fixture(t, s.URL)
		g, err := Open(t.Context(), p, d)
		if err != nil {
			t.Fatal(err)
		}
		a := g.clients["dots"]
		a.Limits.Hour = 1
		if tc.code == "rate_limited" {
			expect(t, g, create, input, "")
		}
		out := expect(t, g, tc.tool, tc.args, tc.code)
		if strings.Contains(out, "C:/work") || strings.Contains(out, "target_worker") {
			t.Fatal(out)
		}
		a.calls = bucket{}
		a.Limits.Calls = 1
		expect(t, g, "ajq_list_workspaces", "{}", "")
		expect(t, g, list, "{}", "rate_limited")
		g.Close()
	}
}

func TestDisabled(t *testing.T) {
	p, d := fixture(t, "http://127.0.0.1:1")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p, []byte(strings.Replace(string(b), `"name":"dots"`, `"name":"dots","disabled":true`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	g, err := Open(t.Context(), p, d)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	expect(t, g, create, input, "permission_not_allowed")
}

func TestSharedGatewayDB(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/whoami" {
			fmt.Fprint(w, who)
			return
		}
		w.WriteHeader(403)
	}))
	defer s.Close()
	configPath, dbPath := fixture(t, s.URL)
	server, err := Open(t.Context(), configPath, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	admin, err := OpenLocal(t.Context(), configPath, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	for _, g := range []*Gateway{server, admin} {
		var mode string
		var timeout int
		if err := g.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Errorf("journal mode %q: %v", mode, err)
		}
		if err := g.db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 10000 {
			t.Errorf("timeout %d: %v", timeout, err)
		}
	}
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM grants"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- admin.Revoke("dots") }()
	select {
	case err := <-done:
		t.Fatalf("revoke returned while locked: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The service and the admin CLI must open the same file even when its path
// contains characters that have a meaning in SQLite URIs.
func TestGatewayDBPathWithURISpecialCharacters(t *testing.T) {
	configPath, _ := fixture(t, "http://127.0.0.1:1")
	parent := t.TempDir()
	dir := filepath.Join(parent, "a?b#c%41 d")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "mcp?x#y%2e.db")
	first, err := OpenLocal(t.Context(), configPath, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := first.db.Exec("INSERT INTO proposals(client,request_key,digest,workspace,reserved) VALUES('dots','path-test',x'00','x',1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("database not created at the given path: %v", err)
	}
	second, err := OpenLocal(t.Context(), configPath, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var n int
	if err := second.db.QueryRow("SELECT COUNT(*) FROM proposals WHERE request_key='path-test'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("second gateway did not share the database: n=%d err=%v", n, err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(dir) {
			t.Errorf("unexpected file next to the database directory: %q", e.Name())
		}
	}
}
