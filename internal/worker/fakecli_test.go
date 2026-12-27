package worker

// A fake CLI for tests, using the "helper process" pattern: the test binary
// re-executes itself with AJQ_FAKE_CLI=1 and pretends to be claude or codex.
// This is the spec's "script that prints JSON and returns an exit code",
// written in Go so it runs unchanged on Windows.
//
// Behaviour is selected with FAKE_CLAUDE / FAKE_CODEX scenario names.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
)

// Supply test controls explicitly, independently of the worker environment.
type fakeAdapter struct{ adapter.Adapter }

func (a fakeAdapter) Build(r adapter.Run) (adapter.Command, error) {
	cmd, err := a.Adapter.Build(r)
	for _, k := range []string{"AJQ_FAKE_CLI", "FAKE_CHECK_ENV", "FAKE_ARGS_FILE", "FAKE_PID_FILE", "FAKE_ARTIFACTS", "FAKE_CLAUDE", "FAKE_CODEX", "FAKE_AGY_REVIEW_DIR", "FAKE_WORKDIR_WRITES", "FAKE_RESULT_TEXT"} {
		cmd.Env = append(cmd.Env, k+"="+os.Getenv(k))
	}
	cmd.Env = append(cmd.Env, "FAKE_DIR="+r.ArtifactDir)
	return cmd, err
}

func fakeCommand(cli string) []string {
	return []string{os.Args[0], "-test.run=^TestFakeCLI$", "--", cli}
}

func TestFakeCLI(t *testing.T) {
	if os.Getenv("AJQ_FAKE_CLI") != "1" {
		t.Skip("helper process only")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	if f := os.Getenv("FAKE_ARGS_FILE"); f != "" {
		b, _ := json.Marshal(args)
		_ = os.WriteFile(f, b, 0o600)
	}
	switch args[0] {
	case "agy":
		if len(args) == 2 && args[1] == "models" {
			wd, _ := os.Getwd()
			if os.Getenv("GEMINI_FORCE_FILE_STORAGE") != "true" || os.Getenv("HOME") != os.Getenv("FAKE_AGY_HOME") ||
				os.Getenv("AJQ_TOKEN") != "" || filepath.Base(wd) != "data" || os.Getenv("FAKE_AGY_MODELS") == "fail" {
				os.Exit(1)
			}
			fmt.Println("Available models:\n  gemini-helium-pro  (default)\n  gemini-helium-flash")
			os.Exit(0)
		}
		if os.Getenv("GEMINI_FORCE_FILE_STORAGE") != "true" || flagValue(args, "--mode") != "" {
			os.Exit(1)
		}
		if dir := os.Getenv("FAKE_AGY_REVIEW_DIR"); dir != "" {
			var settings struct {
				Permissions struct{ Allow []string }
			}
			rule := "read_file(" + filepath.ToSlash(filepath.Join(dir, "**")) + ")"
			if err := json.Unmarshal([]byte(flagValue(args, "--settings")), &settings); err != nil {
				os.Exit(1)
			}
			if !slices.Contains(settings.Permissions.Allow, rule) {
				fmt.Println(`{"status":"success","denied_actions":[{"action":"read_file"}]}`)
				os.Exit(0)
			}
			if _, err := os.ReadFile(filepath.Join(dir, "report.md")); err != nil {
				os.Exit(1)
			}
			fmt.Println(`{"status":"success","conversation_id":"conv","response":"{\"verdict\":\"approved\",\"severity\":\"none\",\"issues\":[]}" }`)
			os.Exit(0)
		}
		fmt.Println(`{"status":"success","conversation_id":"conv","response":"ok"}`)
		os.Exit(0)
	case "claude":
		if os.Getenv("FAKE_CHECK_ENV") == "1" && (os.Getenv("CODEX_HOME") != "test-home" || os.Getenv("PATH") == "" || os.Getenv("AJQ_TOKEN") != "" || os.Getenv("AJQ_JOB_ID") != "" || os.Getenv("OTHER_SECRET") != "") {
			os.Exit(98)
		}
		os.Exit(fakeClaude(args[1:]))
	case "codex":
		os.Exit(fakeCodex(args[1:]))
	case "leaf":
		_ = os.WriteFile(os.Getenv("FAKE_PID_FILE"), []byte(fmt.Sprint(os.Getpid())), 0o600)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(99)
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func writeArtifacts() {
	dir := os.Getenv("FAKE_DIR")
	for _, name := range strings.Fields(os.Getenv("FAKE_ARTIFACTS")) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("artifact "+name), 0o644)
	}
	// FAKE_WORKDIR_WRITES lists paths, relative to the working directory, that
	// the job writes outside its artifact directory.
	for _, name := range strings.Fields(os.Getenv("FAKE_WORKDIR_WRITES")) {
		p := filepath.FromSlash(name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("written by job"), 0o644)
	}
}

// sleepWithGrandchild starts a long-running grandchild, then sleeps, so tests
// can check that the whole process tree is killed.
func sleepWithGrandchild() int {
	c := exec.Command(os.Args[0], "-test.run=^TestFakeCLI$", "--", "leaf")
	c.Env = os.Environ()
	_ = c.Start()
	time.Sleep(time.Minute)
	return 0
}

func fakeClaude(args []string) int {
	session := flagValue(args, "--session-id")
	if session == "" {
		session = flagValue(args, "--resume")
	}
	emit := func(isError bool, result string) {
		b, _ := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": isError,
			"result": result, "session_id": session, "num_turns": 1, "total_cost_usd": 0.0})
		fmt.Println(string(b))
	}
	switch os.Getenv("FAKE_CLAUDE") {
	case "missing":
		fmt.Fprintln(os.Stderr, "No conversation found")
		return 1
	case "signal":
		emit(false, "done\n"+`AJQ-SESSION-ROTATE: {"reason":"context_bloat","detail":"too long"}`)
		return 0
	case "handoff":
		emit(false, `{"purpose":"purpose from old session","decisions":[],"artifacts":[],"open_tasks":[],"constraints":[],"notes":""}`)
		return 0
	case "ok":
		writeArtifacts()
		text := "done"
		if t := os.Getenv("FAKE_RESULT_TEXT"); t != "" {
			text = t
		}
		emit(false, text)
		return 0
	case "is_error":
		emit(true, "API Error: 529 overloaded")
		return 0
	case "permission_denied":
		b, _ := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": true,
			"api_error_status": 403, "result": "API access forbidden", "session_id": session,
			"permission_denials": []any{map[string]any{"tool_name": "Bash", "tool_use_id": "t1", "tool_input": map[string]any{"command": "git push"}}}})
		fmt.Println(string(b))
		return 0
	case "max_turns_with_denial":
		fmt.Printf("{\"type\":\"result\",\"subtype\":\"error_max_turns\",\"is_error\":true,\"session_id\":%q,\"permission_denials\":[{\"tool_name\":\"Bash\"}]}\n", session)
		return 1
	case "exit1":
		fmt.Fprintln(os.Stderr, "boom")
		return 1
	case "write_then_exit1":
		writeArtifacts()
		fmt.Fprintln(os.Stderr, "boom")
		return 1
	case "rate_limit":
		fmt.Fprintln(os.Stderr, "Claude AI usage limit reached")
		return 1
	case "sleep":
		writeArtifacts()
		return sleepWithGrandchild()
	case "review_approved":
		emit(false, "```json\n{\"verdict\":\"approved\",\"severity\":\"none\",\"issues\":[]}\n```")
		return 0
	case "bad_json_output":
		emit(false, `{"verdict":"maybe"}`)
		return 0
	}
	return 98
}

func fakeCodex(args []string) int {
	out := flagValue(args, "-o")
	_, _ = io.ReadAll(os.Stdin)
	session := "thread-fake-1"
	if len(args) > 1 && args[0] == "exec" && args[1] == "resume" {
		session = args[len(args)-2]
	}
	events := func(evs ...string) {
		fmt.Printf("{\"type\":\"thread.started\",\"thread_id\":%q}\n", session)
		for _, e := range evs {
			fmt.Println(e)
		}
	}
	switch os.Getenv("FAKE_CODEX") {
	case "rate_limit_reset":
		fmt.Fprintf(os.Stderr, "Usage limit reached. Try again at %s.\n", os.Getenv("FAKE_RESULT_TEXT"))
		return 1
	case "ok":
		writeArtifacts()
		_ = os.WriteFile(out, []byte("done"), 0o644)
		events(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)
		return 0
	case "review_approved":
		_ = os.WriteFile(out, []byte(`{"verdict":"approved","severity":"none","issues":[]}`), 0o644)
		events(`{"type":"turn.completed"}`)
		return 0
	case "review_changes":
		_ = os.WriteFile(out, []byte(`{"verdict":"changes_requested","severity":"minor","issues":[{"id":"typo","title":"Fix typo","detail":"line 1"}]}`), 0o644)
		events(`{"type":"turn.completed"}`)
		return 0
	case "turn_failed":
		events(`{"type":"turn.failed","error":{"message":"model refused"}}`)
		return 1
	}
	return 98
}
