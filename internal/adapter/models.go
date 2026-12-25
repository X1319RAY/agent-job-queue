package adapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// ModelLister is implemented by adapters that can tell which models their CLI
// offers. The list is only a set of suggestions for people choosing a model;
// it never decides which jobs a worker takes or what a job may do.
type ModelLister interface {
	// ListModels never fails: on error it returns the built-in list with
	// Source "builtin" and Error set. env is the restricted child environment.
	ListModels(ctx context.Context, env []string, dir string) store.AgentModels
}

// BuiltinModels are used when a list cannot be read. Keep them in step with
// BUILTIN_MODELS in internal/api/ui/app.js.
var BuiltinModels = map[string][]string{
	"agy":    {},
	"claude": {"haiku", "sonnet", "opus", "fable"},
	"codex":  {"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"},
}

// AgyModelsTimeout bounds `agy models` so a hung CLI cannot stall the report.
var AgyModelsTimeout = 20 * time.Second

const maxListed = 200

var listedModel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+@\[\]-]{0,255}$`)

func modelInfos(names []string) []store.ModelInfo {
	out := []store.ModelInfo{}
	for _, n := range names {
		out = append(out, store.ModelInfo{ID: n})
	}
	return out
}

func builtinModels(agent string, err error) store.AgentModels {
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	return store.AgentModels{Source: "builtin", Models: modelInfos(BuiltinModels[agent]), Error: strings.ToValidUTF8(msg, "?")}
}

// addModel appends a well-formed, not yet seen model; display names that are
// too long or contain control characters are dropped, not the model.
func addModel(out []store.ModelInfo, seen map[string]bool, id, display string) []store.ModelInfo {
	if !listedModel.MatchString(id) || seen[id] || len(out) >= maxListed {
		return out
	}
	seen[id] = true
	if len(display) > 128 || strings.ContainsFunc(display, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		display = ""
	}
	return append(out, store.ModelInfo{ID: id, DisplayName: strings.ToValidUTF8(display, "")})
}

// ListModels returns the fixed aliases; the CLI points them at current models.
func (c *Claude) ListModels(context.Context, []string, string) store.AgentModels {
	return store.AgentModels{Source: "static", Models: modelInfos(BuiltinModels["claude"])}
}

func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// codexCachePath is $CODEX_HOME/models_cache.json, else ~/.codex/models_cache.json.
func codexCachePath(env []string) (string, error) {
	if h := envValue(env, "CODEX_HOME"); h != "" {
		return filepath.Join(h, "models_cache.json"), nil
	}
	for _, k := range []string{"HOME", "USERPROFILE"} {
		if h := envValue(env, k); h != "" {
			return filepath.Join(h, ".codex", "models_cache.json"), nil
		}
	}
	return "", fmt.Errorf("codex: no CODEX_HOME or home directory")
}

// ListModels reads the model cache the Codex CLI keeps for itself. The file is
// only as fresh as the CLI's last refresh.
// UNVERIFIED: models_cache.json is not a documented format; the fields read
// here (models[].slug, models[].display_name, fetched_at) are from one install.
func (c *Codex) ListModels(_ context.Context, env []string, _ string) store.AgentModels {
	path, err := codexCachePath(env)
	if err != nil {
		return builtinModels("codex", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return builtinModels("codex", fmt.Errorf("codex models cache: %w", err))
	}
	var v struct {
		FetchedAt *time.Time `json:"fetched_at"`
		Models    []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return builtinModels("codex", fmt.Errorf("codex models cache: %w", err))
	}
	out, seen := []store.ModelInfo{}, map[string]bool{}
	for _, m := range v.Models {
		out = addModel(out, seen, m.Slug, m.DisplayName)
	}
	if len(out) == 0 {
		return builtinModels("codex", fmt.Errorf("codex models cache: no models"))
	}
	res := store.AgentModels{Source: "cache", Models: out}
	if v.FetchedAt != nil && !v.FetchedAt.IsZero() {
		t := v.FetchedAt.UTC()
		res.FetchedAt = &t
	}
	return res
}

// ListModels runs `agy models` with the same home and storage setting as jobs,
// in dir (the worker's data directory, never a job's workdir).
// UNVERIFIED: the output format of `agy models`; JSON and one-model-per-line
// text are both accepted.
func (a *Agy) ListModels(ctx context.Context, env []string, dir string) store.AgentModels {
	ctx, cancel := context.WithTimeout(ctx, AgyModelsTimeout)
	defer cancel()
	args := append(append([]string{}, a.command...), "models")
	if err := CheckForbidden(args); err != nil {
		return builtinModels("agy", err)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, env...), "GEMINI_FORCE_FILE_STORAGE=true")
	if a.Home != "" {
		cmd.Env = append(cmd.Env, "HOME="+a.Home)
	}
	cmd.WaitDelay = 2 * time.Second
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return builtinModels("agy", fmt.Errorf("agy models: %w", err))
	}
	out := parseAgyModels(stdout.Bytes())
	if len(out) == 0 {
		return builtinModels("agy", fmt.Errorf("agy models: no models in output"))
	}
	return store.AgentModels{Source: "command", Models: out}
}

func parseAgyModels(b []byte) []store.ModelInfo {
	out, seen := []store.ModelInfo{}, map[string]bool{}
	type entry struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Model       string `json:"model"`
		DisplayName string `json:"display_name"`
	}
	addEntries := func(raw []json.RawMessage) {
		for _, r := range raw {
			var s string
			if json.Unmarshal(r, &s) == nil {
				out = addModel(out, seen, s, "")
				continue
			}
			var e entry
			if json.Unmarshal(r, &e) == nil {
				id := e.ID
				if id == "" {
					id = e.Model
				}
				if id == "" {
					id = e.Name
				}
				out = addModel(out, seen, id, e.DisplayName)
			}
		}
	}
	trimmed := bytes.TrimSpace(b)
	var list []json.RawMessage
	if json.Unmarshal(trimmed, &list) == nil {
		addEntries(list)
		return out
	}
	var obj struct {
		Models []json.RawMessage `json:"models"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		addEntries(obj.Models)
		return out
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimSpace(strings.TrimLeft(line, "*-•"))
		if line == "" || strings.HasSuffix(line, ":") {
			continue
		}
		out = addModel(out, seen, strings.Fields(line)[0], "")
	}
	return out
}
