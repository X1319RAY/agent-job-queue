package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
)

func TestExampleConfigLoads(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	for name, agents := range map[string][]string{
		"worker.example.json":       {"claude", "codex"},
		"worker.linux.example.json": {"claude", "codex", "agy"},
	} {
		cfg, err := LoadConfig(filepath.Join("..", "..", "examples", name), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, agent := range agents {
			if cfg.Adapters[agent] == nil || cfg.Timeouts[agent] <= 0 {
				t.Fatalf("%s: missing adapter or timeout for %s", name, agent)
			}
		}
		if len(cfg.Adapters) != len(agents) {
			t.Fatalf("%s: cfg = %+v", name, cfg)
		}
	}
}

func TestConfigReadOnlyConcurrency(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	p := filepath.Join(t.TempDir(), "w.json")
	os.WriteFile(p, []byte(`{"server_url":"http://x","agents":["claude"],"concurrency":1,"read_only_concurrency":3}`), 0o600)
	cfg, err := LoadConfig(p, nil)
	if err != nil || cfg.Concurrency != 1 || cfg.ReadOnlyConcurrency != 3 {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}

func TestConfigRejectsForbiddenExtraArgs(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	p := filepath.Join(t.TempDir(), "w.json")
	os.WriteFile(p, []byte(`{"server_url":"http://x","agents":["codex"],
		"codex":{"extra_args":["--dangerously-bypass-approvals-and-sandbox"]}}`), 0o600)
	if _, err := LoadConfig(p, nil); err == nil {
		t.Fatalf("forbidden extra_args accepted")
	}
}

func TestConfigAgyHome(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	home := t.TempDir()
	path := filepath.Join(t.TempDir(), "worker.json")
	for _, value := range []string{"relative", "", home} {
		data, err := json.Marshal(map[string]any{
			"server_url": "http://localhost",
			"agents":     []string{"agy"},
			"agy":        map[string]string{"home": value},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path, nil)
		if value == "relative" {
			if err == nil {
				t.Fatal("relative agy.home accepted")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := cfg.Adapters["agy"].Build(adapter.Run{})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"GEMINI_FORCE_FILE_STORAGE=true"}
		if value != "" {
			want = append(want, "HOME="+value)
		}
		if !slices.Equal(cmd.Env, want) {
			t.Fatalf("agy environment = %v, want %v", cmd.Env, want)
		}
	}
}

func TestConfigAgyAllowCommands(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	path := filepath.Join(t.TempDir(), "worker.json")
	for _, on := range []bool{false, true} {
		data, _ := json.Marshal(map[string]any{
			"server_url": "http://localhost",
			"agents":     []string{"agy"},
			"agy":        map[string]any{"allow_commands": on},
		})
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Adapters["agy"].(*adapter.Agy).AllowCommands; got != on {
			t.Fatalf("allow_commands=%v gave %v", on, got)
		}
	}
}
