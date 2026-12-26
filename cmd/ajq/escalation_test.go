package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEscalationCommands(t *testing.T) {
	var method, path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, body = r.Method, r.URL.RequestURI(), nil
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	t.Setenv("AJQ_URL", srv.URL)
	t.Setenv("AJQ_TOKEN", "dummy")
	t.Setenv("AJQ_TOKEN_FILE", "")

	if err := cmdEscalation([]string{"list", "--state", "open", "--forwarded", "false", "--after", "7"}); err != nil {
		t.Fatal(err)
	}
	if method != "GET" || path != "/escalations?after=7&forwarded=false&state=open" {
		t.Fatalf("list sent %s %s", method, path)
	}
	if err := cmdEscalation([]string{"resolve", "12", "--action", "forward", "--note", "needs the user"}); err != nil {
		t.Fatal(err)
	}
	if method != "POST" || path != "/escalations/12/resolve" || body["action"] != "forward" || body["note"] != "needs the user" {
		t.Fatalf("resolve sent %s %s %v", method, path, body)
	}
	for _, bad := range [][]string{nil, {"resolve"}, {"resolve", "12"}, {"bogus"}, {"list", "extra"}} {
		if err := cmdEscalation(bad); err == nil && bad != nil {
			t.Fatalf("%v: want an error", bad)
		}
	}
}
