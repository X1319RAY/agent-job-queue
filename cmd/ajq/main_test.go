package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain lets a test run the real main() in a child process: set
// AJQ_TEST_RUN_MAIN=1 and pass ajq's arguments after "--".
func TestMain(m *testing.M) {
	if os.Getenv("AJQ_TEST_RUN_MAIN") == "1" {
		for i, a := range os.Args {
			if a == "--" {
				os.Args = append([]string{"ajq"}, os.Args[i+1:]...)
				break
			}
		}
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runAjq runs ajq with args in a child process, without a token.
func runAjq(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "AJQ_TEST_RUN_MAIN=1", "AJQ_TOKEN=", "AJQ_TOKEN_FILE=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// withStdin runs fn with os.Stdin reading input.
func withStdin(t *testing.T, input string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old; r.Close() }()
	fn()
}

func TestTokenHashRejectsEmptyInput(t *testing.T) {
	for _, in := range []string{"", "  \n"} {
		withStdin(t, in, func() {
			if err := cmdToken([]string{"hash"}); err == nil {
				t.Errorf("token hash with input %q: want an error, got none", in)
			}
		})
	}
}

func TestTokenHashAcceptsToken(t *testing.T) {
	withStdin(t, "some-token\n", func() {
		if err := cmdToken([]string{"hash"}); err != nil {
			t.Fatalf("token hash: %v", err)
		}
	})
}

func TestJobWithoutSubcommandListsSubcommands(t *testing.T) {
	err := cmdJob(nil)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, sub := range []string{"submit", "list", "get", "events", "approve", "cancel"} {
		if !strings.Contains(err.Error(), sub) {
			t.Errorf("error %q does not name %q", err, sub)
		}
	}
}

func TestJobHelpNeedsNoToken(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "")
	t.Setenv("AJQ_TOKEN_FILE", "")
	for _, h := range []string{"-h", "--help", "help"} {
		if err := cmdJob([]string{h}); err != nil {
			t.Errorf("ajq job %s: %v", h, err)
		}
	}
}

func TestJobSubcommandHelpNeedsNoToken(t *testing.T) {
	for _, sub := range []string{"submit", "list"} {
		out, err := runAjq(t, "job", sub, "-h")
		if err != nil {
			t.Errorf("ajq job %s -h: %v\n%s", sub, err, out)
		}
		if !strings.Contains(out, "Usage") {
			t.Errorf("ajq job %s -h printed no usage:\n%s", sub, out)
		}
	}
}

// --target-worker aims the job at one worker without editing the JSON file.
func TestSubmitTargetWorkerFlag(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":"x"}`))
	}))
	defer srv.Close()
	t.Setenv("AJQ_URL", srv.URL)
	t.Setenv("AJQ_TOKEN", "dummy")
	t.Setenv("AJQ_TOKEN_FILE", "")
	file := filepath.Join(t.TempDir(), "job.json")
	if err := os.WriteFile(file, []byte(`{"idempotency_key":"k","prompt":"p"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdJob([]string{"submit", "-f", file, "--target-worker", "ubuntu-worker"}); err != nil {
		t.Fatal(err)
	}
	if got["target_worker"] != "ubuntu-worker" || got["prompt"] != "p" || got["ops"] != nil {
		t.Fatalf("sent %v", got)
	}
	if err := cmdJob([]string{"submit", "-f", file, "--push"}); err != nil {
		t.Fatal(err)
	}
	if ops, _ := got["ops"].([]any); len(ops) != 1 || ops[0] != "push" {
		t.Fatalf("--push sent %v", got)
	}
	if err := cmdJob([]string{"submit", "-f", file, "--commit"}); err != nil {
		t.Fatal(err)
	}
	if ops, _ := got["ops"].([]any); len(ops) != 1 || ops[0] != "commit" {
		t.Fatalf("--commit sent %v", got)
	}
	if err := cmdJob([]string{"submit", "-f", file, "--commit", "--network"}); err != nil {
		t.Fatal(err)
	}
	if ops, _ := got["ops"].([]any); len(ops) != 2 || ops[0] != "commit" || ops[1] != "network" {
		t.Fatalf("--commit --network sent %v", got)
	}
}

// ajq token new -h says what the command does and what to do with its output.
func TestTokenNewHelpExplainsCommand(t *testing.T) {
	out, err := runAjq(t, "token", "new", "-h")
	if err != nil && !strings.Contains(out, "Usage") {
		t.Fatalf("ajq token new -h: %v\n%s", err, out)
	}
	for _, want := range []string{"Usage: ajq token new", "Creates a new token", "sha256", "tokens file", "restart"} {
		if !strings.Contains(out, want) {
			t.Errorf("ajq token new -h does not mention %q:\n%s", want, out)
		}
	}
}

func TestSessionCommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sessions" {
			w.Write([]byte(`{"sessions":[{"id":"lane","project":"abc","agent":"claude","role":"main"}]}`))
			return
		}
		var b map[string]any
		if r.URL.Path != "/sessions/lane/rotate" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&b) != nil || b["detail"] != "changed" || b["handoff"] != "digest" {
			t.Errorf("unexpected request %v %v", r.URL, b)
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	t.Setenv("AJQ_URL", srv.URL)
	t.Setenv("AJQ_TOKEN", "dummy")
	if err := cmdSession([]string{"rotate", "abc/claude/main", "--reason", "changed", "--digest"}); err != nil {
		t.Fatal(err)
	}
}

func TestUnblockNeedsReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unblock without an operator-provided reason")
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	t.Setenv("AJQ_URL", srv.URL)
	t.Setenv("AJQ_TOKEN", "dummy")
	if err := cmdSession([]string{"unblock", "lane", "--action", "retry"}); err == nil {
		t.Fatal("missing reason accepted")
	}
}

func TestJobEventAndCreatorQueries(t *testing.T) {
	for _, tc := range []struct {
		args []string
		uri  string
	}{
		{[]string{"events", "--all", "--after", "123", "--type", "created,approved", "--limit", "8"}, "/events?after=123&limit=8&type=created%2Capproved"},
		{[]string{"events", "job-id"}, "/jobs/job-id/events"},
		{[]string{"list", "--created-by", "name+test", "--state", "queued"}, "/jobs?created_by=name%2Btest&state=queued"},
	} {
		t.Run(tc.uri, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != tc.uri {
					t.Errorf("request = %s %s, want GET %s", r.Method, r.URL.RequestURI(), tc.uri)
				}
				w.Write([]byte("{}"))
			}))
			defer srv.Close()
			t.Setenv("AJQ_URL", srv.URL)
			t.Setenv("AJQ_TOKEN", "dummy")
			if err := cmdJob(tc.args); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestJobEventsPreservesLargeCursor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"events":[{"id":9007199254740993}]}`))
	}))
	defer srv.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^$", "--", "job", "events", "--all")
	cmd.Env = append(os.Environ(), "AJQ_TEST_RUN_MAIN=1", "AJQ_URL="+srv.URL, "AJQ_TOKEN=dummy", "AJQ_TOKEN_FILE=")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"id": 9007199254740993`) {
		t.Fatalf("want exact cursor in CLI output, got %s (error %v)", out, err)
	}
}

func TestApproveFlags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Method != "POST" || r.URL.Path != "/jobs/id/approve" || json.NewDecoder(r.Body).Decode(&body) != nil || body["basis"] != "auto:rule" || body["reason"] != "checked inputs" {
			t.Error("wrong approval request")
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	t.Setenv("AJQ_URL", srv.URL)
	t.Setenv("AJQ_TOKEN", "dummy")
	for _, args := range [][]string{{"approve", "id", "--basis", "auto:rule", "--reason", "checked inputs"}, {"approve", "--basis", "auto:rule", "--reason", "checked inputs", "id"}} {
		if err := cmdJob(args); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTokenMigrate(t *testing.T) {
	dir := t.TempDir()
	in, out := filepath.Join(dir, "old.json"), filepath.Join(dir, "new.json")
	old := `{"tokens":[{"name":"reed","scopes":["jobs:approve"],"sha256":"` + strings.Repeat("a", 64) + `"}],"colors":{"reed":"#abcdef"}}`
	if err := os.WriteFile(in, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(name string) error {
		return cmdToken([]string{"migrate", "--in", in, "--out", out, "--unlimited", name})
	}
	if run("other") == nil {
		t.Fatal("implicit unlimited")
	}
	if err := run("reed"); err != nil {
		t.Fatal(err)
	}
	if run("reed") == nil {
		t.Fatal("overwrote output")
	}
	b, _ := os.ReadFile(in)
	if string(b) != old {
		t.Fatal("source changed")
	}
	b, _ = os.ReadFile(out)
	for _, part := range []string{`"version": 1`, `"approve_unlimited": true`, "#abcdef", strings.Repeat("a", 64)} {
		if !strings.Contains(string(b), part) {
			t.Error("migration lost field")
		}
	}
}
