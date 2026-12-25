package adapter

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func ids(a store.AgentModels) []string {
	out := []string{}
	for _, m := range a.Models {
		out = append(out, m.ID)
	}
	return out
}

func TestClaudeListsFixedAliases(t *testing.T) {
	got := NewClaude(ClaudeConfig{}).ListModels(context.Background(), nil, "")
	if got.Source != "static" || !slices.Equal(ids(got), []string{"haiku", "sonnet", "opus", "fable"}) {
		t.Fatalf("%+v", got)
	}
}

func TestCodexReadsModelsCache(t *testing.T) {
	home := t.TempDir()
	cache := `{"fetched_at":"2026-12-24T03:00:00Z","etag":"x","models":[
		{"slug":"gpt-6.3-astra","display_name":"GPT-6.3 Astra","priority":1},
		{"slug":"gpt-6.2-sol"},{"slug":"bad slug"},{"slug":"gpt-6.3-astra"}]}`
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	got := NewCodex(CodexConfig{}).ListModels(context.Background(), []string{"CODEX_HOME=" + home}, "")
	want := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	if got.Source != "cache" || got.Error != "" || !slices.Equal(ids(got), []string{"gpt-6.3-astra", "gpt-6.2-sol"}) ||
		got.Models[0].DisplayName != "GPT-6.3 Astra" || got.FetchedAt == nil || !got.FetchedAt.Equal(want) {
		t.Fatalf("%+v", got)
	}
}

func TestCodexCachePathDefaultsToHome(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".codex"), 0o700)
	os.WriteFile(filepath.Join(home, ".codex", "models_cache.json"), []byte(`{"models":[{"slug":"gpt-x"}]}`), 0o600)
	for _, env := range [][]string{{"HOME=" + home}, {"USERPROFILE=" + home}} {
		if got := NewCodex(CodexConfig{}).ListModels(context.Background(), env, ""); !slices.Equal(ids(got), []string{"gpt-x"}) {
			t.Fatalf("%v: %+v", env, got)
		}
	}
}

func TestCodexFallsBackToBuiltin(t *testing.T) {
	home := t.TempDir()
	for name, body := range map[string]string{"missing": "", "broken": "{", "empty": `{"models":[]}`} {
		if body != "" {
			os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(body), 0o600)
		}
		got := NewCodex(CodexConfig{}).ListModels(context.Background(), []string{"CODEX_HOME=" + home}, "")
		if got.Source != "builtin" || got.Error == "" || !slices.Equal(ids(got), BuiltinModels["codex"]) {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

func TestParseAgyModels(t *testing.T) {
	for name, tc := range map[string]struct {
		out  string
		want []string
	}{
		"json strings": {`["gemini-a","gemini-b"]`, []string{"gemini-a", "gemini-b"}},
		"json objects": {`{"models":[{"id":"gemini-a","display_name":"Gemini A"},{"name":"gemini-b"}]}`, []string{"gemini-a", "gemini-b"}},
		"lines":        {"Available models:\n  gemini-a   (default)\n* gemini-b\n\n", []string{"gemini-a", "gemini-b"}},
	} {
		got := parseAgyModels([]byte(tc.out))
		if !slices.Equal(ids(store.AgentModels{Models: got}), tc.want) {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}
