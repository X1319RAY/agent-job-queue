package worker

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/api"
	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/mcpgw"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func TestGatewayUnpublished(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "handoff")
	const secret = "purpose from old session"
	ts, err := auth.Parse([]byte(fmt.Sprintf(`{"version":1,"tokens":[{"name":"mcp-test","sha256":"%s","scopes":["jobs:read","jobs:propose"],"profile":"mcp","max_pending":1}]}`, auth.HashToken("dummy"))))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.New(e.st, ts, nil))
	defer srv.Close()
	d := t.TempDir()
	path := filepath.Join(d, "config")
	token := filepath.Join(d, "dummy")
	cfg := fmt.Sprintf(`{"public_url":"https://example.test","listen":"127.0.0.1:8091","ajq_url":%q,
 "workspaces":{"x":{"target_worker":"win","workdir":%q,"agents":["claude"],"default_agent":"claude"}},
 "clients":[{"name":"test","display_name":"Test","upstream_token_file":%q,"scopes":["ajq.jobs.read","ajq.jobs.propose"],"workspaces":["x"],"limits":{"calls_per_minute":10,"creates_per_hour":1,"creates_per_day":1,"max_pending":1}}]}`, srv.URL, e.workdir, token)
	for p, b := range map[string]string{token: "dummy", path: cfg} {
		if err := os.WriteFile(p, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	g, err := mcpgw.Open(ctx, path, filepath.Join(d, "mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	call := func(tool, in string, wantError bool) mcpgw.Result {
		t.Helper()
		r := g.Call(ctx, "test", "ajq_"+tool, []byte(in))
		b, err := json.Marshal(r)
		if err != nil || r.IsError != wantError || strings.Contains(string(b), secret) || strings.Contains(string(b), `"result"`) {
			t.Fatalf("unsafe or unexpected response for %s: %s", tool, b)
		}
		return r
	}
	const input = `{"workspace":"x","title":"test","prompt":"hello","client_request_id":"same"}`
	id := call("create_job", input, false).Structured.(map[string]any)["job_id"].(string)
	if _, err := e.st.Approve(ctx, id, auth.Principal{Name: "reed"}, store.Approval{Basis: "manual"}); err != nil {
		t.Fatal(err)
	}
	e.runOnce(t)
	if !strings.Contains(string(e.get(t, id).Result), secret) {
		t.Fatal("missing fake CLI output")
	}
	call("create_job", input, false)
	call("get_job", fmt.Sprintf(`{"job_id":%q}`, id), false)
	call("list_jobs", "{}", false)
	call("create_job", strings.Replace(input, "hello", secret, 1), true)
}
