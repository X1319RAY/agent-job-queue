package worker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func TestAgy(t *testing.T) {
	e := setup(t)
	t.Setenv("AJQ_TOKEN", testWorkerToken)
	path := filepath.Join(t.TempDir(), "worker.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"http://localhost","agents":["agy"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Adapters["agy"] == nil {
		t.Fatal("missing adapter")
	}
	e.w.cfg.Adapters["agy"] = fakeAdapter{adapter.NewAgy(fakeCommand("agy"))}
	e.w.agents = []string{"agy"}
	j := e.create(t, func(n *store.NewJob) { n.Agent = "agy"; n.Permission = store.PermReadOnly })
	e.runOnce(t)
	if got := e.get(t, j.ID); got.State != store.StateSucceeded || got.AgentSessionID != "conv" {
		t.Fatal(got.State, got.ErrorClass)
	}
}
