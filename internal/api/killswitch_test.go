package api

import (
	"strings"
	"testing"
)

func TestKillSwitchAPI(t *testing.T) {
	srv := policyServer(t, t.TempDir()+"/jobs.db", func(cfg string) string {
		cfg = strings.Replace(cfg, `{"name":"muse",`, `{"name":"muse","role":"orchestrator",`, 1)
		// The owner is the token with tokens:write.
		return strings.Replace(cfg, `"jobs:cancel"],"approve_unlimited":true`, `"jobs:cancel","tokens:write"],"approve_unlimited":true`, 1)
	})
	if code, k := call(t, srv, tokMuse, "GET", "/killswitch", nil); code != 200 || k["engaged"] != false {
		t.Fatalf("initial: %d %v", code, k)
	}
	call(t, srv, tokReed, "POST", "/jobs", newJobBody("ks"))

	// Only the orchestrator and the owner may engage it.
	for _, tok := range []string{tokWorker, "test-delegate", "test-mcp"} {
		if code, _ := call(t, srv, tok, "POST", "/killswitch", map[string]any{"engaged": true}); code != 403 {
			t.Fatalf("engage as %q: %d, want 403", tok, code)
		}
	}
	if code, k := call(t, srv, tokMuse, "POST", "/killswitch", map[string]any{"engaged": true}); code != 200 || k["engaged"] != true || k["changed_by"] != "muse" {
		t.Fatalf("engage: %d %v", code, k)
	}
	if code, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}); code != 204 {
		t.Fatalf("claim while engaged: %d %v", code, j)
	}
	// Only the owner releases it.
	if code, _ := call(t, srv, tokMuse, "POST", "/killswitch", map[string]any{"engaged": false}); code != 403 {
		t.Fatalf("release as the orchestrator: %d, want 403", code)
	}
	if code, _ := call(t, srv, tokReed, "POST", "/killswitch", map[string]any{}); code != 400 {
		t.Fatalf("missing engaged: %d, want 400", code)
	}
	if code, k := call(t, srv, tokReed, "POST", "/killswitch", map[string]any{"engaged": false}); code != 200 || k["engaged"] != false {
		t.Fatalf("release: %d %v", code, k)
	}
	if code, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}); code != 200 || j["id"] == nil {
		t.Fatalf("claim after release: %d %v", code, j)
	}
}
