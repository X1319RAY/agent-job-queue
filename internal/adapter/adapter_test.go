package adapter

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func job(perm, mode string) store.Job {
	return store.Job{ID: "j1", Kind: store.KindProduce, Agent: "claude", Mode: mode, Permission: perm,
		Workdir: "/work/demo", Prompt: "do it", AgentSessionID: "sess-1", Attempt: 1}
}

func argAfter(args []string, flag string) (string, bool) {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

func TestClaudeNewWorkspaceWrite(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	cmd, err := c.Build(Run{Job: job(store.PermWorkspaceWrite, store.ModeNew), Prompt: "P", SessionID: "uuid-1", ArtifactDir: "/art"})
	if err != nil {
		t.Fatal(err)
	}
	a := cmd.Args
	if a[0] != "claude" || a[1] != "-p" || a[2] != "P" {
		t.Fatalf("args = %q", a)
	}
	if v, _ := argAfter(a, "--output-format"); v != "json" {
		t.Fatalf("output format %q", v)
	}
	if v, _ := argAfter(a, "--session-id"); v != "uuid-1" {
		t.Fatalf("session id %q", v)
	}
	if v, _ := argAfter(a, "--permission-mode"); v != "acceptEdits" {
		t.Fatalf("permission mode %q", v)
	}
	if v, _ := argAfter(a, "--allowedTools"); !strings.Contains(v, "Edit") {
		t.Fatalf("write job must allow Edit: %q", v)
	}
	if v, _ := argAfter(a, "--add-dir"); v != "/art" {
		t.Fatalf("add-dir %q", v)
	}
	if _, ok := argAfter(a, "--max-turns"); !ok {
		t.Fatalf("missing --max-turns")
	}
	if cmd.Dir != "/work/demo" {
		t.Fatalf("dir %q", cmd.Dir)
	}
	if err := CheckForbidden(a); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeReadOnlyStripsEditTools(t *testing.T) {
	c := NewClaude(ClaudeConfig{Tools: map[string][]string{
		store.PermReadOnly: {"Read", "Edit", "Bash(rm:*)", "Grep"}, // misconfigured on purpose
	}})
	cmd, err := c.Build(Run{Job: job(store.PermReadOnly, store.ModeNew), Prompt: "P", SessionID: "u"})
	if err != nil {
		t.Fatal(err)
	}
	allowed, _ := argAfter(cmd.Args, "--allowedTools")
	if allowed != "Read,Grep" {
		t.Fatalf("allowedTools = %q", allowed)
	}
	if v, _ := argAfter(cmd.Args, "--disallowedTools"); !strings.Contains(v, "Edit") || !strings.Contains(v, "Bash") {
		t.Fatalf("disallowedTools = %q", v)
	}
	if slices.Contains(cmd.Args, "--add-dir") {
		t.Fatalf("read-only job must not get a writable dir")
	}
}

// A subagent could edit on behalf of a read-only job (open-questions U13), so
// the subagent tools are stripped and disallowed like the edit tools.
func TestClaudeReadOnlyStripsSubagentTools(t *testing.T) {
	c := NewClaude(ClaudeConfig{Tools: map[string][]string{
		store.PermReadOnly: {"Read", "Agent", "Task", "Grep"}, // misconfigured on purpose
	}})
	cmd, err := c.Build(Run{Job: job(store.PermReadOnly, store.ModeNew), Prompt: "P", SessionID: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if allowed, _ := argAfter(cmd.Args, "--allowedTools"); allowed != "Read,Grep" {
		t.Fatalf("allowedTools = %q", allowed)
	}
	v, _ := argAfter(cmd.Args, "--disallowedTools")
	for _, tool := range []string{"Agent", "Task"} {
		if !slices.Contains(strings.Split(v, ","), tool) {
			t.Fatalf("disallowedTools = %q, want %s", v, tool)
		}
	}
}

func TestClaudeResume(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	cmd, _ := c.Build(Run{Job: job(store.PermWorkspaceWrite, store.ModeResume), Prompt: "P", SessionID: "sess-1"})
	if v, _ := argAfter(cmd.Args, "--resume"); v != "sess-1" {
		t.Fatalf("resume %q", v)
	}
	if slices.Contains(cmd.Args, "--session-id") {
		t.Fatalf("resume must not pass --session-id")
	}
}

func TestClaudeRejectsDangerousExtraArgs(t *testing.T) {
	c := NewClaude(ClaudeConfig{ExtraArgs: []string{"--dangerously-skip-permissions"}})
	cmd, _ := c.Build(Run{Job: job(store.PermWorkspaceWrite, store.ModeNew), Prompt: "P", SessionID: "u"})
	if err := CheckForbidden(cmd.Args); err == nil {
		t.Fatalf("forbidden flag not detected")
	}
}

func TestClaudeParse(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	r := Run{Job: job(store.PermReadOnly, store.ModeNew)}
	ok := c.Parse(r, 0, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"hi","session_id":"s1","num_turns":2}`), nil, nil)
	if !ok.OK || ok.Text != "hi" || ok.SessionID != "s1" {
		t.Fatalf("ok case: %+v", ok)
	}
	// subtype "success" with is_error=true must fail.
	bad := c.Parse(r, 0, []byte(`{"type":"result","subtype":"success","is_error":true,"result":"API Error: 500","session_id":"s1"}`), nil, nil)
	if bad.OK || bad.ErrorClass != "agent_error" {
		t.Fatalf("is_error case: %+v", bad)
	}
	exit := c.Parse(r, 1, []byte(`{"type":"result","is_error":false,"result":"x"}`), []byte("boom"), nil)
	if exit.OK || exit.ErrorClass != "nonzero_exit" {
		t.Fatalf("exit case: %+v", exit)
	}
	garbage := c.Parse(r, 0, []byte(`not json`), nil, nil)
	if garbage.OK || garbage.ErrorClass != "bad_output" {
		t.Fatalf("garbage case: %+v", garbage)
	}
	limit := c.Parse(r, 1, nil, []byte("Claude AI usage limit reached|1766300000"), nil)
	if limit.OK || limit.ErrorClass != store.ErrClassRateLimited {
		t.Fatalf("rate limit case: %+v", limit)
	}
}

// Tool refusals are diagnostic history. Only a terminal permission error
// should suppress retries.
func TestClaudeParsePermissionDenials(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	r := Run{Job: job(store.PermReadOnly, store.ModeNew)}
	denials := `"permission_denials":[{"tool_name":"Bash","tool_use_id":"t1","tool_input":{"command":"git push"}}]`
	failed := c.Parse(r, 0, []byte(`{"type":"result","subtype":"success","is_error":true,"api_error_status":403,"result":"API access forbidden","session_id":"s1",`+denials+`}`), nil, nil)
	if failed.OK || failed.ErrorClass != store.ErrClassPermissionDenied || !strings.Contains(failed.Message, "403") {
		t.Fatalf("failed with denials: %+v", failed)
	}
	if d, ok := failed.Details["permission_denials"].([]any); !ok || len(d) != 1 {
		t.Fatalf("details: %+v", failed.Details)
	}
	exit := c.Parse(r, 1, []byte(`{"type":"result","is_error":true,"result":"x",`+denials+`}`), []byte("boom"), nil)
	if exit.OK || exit.ErrorClass != "nonzero_exit" {
		t.Fatalf("nonzero exit with denials: %+v", exit)
	}
	for _, subtype := range []string{"success", "error_max_turns", "error_during_execution"} {
		failed := c.Parse(r, 0, []byte(`{"type":"result","subtype":"`+subtype+`","is_error":true,"result":"Permission denied",`+denials+`}`), nil, nil)
		if failed.OK || failed.ErrorClass != "agent_error" || failed.Details["permission_denials"] == nil {
			t.Errorf("%s with denials: %+v", subtype, failed)
		}
	}

	// Only the final result can report the terminal API status.
	stream := c.Parse(r, 1, []byte(`{"type":"result","subtype":"success","is_error":true}
{"type":"system","api_error_status":403}`), nil, nil)
	if stream.ErrorClass != "nonzero_exit" {
		t.Fatalf("403 outside final result: %+v", stream)
	}

	// A usage limit wins: the run stopped because of the limit.
	limit := c.Parse(r, 1, []byte(`{"type":"result","subtype":"success","is_error":true,"api_error_status":403,"result":"x",`+denials+`}`), []byte("Claude AI usage limit reached|1766300000"), nil)
	if limit.ErrorClass != store.ErrClassRateLimited {
		t.Fatalf("rate limit with denials: %+v", limit)
	}
	ok := c.Parse(r, 0, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"s1",`+denials+`}`), nil, nil)
	if !ok.OK || ok.Details["permission_denials"] == nil {
		t.Fatalf("success with denials: %+v", ok)
	}
	empty := c.Parse(r, 0, []byte(`{"type":"result","is_error":true,"result":"x","permission_denials":[]}`), nil, nil)
	if empty.ErrorClass != "agent_error" {
		t.Fatalf("empty denials: %+v", empty)
	}
}

func TestCodexNew(t *testing.T) {
	c := NewCodex(CodexConfig{})
	j := job(store.PermReadOnly, store.ModeNew)
	j.Agent = "codex"
	cmd, err := c.Build(Run{Job: j, Prompt: "P", OutputFile: "/tmp/out.txt", SchemaFile: "/tmp/s.json"})
	if err != nil {
		t.Fatal(err)
	}
	a := cmd.Args
	if a[0] != "codex" || a[1] != "exec" || !slices.Contains(a, "--json") {
		t.Fatalf("args = %q", a)
	}
	if v, _ := argAfter(a, "--sandbox"); v != "read-only" {
		t.Fatalf("sandbox %q", v)
	}
	if v, _ := argAfter(a, "-C"); v != "/work/demo" {
		t.Fatalf("-C %q", v)
	}
	if v, _ := argAfter(a, "-o"); v != "/tmp/out.txt" {
		t.Fatalf("-o %q", v)
	}
	if v, _ := argAfter(a, "--output-schema"); v != "/tmp/s.json" {
		t.Fatalf("schema %q", v)
	}
	if a[len(a)-1] != "-" || cmd.Stdin != "P" {
		t.Fatalf("prompt must go through stdin: last=%q stdin=%q", a[len(a)-1], cmd.Stdin)
	}
	if err := CheckForbidden(a); err != nil {
		t.Fatal(err)
	}
}

func TestCodexResumeUsesConfigForSandbox(t *testing.T) {
	c := NewCodex(CodexConfig{})
	j := job(store.PermWorkspaceWrite, store.ModeResume)
	j.Agent = "codex"
	cmd, _ := c.Build(Run{Job: j, Prompt: "P", OutputFile: "/o", ArtifactDir: "/art"})
	a := cmd.Args
	if a[1] != "exec" || a[2] != "resume" {
		t.Fatalf("args = %q", a)
	}
	// `codex exec resume` (0.166) has no --sandbox or -C flag.
	if slices.Contains(a, "--sandbox") || slices.Contains(a, "-C") {
		t.Fatalf("resume must not pass --sandbox/-C: %q", a)
	}
	if !slices.Contains(a, `sandbox_mode="workspace-write"`) {
		t.Fatalf("sandbox via -c missing: %q", a)
	}
	if a[len(a)-2] != "sess-1" || a[len(a)-1] != "-" {
		t.Fatalf("session id / stdin marker: %q", a)
	}
	if cmd.Dir != "/work/demo" {
		t.Fatalf("dir %q", cmd.Dir)
	}
}

func TestCodexParse(t *testing.T) {
	c := NewCodex(CodexConfig{})
	r := Run{Job: job(store.PermReadOnly, store.ModeNew)}
	ok := c.Parse(r, 0, []byte(`{"type":"thread.started","thread_id":"t-1"}
{"type":"turn.started"}
{"type":"turn.completed","usage":{"input_tokens":1}}
`), nil, []byte("final answer\n"))
	if !ok.OK || ok.SessionID != "t-1" || ok.Text != "final answer" {
		t.Fatalf("ok case: %+v", ok)
	}
	failed := c.Parse(r, 0, []byte(`{"type":"thread.started","thread_id":"t-1"}
{"type":"turn.failed","error":{"message":"model error"}}
`), nil, nil)
	if failed.OK || failed.ErrorClass != "agent_error" || !strings.Contains(failed.Message, "model error") {
		t.Fatalf("turn.failed case: %+v", failed)
	}
	errEv := c.Parse(r, 0, []byte(`{"type":"turn.completed"}
{"type":"error","message":"stream disconnected"}
`), nil, nil)
	if errEv.OK {
		t.Fatalf("error event must fail: %+v", errEv)
	}
	noTurn := c.Parse(r, 0, []byte(`{"type":"thread.started","thread_id":"t"}`), nil, nil)
	if noTurn.OK {
		t.Fatalf("missing turn.completed must fail")
	}
	limit := c.Parse(r, 1, []byte(`{"type":"error","message":"You've hit your usage limit."}`), nil, nil)
	if limit.ErrorClass != store.ErrClassRateLimited {
		t.Fatalf("rate limit: %+v", limit)
	}
}

func TestCheckForbidden(t *testing.T) {
	bad := [][]string{
		{"-c=sandbox_mode=danger-full-access"},
		{"--config=sandbox_mode=danger-full-access"},
		{"-csandbox_mode=danger-full-access"},
		{"-sdanger-full-access"},
		{"-s=danger-full-access"},
		{"claude", "--dangerously-skip-permissions"},
		{"claude", "--permission-mode", "bypassPermissions"},
		{"claude", "--permission-mode=bypassPermissions"},
		{"codex", "exec", "--dangerously-bypass-approvals-and-sandbox"},
		{"codex", "exec", "--full-auto"},
		{"codex", "exec", "--sandbox", "danger-full-access"},
		{"codex", "exec", "-c", `sandbox_mode="danger-full-access"`},
	}
	for _, a := range bad {
		if err := CheckForbidden(a); err == nil {
			t.Errorf("not rejected: %q", a)
		}
	}
	if err := CheckForbidden([]string{"claude", "-p", "please explain --full-auto in docs"}); err != nil {
		t.Errorf("prompt text must not trigger: %v", err)
	}
}

func TestExtractJSON(t *testing.T) {
	for _, in := range []string{
		`{"a":1}`,
		"```json\n{\"a\":1}\n```",
		"Here you go:\n{\"a\":1}\nThanks",
	} {
		v, err := ExtractJSON(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		var m map[string]int
		if err := json.Unmarshal(v, &m); err != nil || m["a"] != 1 {
			t.Fatalf("%q -> %s", in, v)
		}
	}
	if _, err := ExtractJSON("no json here"); err == nil {
		t.Fatalf("expected error")
	}
}

func TestModelNewAndResume(t *testing.T) {
	for _, a := range []Adapter{NewClaude(ClaudeConfig{}), NewCodex(CodexConfig{})} {
		for _, mode := range []string{store.ModeNew, store.ModeResume} {
			r := Run{Job: job(store.PermReadOnly, mode), SessionID: "session", OutputFile: "out"}
			for _, model := range []string{"", "chosen"} {
				r.Job.ResolvedModel = model
				cmd, err := a.Build(r)
				got, found := argAfter(cmd.Args, "--model")
				if err != nil || got != model || found != (model != "") {
					t.Errorf("%T %s %q: %v %v", a, mode, model, cmd.Args, err)
				}
			}
		}
	}
}

func TestReportedModel(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	if got := c.Parse(Run{}, 0, []byte(`{"type":"result","modelUsage":{"actual":{}}}`), nil, nil); got.Model != "actual" {
		t.Fatal(got)
	}
	if got := c.Parse(Run{}, 0, []byte(`{"type":"result","modelUsage":{"a":{},"b":{}}}`), nil, nil); got.Model != "" {
		t.Fatal(got)
	}
	if got := NewCodex(CodexConfig{}).Parse(Run{}, 0, []byte(`{"type":"turn.completed","model":"actual"}`), nil, nil); got.Model != "actual" {
		t.Fatal(got)
	}
}

func TestUnsafeSession(t *testing.T) {
	for _, a := range []Adapter{NewClaude(ClaudeConfig{}), NewCodex(CodexConfig{}), NewAgy(nil)} {
		for _, id := range []string{"--settings", "a b", "a/b", strings.Repeat("a", 129)} {
			j := job(store.PermReadOnly, store.ModeResume)
			j.AgentSessionID = id
			if _, err := a.Build(Run{Job: j, OutputFile: "out"}); err == nil {
				t.Errorf("%T accepted %q", a, id)
			}
		}
	}
}

// The model's own answer must never decide rate_limited (M-4): a failing job
// that merely mentions a limit would otherwise retry for free and pause the agent.
func TestRateLimitIgnoresModelText(t *testing.T) {
	r := Run{Job: job(store.PermReadOnly, store.ModeNew)}
	c := NewClaude(ClaudeConfig{})
	for _, tc := range []struct {
		exit   int
		stdout string
	}{
		{1, `{"type":"result","is_error":false,"result":"rate limit exceeded (HTTP 429)"}`},
		{0, `{"type":"result","subtype":"success","is_error":true,"result":"You've hit your usage limit. 429"}`},
	} {
		if got := c.Parse(r, tc.exit, []byte(tc.stdout), nil, nil); got.OK || got.ErrorClass == store.ErrClassRateLimited {
			t.Fatalf("claude %s: %+v", tc.stdout, got)
		}
	}
	a := NewAgy(nil)
	for _, exit := range []int{0, 1} {
		got := a.Parse(r, exit, []byte(`{"status":"ERROR","response":"rate limit exceeded 429","error":"tool failed"}`), nil, nil)
		if got.OK || got.ErrorClass == store.ErrClassRateLimited {
			t.Fatalf("agy exit %d: %+v", exit, got)
		}
	}
	if got := a.Parse(r, 1, []byte(`{"status":"ERROR","error":"quota exceeded"}`), nil, nil); got.ErrorClass != store.ErrClassRateLimited {
		t.Fatalf("agy CLI error must still count: %+v", got)
	}
}
