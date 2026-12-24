package mcpgw

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMCP(t *testing.T) {
	const id = "01900000-0000-7000-8000-000000000001"
	const item = `{"id":"` + id + `","state":"succeeded","agent":"codex","permission":"read_only","result":{"text":"/PRIVATE"},"workdir":"/PRIVATE","error_class":"PRIVATE"}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/whoami":
			fmt.Fprint(w, who)
		case "/jobs/" + id:
			fmt.Fprint(w, item)
		case "/jobs":
			if r.Method == "POST" {
				fmt.Fprint(w, item)
			} else if r.URL.Query().Get("state") == "dead" {
				http.Error(w, "PRIVATE upstream", 503)
			} else {
				fmt.Fprint(w, `{"jobs":[`+item+`]}`)
			}
		default:
			if strings.HasPrefix(r.URL.Path, "/jobs/") {
				http.Error(w, "PRIVATE", 404)
			} else {
				w.WriteHeader(403)
			}
		}
	}))
	defer s.Close()
	p, d := fixture(t, s.URL)
	g, e := Open(t.Context(), p, d)
	if e != nil {
		t.Fatal(e)
	}
	defer g.Close()
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	subject := "one"
	scopes := []string{read, propose}
	h := g.Handler(func(_ context.Context, bearer string) (string, string, []string) {
		if bearer == "PRIVATE" {
			return "dots", subject, scopes
		}
		return "", "", nil
	})
	session, origin, version, token := "", "", "2025-11-25", "PRIVATE"
	send := func(method, body string, status int, want string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/mcp?PRIVATE=query", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			r.Header.Set("Mcp-Session-Id", session)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if version != "" {
			r.Header.Set("Mcp-Protocol-Version", version)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "PRIVATE") || status == 202 && w.Body.Len() != 0 {
			t.Fatalf("%d %s (want %d %s)", w.Code, w.Body, status, want)
		}
		return w
	}
	const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	send("GET", "", 405, "")
	origin = "https://bad.test"
	send("POST", initBody, 403, "")
	origin = ""
	version = "2025-06-18"
	send("POST", initBody, 400, "")
	version = ""
	token = ""
	if send("POST", initBody, 401, "").Header().Get("WWW-Authenticate") == "" {
		t.Fatal("challenge")
	}
	token = "PRIVATE"
	send("POST", strings.Replace(initBody, "2025-11-25", "2025-06-18", 1), 200, "2025-11-25")
	session = send("POST", initBody, 200, "2025-11-25").Header().Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("session")
	}
	version = "2025-11-25"
	for _, body := range []string{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","method":"notifications/other"}`, `{"jsonrpc":"2.0","id":1,"result":{}}`} {
		send("POST", body, 202, "")
	}
	const tools = `{"jsonrpc":"2.0","id":"a","method":"tools/list"}`
	subject = "two"
	send("POST", tools, 404, "")
	subject = "one"
	b := send("POST", tools, 200, "ajq_list_workspaces").Body.String()
	if strings.Count(b, "ajq_") != 4 || strings.Contains(b, "approve") || strings.Contains(b, "cancel") {
		t.Fatal(b)
	}
	call := func(name, args string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	}
	send("POST", call("ajq_approve_job", "{}"), 200, "-32602")
	scopes = []string{read}
	send("POST", call(create, input), 403, "")
	scopes = []string{read, propose}
	send("POST", call(list, `{"limit":0}`), 200, "validation")
	send("POST", call("ajq_list_workspaces", "{}"), 200, "workspaces")
	send("POST", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, 200, `"result":{}`)
	send("POST", `{`, 200, "-32700")
	send("POST", call(create, input), 200, `"published":false`)
	send("POST", call(list, `{"state":"dead"}`), 200, "upstream_unavailable")
	send("POST", call(list, `{"PRIVATE":true}`), 200, "validation")
	send("POST", call("ajq_get_job", `{"job_id":"01900000-0000-7000-8000-000000000002"}`), 200, "not_found")
	get := call("ajq_get_job", `{"job_id":"`+id+`"}`)
	if e = g.Publish(t.Context(), "elsewhere", id, 1, "PRIVATE"); e != nil {
		t.Fatal(e)
	}
	send("POST", get, 200, `"published":false`)
	if e = g.Publish(t.Context(), "dots", id, 2, strings.Repeat("字", 8001)); e != nil {
		t.Fatal(e)
	}
	for _, body := range []string{get, call(list, "{}")} {
		if strings.Count(send("POST", body, 200, `"truncated":true`).Body.String(), "字") != 8000 {
			t.Fatal("copy")
		}
	}
	g.clients["dots"].calls.remaining = 0
	g.clients["dots"].calls.last = time.Now()
	send("POST", call(list, "{}"), 200, "retry_after_seconds")
	if logs.Len() == 0 || strings.Contains(logs.String(), "PRIVATE") {
		t.Fatal("unsafe or missing logs")
	}
}
