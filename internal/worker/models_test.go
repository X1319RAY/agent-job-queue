package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// fakeAgyLister passes the fake-CLI switch through the restricted environment.
type fakeAgyLister struct{ *adapter.Agy }

func (f fakeAgyLister) ListModels(ctx context.Context, env []string, dir string) store.AgentModels {
	env = append(env, "AJQ_FAKE_CLI=1", "FAKE_AGY_HOME="+f.Home, "FAKE_AGY_MODELS="+os.Getenv("FAKE_AGY_MODELS"))
	return f.Agy.ListModels(ctx, env, dir)
}

func modelIDs(a store.AgentModels) []string {
	out := []string{}
	for _, m := range a.Models {
		out = append(out, m.ID)
	}
	return out
}

// At startup the worker gathers each agent's model list and stores it on the
// server under its own name; a failed list falls back to the built-in one.
func TestWorkerReportsModelLists(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	codexHome := t.TempDir()
	os.WriteFile(filepath.Join(codexHome, "models_cache.json"),
		[]byte(`{"fetched_at":"2026-12-24T03:00:00Z","models":[{"slug":"gpt-6.3-astra","display_name":"GPT-6.3 Astra"}]}`), 0o600)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("AJQ_TOKEN", "must-not-leak")
	agy := adapter.NewAgy(fakeCommand("agy"))
	agy.Home = t.TempDir()
	e.w.cfg.Adapters = map[string]adapter.Adapter{
		"claude": adapter.NewClaude(adapter.ClaudeConfig{}),
		"codex":  adapter.NewCodex(adapter.CodexConfig{}),
		"agy":    fakeAgyLister{agy},
	}

	e.w.reportModels(ctx)
	got, err := e.st.WorkerModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	w := got["win"]
	if w["claude"].Source != "static" || !slices.Equal(modelIDs(w["claude"]), []string{"haiku", "sonnet", "opus", "fable"}) {
		t.Fatalf("claude %+v", w["claude"])
	}
	if w["codex"].Source != "cache" || !slices.Equal(modelIDs(w["codex"]), []string{"gpt-6.3-astra"}) || w["codex"].FetchedAt == nil {
		t.Fatalf("codex %+v", w["codex"])
	}
	if w["agy"].Source != "command" || !slices.Equal(modelIDs(w["agy"]), []string{"gemini-helium-pro", "gemini-helium-flash"}) {
		t.Fatalf("agy %+v", w["agy"])
	}

	t.Setenv("FAKE_AGY_MODELS", "fail")
	t.Setenv("CODEX_HOME", t.TempDir()) // no cache file
	e.w.reportModels(ctx)
	got, _ = e.st.WorkerModels(ctx)
	w = got["win"]
	if w["agy"].Source != "builtin" || w["agy"].Error == "" || w["codex"].Source != "builtin" ||
		!slices.Equal(modelIDs(w["codex"]), adapter.BuiltinModels["codex"]) {
		t.Fatalf("fallback %+v", w)
	}
}
