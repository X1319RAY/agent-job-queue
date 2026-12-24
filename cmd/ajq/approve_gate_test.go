//go:build linux

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestApproveGate(t *testing.T) {
	const id = "01a2a90c-e7ef-797c-a904-c1fe007faee0"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer dummy-approver" {
			t.Error("gate did not use the fixed credential")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /events?after=9007199254740993&limit=50&type=created%2Capproved%2Ccancelled",
			"GET /jobs?created_by=mcp-test&root_id=" + id + "&state=queued",
			"GET /jobs/" + id, "GET /jobs/" + id + "/events":
		case "POST /jobs/" + id + "/approve":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["basis"] != "auto:readonly-v1" || body["reason"] != "確認済み checked inputs" {
				t.Errorf("unexpected approval body: %v", body)
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		w.Write([]byte("{}"))
	}))
	defer server.Close()

	dir := t.TempDir()
	gate := filepath.Join(dir, "gate")
	cli := filepath.Join(dir, "ajq")
	token := filepath.Join(dir, "dummy.token")
	source, err := os.ReadFile("../../scripts/ajq-approve-gate")
	if err != nil {
		t.Fatal(err)
	}
	configured := strings.NewReplacer("/usr/local/bin/ajq", cli, "http://127.0.0.1:8080", server.URL,
		"/etc/ajq/muse-approver.token", token).Replace(string(source))
	for path, body := range map[string]string{
		gate:  configured,
		cli:   "#!/bin/sh\nAJQ_TEST_RUN_MAIN=1 exec '" + os.Args[0] + "' -test.run='^$' -- \"$@\"\n",
		token: "dummy-approver\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(command string) ([]byte, error) {
		cmd := exec.Command(gate)
		cmd.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND="+command, "AJQ_TOKEN=dummy-wrong",
			"AJQ_URL=http://127.0.0.1:1", "AJQ_TOKEN_FILE=/nonexistent", "PATH=/nonexistent")
		return cmd.CombinedOutput()
	}
	for _, command := range []string{
		"events --all --after 9007199254740993 --type created,approved,cancelled --limit 50",
		"list --root " + id + " --created-by mcp-test --state queued",
		"get " + id, "events " + id,
		"approve " + id + " --basis auto:readonly-v1 --reason 確認済み checked inputs",
	} {
		if out, err := run("ajq job " + command); err != nil {
			t.Fatalf("%s: %v %s", command, err, out)
		}
	}
	for _, command := range []string{
		"", "cat /etc/passwd", "sh", "ajq server", "ajq job submit", "ajq job cancel " + id,
		"ajq job list --token-file other", "ajq job list; sh", "ajq job list $(id)",
		"ajq job list\nsh", "ajq job list --state queued --state dead",
		"ajq job get ../events", "ajq job get " + id + " extra", "ajq job events --all " + id,
		"ajq job events --all --after 01", "ajq job events --all --after 9223372036854775808",
		"ajq job events --all --type created,created", "ajq job events --all --limit 1001",
		"ajq job approve " + id + " --basis manual --reason checked",
		"ajq job approve " + id + " --basis auto:rule --reason $(id)",
		"ajq job approve " + id + " --basis auto:rule --reason checked; sh",
		"ajq job approve " + id + " --basis auto:rule --reason checked --token-file other",
	} {
		out, err := run(command)
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
			t.Errorf("expected rejection for %q, got %v: %s", command, err, out)
		}
	}
	if got := requests.Load(); got != 5 {
		t.Errorf("got %d requests, want 5", got)
	}
}
