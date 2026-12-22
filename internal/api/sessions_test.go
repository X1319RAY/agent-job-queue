package api

import (
	"encoding/json"
	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
	"net/http/httptest"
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
	check(tokMuse, "PUT", path, map[string]string{"charter": "new"}, 200)
	check(tokMuse, "POST", path+"/rotate", map[string]string{"detail": "new task"}, 200)
	check(tokMuse, "POST", path+"/close", nil, 409)
	check(tokReed, "POST", "/jobs/"+a["id"].(string)+"/cancel", nil, 200)
	check(tokMuse, "POST", path+"/close", nil, 200)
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
	code, l := call(t, srv, tokMuse, "POST", "/sessions", n)
	if code != 201 {
		t.Fatal(code, l)
	}
	if code, _ = call(t, srv, tokMuse, "POST", "/sessions", n); code != 200 {
		t.Fatal(code)
	}
	n["workdir"] = "/wrong"
	if code, _ = call(t, srv, tokMuse, "POST", "/sessions", n); code != 409 {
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
