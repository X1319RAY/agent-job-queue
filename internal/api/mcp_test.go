package api

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMCP(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.db")
	srv := testServerAt(t, file)
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const m = "test-mcp"
	for _, route := range []string{"GET /sessions", "GET /sessions/x", "GET /sessions/x/events", "POST /sessions", "PUT /sessions/x", "POST /sessions/x/rotate", "POST /sessions/x/unblock", "POST /sessions/x/close", "GET /events", "GET /workers", "GET /tokens", "GET /models", "GET /agents"} {
		method, path, _ := strings.Cut(route, " ")
		if c, _ := call(t, srv, m, method, path, nil); c != 403 {
			t.Errorf("%s: %d", route, c)
		}
	}
	_, who := call(t, srv, m, "GET", "/whoami", nil)
	if fmt.Sprint(who["restriction"]) != "map[profile:mcp version:1]" {
		t.Fatal(who)
	}
	_, who = call(t, srv, tokMuse, "GET", "/whoami", nil)
	if who["restriction"] != nil {
		t.Fatal(who)
	}
	for k, v := range map[string]any{"session": map[string]any{}, "mode": "resume", "agent_session_id": "x", "model": "", "review_agent": "x", "output_schema": nil} {
		b := newJobBody(k)
		b[k] = v
		if c, _ := call(t, srv, m, "POST", "/jobs", b); c != 400 {
			t.Errorf("%s: %d", k, c)
		}
	}
	bad := newJobBody("bad")
	bad["target_worker"] = "PRIVATE"
	if c, a := call(t, srv, m, "POST", "/jobs", bad); c != 400 || strings.Contains(fmt.Sprint(a), "PRIVATE") {
		t.Fatal("worker name in validation error", c)
	}
	for _, table := range []string{"jobs", "job_events", "session_lanes", "session_events"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal(table, n, err)
		}
	}
	b := newJobBody("shared")
	delete(b, "auto_review")
	b["prompt"] = "PRIVATE"
	b["expected_artifacts"] = []string{"PRIVATE"}
	c, j := call(t, srv, m, "POST", "/jobs", b)
	if c != 201 || j["state"] != "awaiting_approval" || j["prompt"] != nil {
		t.Fatal(c, j)
	}
	path := "/jobs/" + j["id"].(string)
	if c, _ := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}); c != 204 {
		t.Fatal(c)
	}
	for token, want := range map[string]int{m: 403, tokMuse: 404} {
		if c, _ := call(t, srv, token, "GET", path+"/events", nil); c != want {
			t.Fatal(c)
		}
	}
	if c, _ := call(t, srv, tokMuse, "GET", path, nil); c != 404 {
		t.Fatal(c)
	}
	if _, e := call(t, srv, tokMuse, "GET", "/events", nil); fmt.Sprint(e["events"]) != "[]" {
		t.Fatal(e)
	}
	if c, a := call(t, srv, tokReed, "POST", path+"/approve", map[string]any{"basis": "auto:PRIVATE", "reason": "PRIVATE"}); c != 200 || a["auto_review"] != false {
		t.Fatal(c, a)
	}
	if c, a := call(t, srv, tokMuse, "POST", "/jobs", b); c != 201 || a["id"] == j["id"] {
		t.Fatal(c, a)
	}
	_, other := call(t, srv, tokMuse, "GET", "/jobs", nil)
	if len(other["jobs"].([]any)) != 1 {
		t.Fatal(other)
	}
	foreign := other["jobs"].([]any)[0].(map[string]any)["id"].(string)
	if c, _ := call(t, srv, m, "GET", "/jobs/"+foreign, nil); c != 404 {
		t.Fatal(c)
	}
	if _, err := db.Exec(`INSERT INTO jobs(id,idempotency_key,request_key,parent_id,root_id,kind,agent,mode,permission,workdir,prompt,state,created_by,created_at,updated_at)
 SELECT 'child','child','child',id,id,'review',agent,mode,permission,workdir,prompt,'dead','system',created_at,updated_at FROM jobs WHERE id=?`, foreign); err != nil {
		t.Fatal(err)
	}
	if c, _ := call(t, srv, m, "GET", "/jobs/child", nil); c != 404 {
		t.Fatal(c)
	}
	for _, route := range []string{"GET " + path, "GET /jobs?limit=1", "POST /jobs"} {
		method, url, _ := strings.Cut(route, " ")
		c, a := call(t, srv, m, method, url, b)
		str := fmt.Sprint(a)
		if c != 200 || !strings.Contains(str, "approved_at") || strings.Contains(str, "PRIVATE") || strings.Contains(str, "reed") || strings.Contains(str, "/work") {
			t.Fatal(c, a)
		}
	}
	b["prompt"] = "different"
	if c, _ := call(t, srv, m, "POST", "/jobs", b); c != 409 {
		t.Fatal(c)
	}
}

func TestMCPPending(t *testing.T) {
	srv := newTestServer(t)
	results := make(chan int, 8)
	for i := range 8 {
		go func() {
			c, _ := call(t, srv, "test-mcp", "POST", "/jobs", newJobBody(fmt.Sprint(i)))
			results <- c
		}()
	}
	counts := map[int]int{}
	for range 8 {
		counts[<-results]++
	}
	if counts[201] != 1 || counts[429] != 7 {
		t.Fatal(counts)
	}
}

func TestMCPTerminalJobs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.db")
	srv := testServerAt(t, file)
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const m = "test-mcp"
	for _, op := range []string{"complete", "fail"} {
		b := newJobBody(op)
		b["prompt"] = "PRIVATE"
		b["workdir"] = "/work/PRIVATE"
		b["expected_artifacts"] = []string{"PRIVATE"}
		b["max_attempts"] = 1
		c, j := call(t, srv, m, "POST", "/jobs", b)
		if c != 201 {
			t.Fatal(c, j)
		}
		id := j["id"].(string)
		if c, _ := call(t, srv, tokReed, "POST", "/jobs/"+id+"/approve", map[string]any{"reason": "PRIVATE"}); c != 200 {
			t.Fatal(c)
		}
		// Simulate historical system children, which the profile cannot create.
		if _, err := db.Exec("INSERT INTO jobs(id,idempotency_key,request_key,parent_id,root_id,kind,agent,mode,permission,workdir,prompt,state,created_by,created_at,updated_at,result_json,error_message) SELECT ?,?,?,id,id,'review',agent,mode,permission,workdir,prompt,?,'system',created_at,updated_at,?,? FROM jobs WHERE id=?", op, op, op, map[string]string{"complete": "succeeded", "fail": "dead"}[op], `{"text":"PRIVATE"}`, "PRIVATE", id); err != nil {
			t.Fatal(err)
		}
		if c, a := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"claude"}}); c != 200 || a["id"] != id {
			t.Fatal(c, a)
		}
		result := map[string]any{"attempt": 1, "result": map[string]any{"text": "PRIVATE"}}
		if op == "fail" {
			result["error_class"] = "PRIVATE"
			result["error_message"] = "PRIVATE"
		}
		if c, a := call(t, srv, tokWorker, "POST", "/jobs/"+id+"/"+op, result); c != 200 {
			t.Fatal(c, a)
		}
		for _, route := range []string{"GET /jobs/" + op, "GET /jobs/" + id, "GET /jobs?include_reviews=true", "POST /jobs"} {
			method, url, _ := strings.Cut(route, " ")
			c, a := call(t, srv, m, method, url, b)
			str := fmt.Sprint(a)
			if c != 200 || strings.Contains(str, "PRIVATE") || strings.Contains(str, "reed") || strings.Contains(str, "win-worker") || !strings.Contains(str, id) {
				t.Fatal(route, c, a)
			}
			if url == "/jobs?include_reviews=true" && !strings.Contains(str, "id:"+op) {
				t.Fatal(a)
			}
		}
		if c, _ := call(t, srv, tokMuse, "GET", "/jobs/"+op, nil); c != 404 {
			t.Fatal(c)
		}
	}
}

func TestAgentReasonVisibility(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.db")
	srv := testServerAt(t, file)
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pausedUntil := time.Now().Add(time.Hour).UnixMilli()
	if _, err = db.Exec("INSERT INTO agent_status(agent,paused_until,reason,consecutive_limits,updated_at) VALUES('claude',?,'PRIVATE',1,1)", pausedUntil); err != nil {
		t.Fatal(err)
	}
	for tok, want := range map[string]bool{tokMuse: false, tokReed: true} {
		c, b := call(t, srv, tok, "GET", "/agents", nil)
		if c != 200 || !strings.Contains(fmt.Sprint(b), "claude") || strings.Contains(fmt.Sprint(b), "PRIVATE") != want {
			t.Error(c, b)
		}
	}
}

func TestUnsafeResumeID(t *testing.T) {
	srv := testServerAt(t, filepath.Join(t.TempDir(), "jobs.db"))
	b := newJobBody("unsafe")
	b["mode"] = "resume"
	b["agent_session_id"] = "--settings"
	if c, _ := call(t, srv, tokReed, "POST", "/jobs", b); c != 400 {
		t.Error(c)
	}
}
