package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestGatewayCLI(t *testing.T) {
	d := t.TempDir()
	cfg := d + "/config"
	b, e := os.ReadFile("../../examples/gateway.json")
	if e != nil {
		t.Fatal(e)
	}
	b = bytes.ReplaceAll(b, []byte("/etc/ajq-mcp/dots.token"), []byte("missing-test-token"))
	b = bytes.Replace(b, []byte(`"allowed_redirect_uris": []`), []byte(`"allowed_redirect_uris": ["https://claude.ai/api/mcp/auth_callback"]`), 1)
	if e = os.WriteFile(cfg, b, 0600); e != nil {
		t.Fatal(e)
	}
	var log bytes.Buffer
	run := func(args ...string) error {
		return gatewayCommand(append(args, "--db", d+"/db", "--config", cfg), &log)
	}
	must := func(args ...string) {
		t.Helper()
		if err := run(args...); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(key string, args ...string) string {
		path := d + "/" + key
		a := append([]string{"client", "new", "dots", "--out", path}, args...)
		must(a...)
		if run(a...) == nil {
			t.Fatal("overwrote credentials")
		}
		info, e := os.Stat(path)
		if e != nil || info.Mode().Perm() != 0600 {
			t.Fatal("permissions")
		}
		data, e := os.ReadFile(path)
		var v map[string]string
		if e != nil || json.Unmarshal(data, &v) != nil || v[key] == "" || v["client_id"] == "" {
			t.Fatal("credentials")
		}
		must("client", "list")
		if strings.Contains(log.String(), v[key]) || !strings.Contains(log.String(), v["client_id"]) {
			t.Fatal("unsafe or incomplete output")
		}
		return v["client_id"]
	}
	id := issue("client_secret", "--oauth-client")
	issue("connection_code", "--client-id", id)
	if run("client", "revoke", "dot") == nil {
		t.Fatal("unknown participant accepted")
	}
	must("client", "revoke", "dots")
	must("publish", "12345678-1234-4234-8234-123456789012", "--client", "dots", "--attempt", "2", "--from-file", cfg)
	db, e := sql.Open("sqlite", d+"/db")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var n int
	if e = db.QueryRow("select count(*) from publications where client='dots' and attempt=2 and not exists(select 1 from oauth_clients where connect is not null)").Scan(&n); e != nil || n != 1 {
		t.Fatal("publish/revoke", e)
	}
	must("client", "new", "dots", "--client-id", id, "--out", d+"/renewed")
	checkCode := func(want bool) {
		t.Helper()
		var present bool
		if err := db.QueryRow("SELECT connect IS NOT NULL FROM oauth_clients WHERE id=?", id).Scan(&present); err != nil || present != want {
			t.Fatalf("connection code present=%v, want %v, err=%v", present, want, err)
		}
	}
	checkCode(true)
	disabled := bytes.Replace(b, []byte(`"name": "dots"`), []byte(`"name":"dots","disabled":true`), 1)
	if err := os.WriteFile(cfg, disabled, 0600); err != nil {
		t.Fatal(err)
	}
	if run("client", "new", "dots", "--client-id", id, "--out", d+"/blocked") == nil {
		t.Fatal("disabled participant obtained a new code")
	}
	must("client", "revoke", "dots")
	checkCode(false)
	if err := os.WriteFile(cfg, b, 0600); err != nil {
		t.Fatal(err)
	}
	if run("serve") == nil {
		t.Fatal("missing upstream credentials")
	}
}
