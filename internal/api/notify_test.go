package api

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/notify"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func TestNotifySettingsAPI(t *testing.T) {
	dir := t.TempDir()
	ts, err := auth.Parse([]byte(`{"version":1,"tokens":[
		{"name":"owner","sha256":"` + auth.HashToken("test-owner") + `","scopes":["jobs:read","tokens:write"]},
		{"name":"muse","role":"orchestrator","sha256":"` + auth.HashToken(tokMuse) + `","scopes":["jobs:read","jobs:create"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "jobs.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	settings, err := notify.Load(filepath.Join(dir, "notify.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewWithNotify(st, ts, nil, settings))
	defer srv.Close()

	if code, _ := call(t, srv, tokMuse, "GET", "/notify", nil); code != 403 {
		t.Fatalf("orchestrator GET /notify: %d", code)
	}
	if code, _ := call(t, srv, tokMuse, "PUT", "/notify", map[string]any{"kind": "discord", "url": discordURL}); code != 403 {
		t.Fatalf("orchestrator PUT /notify: %d", code)
	}
	if code, v := call(t, srv, "test-owner", "GET", "/notify", nil); code != 200 || v["configured"] != false {
		t.Fatalf("GET before setting: %d %v", code, v)
	}
	if code, _ := call(t, srv, "test-owner", "PUT", "/notify", map[string]any{"kind": "discord", "url": "https://evil.example/x"}); code != 400 {
		t.Fatalf("bad url: %d", code)
	}
	code, v := call(t, srv, "test-owner", "PUT", "/notify", map[string]any{"kind": "discord", "url": discordURL, "ui_url": "https://ajq.example/ui/"})
	b, _ := json.Marshal(v)
	if code != 200 || v["configured"] != true || strings.Contains(string(b), "secretpart") {
		t.Fatalf("PUT: %d %s", code, b)
	}
	if code, v := call(t, srv, "test-owner", "GET", "/notify", nil); code != 200 || strings.Contains(jsonString(v), "secretpart") || v["url_hint"] == nil {
		t.Fatalf("GET after setting: %d %v", code, v)
	}
	if code, v := call(t, srv, "test-owner", "PUT", "/notify", map[string]any{"kind": "", "url": ""}); code != 200 || v["configured"] != false {
		t.Fatalf("turn off: %d %v", code, v)
	}
	if code, _ := call(t, srv, "test-owner", "POST", "/notify/test", nil); code != 409 {
		t.Fatalf("test while off: %d", code)
	}
	// Without a settings file the routes answer 404.
	plain := httptest.NewServer(New(st, ts, nil))
	defer plain.Close()
	if code, _ := call(t, plain, "test-owner", "GET", "/notify", nil); code != 404 {
		t.Fatalf("no settings: %d", code)
	}
}

const discordURL = "https://discord.com/api/webhooks/42/secretpart_abcd"

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }
