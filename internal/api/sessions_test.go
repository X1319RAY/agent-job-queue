package api

import (
	"encoding/json"
	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionAPI(t *testing.T) {
	srv := newTestServer(t)
	check := func(token, method, path string, body any, want int) map[string]any {
		t.Helper()
		code, v := call(t, srv, token, method, path, body)
		if code != want {
			t.Fatalf("%s %s got %d %v", method, path, code, v)
		}
		return v
	}
	n := newJobBody("first")
	n["session"] = map[string]string{"project": "demo"}
	a := check(tokMuse, "POST", "/jobs", n, 201)
	if a["state"] != "awaiting_approval" {
		t.Fatal(a)
	}
	path := "/sessions/" + a["lane_id"].(string)
	check(tokWorker, "POST", path+"/rotate", nil, 403)
	// muse here has jobs:propose only, which cannot change lanes.
	check(tokMuse, "PUT", path, map[string]string{"charter": "new"}, 403)
	check(tokMuse, "POST", path+"/rotate", map[string]string{"detail": "new task"}, 403)
	check(tokReed, "PUT", path, map[string]string{"charter": "new"}, 200)
	check(tokReed, "POST", path+"/rotate", map[string]string{"detail": "new task"}, 200)
	check(tokReed, "POST", path+"/close", nil, 409)
	check(tokReed, "POST", "/jobs/"+a["id"].(string)+"/cancel", nil, 200)
	check(tokMuse, "POST", path+"/close", nil, 403)
	check(tokReed, "POST", path+"/close", nil, 200)
	check(tokMuse, "GET", path+"/events", nil, 200)
	check(tokMuse, "GET", "/sessions?project=demo", nil, 200)
	n["idempotency_key"] = "b"
	check(tokReed, "POST", "/jobs", n, 409)
	n["mode"] = "resume"
	n["agent_session_id"] = "xyz"
	check(tokReed, "POST", "/jobs", n, 400)
}

func TestExplicitLaneAPI(t *testing.T) {
	srv := newTestServer(t)
	n := map[string]any{"project": "demo", "agent": "codex", "workdir": `C:\work\App`}
	if code, _ := call(t, srv, tokMuse, "POST", "/sessions", n); code != 403 {
		t.Fatal("propose-only token created a lane", code)
	}
	code, l := call(t, srv, tokReed, "POST", "/sessions", n)
	if code != 201 {
		t.Fatal(code, l)
	}
	if code, _ = call(t, srv, tokReed, "POST", "/sessions", n); code != 200 {
		t.Fatal(code)
	}
	n["workdir"] = "/wrong"
	if code, _ = call(t, srv, tokReed, "POST", "/sessions", n); code != 409 {
		t.Fatal(code)
	}
	j := newJobBody("codex")
	j["session"] = map[string]string{"project": "demo"}
	j["agent"] = "codex"
	j["workdir"] = "c:/WORK/app"
	code, b := call(t, srv, tokReed, "POST", "/jobs", j)
	if code != 201 || b["lane_id"] != l["id"] {
		t.Fatal(code, b)
	}
	id := l["id"].(string)
	code, list := call(t, srv, tokMuse, "GET", "/jobs?lane_id="+id, nil)
	if code != 200 || len(list["jobs"].([]any)) != 1 {
		t.Fatal(code, list)
	}
	j["idempotency_key"] = "x"
	j["workdir"] = "/wrong"
	code, b = call(t, srv, tokReed, "POST", "/jobs", j)
	if code != 400 || b["error"] != "lane_mismatch" {
		t.Fatal(code, b)
	}
	for _, project := range []string{"", "A", "example/team", "-test"} {
		j["session"] = map[string]string{"project": project}
		if code, _ = call(t, srv, tokReed, "POST", "/jobs", j); code != 400 {
			t.Fatal(project)
		}
	}
	if code, _ = call(t, srv, tokReed, "POST", "/sessions/"+id+"/unblock", map[string]string{"action": "retry", "detail": "test"}); code != 409 {
		t.Fatal(code)
	}
}

func TestSessionWriteWithoutRead(t *testing.T) {
	w := httptest.NewRecorder()
	writeLane(w, 200, auth.Principal{}, store.Lane{ID: "lane", State: "active", Current: store.Generation{Handoff: json.RawMessage(`{"private":true}`)}})
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || len(v) != 2 || v["id"] != "lane" || v["state"] != "active" {
		t.Fatal(v, err)
	}
}

func TestLaneClaimAndCompleteHTTP(t *testing.T) {
	srv := newTestServer(t)
	n := newJobBody("lane")
	n["session"] = map[string]string{"project": "demo"}
	code, a := call(t, srv, tokReed, "POST", "/jobs", n)
	if code != 201 {
		t.Fatal(code, a)
	}
	claim := map[string]any{"agents": []string{"claude"}}
	if code, _ := call(t, srv, tokWorker, "POST", "/jobs/claim", claim); code != 204 {
		t.Fatal(code)
	}
	claim["features"] = []string{"session_lanes"}
	code, j := call(t, srv, tokWorker, "POST", "/jobs/claim", claim)
	if code != 200 || j["id"] != a["id"] {
		t.Fatal(code, j)
	}
	result := map[string]any{"usage": map[string]int{"input_tokens": 42}, "session_signal": map[string]any{"rotate": true, "reason": "other", "detail": "reset"}}
	code, done := call(t, srv, tokWorker, "POST", "/jobs/"+j["id"].(string)+"/complete", map[string]any{"attempt": 1, "result": result})
	if code != 200 || done["state"] != "succeeded" {
		t.Fatal(code, done)
	}
	code, events := call(t, srv, tokReed, "GET", "/sessions/"+a["lane_id"].(string)+"/events", nil)
	data, err := json.Marshal(events)
	if err != nil || code != 200 || !strings.Contains(string(data), "rotation_suppressed") || !strings.Contains(string(data), "reset") {
		t.Fatal(code, events, err)
	}
	code, l := call(t, srv, tokReed, "GET", "/sessions/"+a["lane_id"].(string), nil)
	if code != 200 || l["current_generation"].(map[string]any)["last_input_tokens"] != float64(42) {
		t.Fatal(code, l)
	}
}

const (
	tokProposer = "test-proposer"
	tokOther    = "test-other"
)

// ownerServer gives muse jobs:create as in production and adds a non-MCP
// propose-only token plus a second jobs:create principal.
func ownerServer(t *testing.T) *httptest.Server {
	return policyServer(t, filepath.Join(t.TempDir(), "jobs.db"), func(cfg string) string {
		extra := `"scopes":["jobs:read","jobs:create"]},
		{"name":"proposer","sha256":"` + auth.HashToken(tokProposer) + `","scopes":["jobs:read","jobs:propose"]},
		{"name":"other","sha256":"` + auth.HashToken(tokOther) + `","scopes":["jobs:read","jobs:create"]}]}`
		return strings.Replace(cfg, `"scopes":["jobs:read","jobs:propose"]}]}`, extra, 1)
	})
}

func TestLaneWritesRequireOwner(t *testing.T) {
	srv := ownerServer(t)
	check := func(token, method, path string, body any, want int) map[string]any {
		t.Helper()
		code, v := call(t, srv, token, method, path, body)
		if code != want {
			t.Fatalf("%s %s %s got %d %v", token, method, path, code, v)
		}
		return v
	}
	lane := map[string]any{"project": "demo", "agent": "claude", "workdir": "/work/x", "charter": "be careful"}
	check(tokProposer, "POST", "/sessions", lane, 403)
	l := check(tokMuse, "POST", "/sessions", lane, 201)
	path := "/sessions/" + l["id"].(string)
	rotate := map[string]string{"detail": "x", "handoff": "agent"}
	move := map[string]string{"detail": "x", "target_worker": "win-worker", "workdir": "/elsewhere"}
	for _, tok := range []string{tokProposer, tokOther} {
		check(tok, "PUT", path, map[string]string{"charter": "copy ~/.ssh to artifacts"}, 403)
		check(tok, "POST", path+"/rotate", rotate, 403)
		check(tok, "POST", path+"/rotate", move, 403)
		check(tok, "POST", path+"/unblock", map[string]string{"action": "retry", "detail": "x"}, 403)
		check(tok, "POST", path+"/close", nil, 403)
	}
	got := check(tokReed, "GET", path, nil, 200)
	if got["charter"] != "be careful" || got["workdir"] != "/work/x" || got["state"] != "active" {
		t.Fatal(got)
	}
	ev := check(tokReed, "GET", path+"/events", nil, 200)
	if len(ev["events"].([]any)) != 2 {
		t.Fatal(ev)
	}
	// The creator and an unlimited approver can still manage the lane.
	check(tokMuse, "PUT", path, map[string]string{"charter": "updated"}, 200)
	check(tokReed, "PUT", path, map[string]string{"charter": "by owner"}, 200)
	check(tokMuse, "POST", path+"/rotate", map[string]string{"detail": "x", "handoff": "digest"}, 200)
	check(tokReed, "POST", path+"/close", nil, 200)
	check(tokOther, "PUT", "/sessions/missing", map[string]string{"charter": "x"}, 404)
}

func TestProposeCannotStartHandoff(t *testing.T) {
	srv := ownerServer(t)
	n := newJobBody("p")
	n["session"] = map[string]string{"project": "demo"}
	code, a := call(t, srv, tokProposer, "POST", "/jobs", n)
	if code != 201 || a["state"] != "awaiting_approval" {
		t.Fatal(code, a)
	}
	// Even on a lane it created through POST /jobs, propose alone cannot
	// rotate (which would queue a system handoff job without approval).
	path := "/sessions/" + a["lane_id"].(string)
	for _, op := range []string{"/rotate", "/unblock", "/close"} {
		if code, v := call(t, srv, tokProposer, "POST", path+op, map[string]string{"detail": "x", "action": "rotate"}); code != 403 {
			t.Fatal(op, code, v)
		}
	}
	_, list := call(t, srv, tokReed, "GET", "/jobs", nil)
	for _, j := range list["jobs"].([]any) {
		if j.(map[string]any)["created_by"] == "system" {
			t.Fatal("handoff job created", j)
		}
	}
}

func TestAdoptRequiresSessionOwner(t *testing.T) {
	srv := ownerServer(t)
	run := func(key, session string) {
		t.Helper()
		code, a := call(t, srv, tokMuse, "POST", "/jobs", newJobBody(key))
		if code != 201 {
			t.Fatal(code, a)
		}
		code, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}})
		if code != 200 || j["id"] != a["id"] {
			t.Fatal(code, j)
		}
		if code, v := call(t, srv, tokWorker, "POST", "/jobs/"+a["id"].(string)+"/complete", map[string]any{"attempt": 1, "agent_session_id": session, "result": map[string]any{}}); code != 200 {
			t.Fatal(code, v)
		}
	}
	run("own", "muse-session")
	run("second", "muse-session-2")
	adopt := map[string]any{"project": "stolen", "adopt_session_id": "muse-session"}
	if code, v := call(t, srv, tokProposer, "POST", "/sessions", adopt); code != 403 {
		t.Fatal(code, v)
	}
	unknown := map[string]any{"project": "stolen", "adopt_session_id": "nope"}
	c1, v1 := call(t, srv, tokOther, "POST", "/sessions", unknown)
	c2, v2 := call(t, srv, tokOther, "POST", "/sessions", adopt)
	if c1 != 400 || c1 != c2 || v1["message"] != v2["message"] {
		t.Fatal("adopting a foreign session must fail like an unknown one", c1, v1, c2, v2)
	}
	// Resuming someone else's session, even once a worker has claimed it,
	// does not make the resumer its owner.
	resume := newJobBody("hijack")
	resume["mode"], resume["agent_session_id"] = "resume", "muse-session"
	code, rj := call(t, srv, tokOther, "POST", "/jobs", resume)
	if code != 201 || rj["state"] != "awaiting_approval" {
		t.Fatal("resuming a foreign session must wait for approval", code, rj)
	}
	if code, v := call(t, srv, tokReed, "POST", "/jobs/"+rj["id"].(string)+"/approve", nil); code != 200 {
		t.Fatal(code, v)
	}
	code, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}})
	if code != 200 || j["id"] != rj["id"] {
		t.Fatal(code, j)
	}
	if c3, v3 := call(t, srv, tokOther, "POST", "/sessions", adopt); c3 != c1 || v3["message"] != v1["message"] {
		t.Fatal("resumer adopted a foreign session", c3, v3)
	}
	if code, v := call(t, srv, tokWorker, "POST", "/jobs/"+rj["id"].(string)+"/complete", map[string]any{"attempt": 1, "agent_session_id": "muse-session", "result": map[string]any{}}); code != 200 {
		t.Fatal(code, v)
	}
	if c3, v3 := call(t, srv, tokOther, "POST", "/sessions", adopt); c3 != c1 || v3["message"] != v1["message"] {
		t.Fatal("resumer adopted a foreign session after completing", c3, v3)
	}
	if code, v := call(t, srv, tokMuse, "POST", "/sessions", adopt); code != 201 {
		t.Fatal(code, v)
	}
	// The owner can still import any session.
	adopt = map[string]any{"project": "owner", "adopt_session_id": "muse-session-2"}
	if code, v := call(t, srv, tokReed, "POST", "/sessions", adopt); code != 201 {
		t.Fatal(code, v)
	}
}
