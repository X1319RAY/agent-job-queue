package adapter

import (
	"slices"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func TestPushJobGetsPushToolsOnlyWhenMarked(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	plain := job(store.PermWorkspaceWrite, store.ModeNew)
	cmd, err := c.Build(Run{Job: plain, Prompt: "P", SessionID: "11111111-1111-4111-8111-111111111111"})
	if err != nil {
		t.Fatal(err)
	}
	if tools, _ := argAfter(cmd.Args, "--allowedTools"); strings.Contains(tools, "git push") {
		t.Fatalf("unmarked job got push tools: %s", tools)
	}
	push := plain
	push.Ops = []string{store.OpPush}
	cmd, err = c.Build(Run{Job: push, Prompt: "P", SessionID: "11111111-1111-4111-8111-111111111111"})
	if err != nil {
		t.Fatal(err)
	}
	tools, _ := argAfter(cmd.Args, "--allowedTools")
	for _, want := range PushTools {
		if !slices.Contains(strings.Split(tools, ","), want) {
			t.Fatalf("push job tools %q lack %q", tools, want)
		}
	}
	if err := CheckForbidden(cmd.Args); err != nil {
		t.Fatal(err)
	}
}

func TestCodexPushJobEnablesNetwork(t *testing.T) {
	c := NewCodex(CodexConfig{})
	j := job(store.PermWorkspaceWrite, store.ModeNew)
	j.Agent = "codex"
	cmd, err := c.Build(Run{Job: j, Prompt: "P", OutputFile: "/tmp/o"})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(cmd.Args, codexNetwork) {
		t.Fatalf("unmarked job enabled network: %q", cmd.Args)
	}
	j.Ops = []string{store.OpPush}
	for _, mode := range []string{store.ModeNew, store.ModeResume} {
		j.Mode = mode
		cmd, err = c.Build(Run{Job: j, Prompt: "P", OutputFile: "/tmp/o", SessionID: "019b0000-0000-7000-8000-000000000000"})
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.Index(cmd.Args, codexNetwork); i < 1 || cmd.Args[i-1] != "-c" {
			t.Fatalf("%s push job args lack -c %s: %q", mode, codexNetwork, cmd.Args)
		}
	}
}
