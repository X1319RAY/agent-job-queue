package adapter

import (
	"slices"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func TestAgyStatus(t *testing.T) {
	a := NewAgy(nil)
	for _, s := range []string{`{"status":"ERROR","response":"ok"}`, `{}`, `bad`, `{"status":"UNKNOWN"}`} {
		if a.Parse(Run{}, 0, []byte(s), nil, nil).OK {
			t.Fatal(s)
		}
	}
	if a.Parse(Run{}, 1, []byte(`{"status":"SUCCESS","response":"ok"}`), nil, nil).OK {
		t.Fatal("nonzero")
	}
}
func TestAgyPermissions(t *testing.T) {
	for tier, effort := range map[string]string{"light": "low", "standard": "medium", "deep": "high"} {
		for _, write := range []bool{false, true} {
			j := store.Job{Mode: store.ModeResume, AgentSessionID: "id", Tier: tier, Permission: store.PermReadOnly, ResolvedModel: "helium"}
			mode := "plan"
			if write {
				j.Permission = store.PermWorkspaceWrite
				mode = "accept-edits"
			}
			c, err := NewAgy(nil).Build(Run{Job: j, ArtifactDir: "art", Prompt: "--mode auto"})
			args := strings.Join(c.Args, " ")
			for _, want := range []string{"--sandbox", "--mode " + mode, "--conversation id", "--effort " + effort, "--model helium", "command(*)", "mcp(*)"} {
				if err != nil || !strings.Contains(args, want) || slices.Contains(c.Args, "art") != write || strings.Contains(args, "write_file(*)") == write {
					t.Fatal(c, err)
				}
			}
		}
	}
}
