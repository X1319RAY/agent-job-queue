package adapter

import (
	"slices"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

const sid = "11111111-1111-4111-8111-111111111111"

// The network mark (or push, which includes it) opens the network; any other
// job has it closed.
func TestCodexNetworkOnlyWhenMarked(t *testing.T) {
	c := NewCodex(CodexConfig{})
	j := job(store.PermWorkspaceWrite, store.ModeNew)
	j.Agent = "codex"
	for _, tc := range []struct {
		ops  []string
		want bool
	}{{nil, false}, {[]string{store.OpCommit}, false}, {[]string{store.OpNetwork}, true}, {[]string{store.OpNetwork, store.OpCommit}, true}, {[]string{store.OpPush}, true}} {
		j.Ops = tc.ops
		cmd, err := c.Build(Run{Job: j, Prompt: "P", OutputFile: "/tmp/o"})
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(cmd.Args, codexNetwork); got != tc.want {
			t.Errorf("ops %v: network = %v, want %v", tc.ops, got, tc.want)
		}
	}
}

func TestClaudeWebToolsOnlyWhenMarked(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	for _, perm := range []string{store.PermReadOnly, store.PermWorkspaceWrite} {
		j := job(perm, store.ModeNew)
		cmd, err := c.Build(Run{Job: j, Prompt: "P", SessionID: sid})
		if err != nil {
			t.Fatal(err)
		}
		allowed, _ := argAfter(cmd.Args, "--allowedTools")
		denied, _ := argAfter(cmd.Args, "--disallowedTools")
		for _, tool := range NetworkTools {
			if slices.Contains(strings.Split(allowed, ","), tool) || !slices.Contains(strings.Split(denied, ","), tool) {
				t.Fatalf("%s unmarked: allowed %q denied %q", perm, allowed, denied)
			}
		}
		j.Ops = []string{store.OpNetwork}
		cmd, err = c.Build(Run{Job: j, Prompt: "P", SessionID: sid})
		if err != nil {
			t.Fatal(err)
		}
		allowed, _ = argAfter(cmd.Args, "--allowedTools")
		denied, _ = argAfter(cmd.Args, "--disallowedTools")
		for _, tool := range NetworkTools {
			if !slices.Contains(strings.Split(allowed, ","), tool) || slices.Contains(strings.Split(denied, ","), tool) {
				t.Fatalf("%s network: allowed %q denied %q", perm, allowed, denied)
			}
		}
		if strings.Contains(allowed, "git push") {
			t.Fatalf("network alone granted push tools: %q", allowed)
		}
	}
}
