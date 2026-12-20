package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExampleConfigLoads(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	cfg, err := LoadConfig(filepath.Join("..", "..", "examples", "worker.example.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Adapters) != 2 || cfg.Timeouts["claude"] == 0 {
		t.Fatalf("cfg = %+v", cfg)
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
