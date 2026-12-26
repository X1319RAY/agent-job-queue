package api

import (
	"strconv"
	"strings"
	"testing"
)

func TestEscalationsAPI(t *testing.T) {
	srv := policyServer(t, t.TempDir()+"/jobs.db", func(cfg string) string {
		return strings.Replace(cfg, `{"name":"muse",`, `{"name":"muse","role":"orchestrator",`, 1)
	})
	if _, me := call(t, srv, tokMuse, "GET", "/whoami", nil); me["role"] != "orchestrator" {
		t.Fatalf("whoami = %v, want the orchestrator role", me)
	}
	if _, me := call(t, srv, tokReed, "GET", "/whoami", nil); me["role"] != nil {
		t.Fatalf("whoami = %v, want no role", me)
	}
	b := newJobBody("dead")
	b["max_attempts"] = 1
	call(t, srv, tokReed, "POST", "/jobs", b)
	_, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}})
	call(t, srv, tokWorker, "POST", "/jobs/"+j["id"].(string)+"/fail",
		map[string]any{"attempt": 1, "error_class": "nonzero_exit", "error_message": "exit 2"})

	for tok, want := range map[string]int{"": 401, tokWorker: 403, "test-delegate": 403, "test-mcp": 403, tokMuse: 200, tokReed: 200} {
		if code, _ := call(t, srv, tok, "GET", "/escalations", nil); code != want {
			t.Fatalf("GET /escalations as %q: %d, want %d", tok, code, want)
		}
	}
	code, out := call(t, srv, tokMuse, "GET", "/escalations?state=open", nil)
	list, _ := out["escalations"].([]any)
	if code != 200 || len(list) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}
	e := list[0].(map[string]any)
	if e["reason"] != "nonzero_exit" || e["job_id"] != j["id"] {
		t.Fatalf("escalation = %v", e)
	}
	id := "/escalations/" + jsonNumber(e["id"]) + "/resolve"
	if code, _ := call(t, srv, tokWorker, "POST", id, map[string]any{"action": "close"}); code != 403 {
		t.Fatalf("worker resolve: %d", code)
	}
	if code, _ := call(t, srv, tokMuse, "POST", id, map[string]any{"action": "bogus"}); code != 400 {
		t.Fatalf("bad action: %d", code)
	}
	if code, r := call(t, srv, tokMuse, "POST", id, map[string]any{"action": "forward", "note": "needs the user"}); code != 200 || r["forwarded"] != true {
		t.Fatalf("forward: %d %v", code, r)
	}
	if code, out := call(t, srv, tokReed, "GET", "/escalations?forwarded=true", nil); code != 200 || len(out["escalations"].([]any)) != 1 {
		t.Fatalf("forwarded list: %d %v", code, out)
	}
	if code, r := call(t, srv, tokReed, "POST", id, map[string]any{"action": "close"}); code != 200 || r["state"] != "resolved" {
		t.Fatalf("close: %d %v", code, r)
	}
	if code, _ := call(t, srv, tokReed, "POST", id, map[string]any{"action": "close"}); code != 409 {
		t.Fatalf("second close: %d", code)
	}
	if code, _ := call(t, srv, tokReed, "POST", "/escalations/x/resolve", map[string]any{"action": "close"}); code != 404 {
		t.Fatalf("bad id: %d", code)
	}
	if code, _ := call(t, srv, tokReed, "GET", "/escalations?forwarded=maybe", nil); code != 400 {
		t.Fatalf("bad filter: %d", code)
	}
}

func jsonNumber(v any) string { return strconv.FormatInt(int64(v.(float64)), 10) }
