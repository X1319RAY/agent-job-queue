package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

func TestAgyReviewReadsSubjectArtifacts(t *testing.T) {
	e := setupWorker(t, true)
	e.w.cfg.Adapters["agy"] = fakeAdapter{adapter.NewAgy(fakeCommand("agy"))}
	e.w.agents = append(e.w.agents, "agy")
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_ARTIFACTS", "report.md")
	root := e.create(t, func(n *store.NewJob) {
		n.AutoReview = nil
		n.ReviewAgent = "agy"
	})

	subjectDir := filepath.Join(e.artDir, root.ID, "final")
	t.Setenv("FAKE_AGY_REVIEW_DIR", subjectDir)
	e.runOnce(t)
	e.runOnce(t)

	args := e.lastArgs(t)
	var settings struct {
		Permissions struct{ Allow, Deny []string }
	}
	if err := json.Unmarshal([]byte(flagValue(args, "--settings")), &settings); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"read_file(" + filepath.ToSlash(filepath.Join(e.workdir, "**")) + ")",
	}
	if !slices.Equal(settings.Permissions.Allow, want) {
		t.Fatalf("allow = %v, want %v", settings.Permissions.Allow, want)
	}
	if got := flagValue(args, "--add-dir"); got != subjectDir {
		t.Fatalf("--add-dir = %q, want %q", got, subjectDir)
	}
	if !slices.Contains(settings.Permissions.Deny, "write_file(*)") ||
		!slices.Contains(settings.Permissions.Deny, "command(*)") {
		t.Fatalf("expected a read-only review: %v", args)
	}
	if got := e.get(t, root.ID).ReviewStatus; got != store.ReviewApproved {
		t.Fatalf("review status = %s", got)
	}
}
