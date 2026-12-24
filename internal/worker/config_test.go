package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExampleConfigLoads(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	for name, agents := range map[string][]string{
		"worker.example.json":    {"claude", "codex"},
		"worker.dw.example.json": {"claude", "codex", "agy"},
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
