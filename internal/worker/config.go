package worker

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
	"github.com/X1319RAY/agent-job-queue/internal/client"
)

// FileConfig is the worker's JSON config file. See examples/worker.example.json.
type FileConfig struct {
	ServerURL        string   `json:"server_url"`
	TokenFile        string   `json:"token_file"` // AJQ_TOKEN overrides it
	DataDir          string   `json:"data_dir"`
	ArtifactsDir     string   `json:"artifacts_dir"`
	AllowedWorkdirs  []string `json:"allowed_workdirs"`
	Agents           []string `json:"agents"`                // which adapters to enable, e.g. ["claude","codex"]
	Concurrency      int      `json:"concurrency"`           // workspace_write jobs at once (default 1)
	ReadOnly         int      `json:"read_only_concurrency"` // read_only jobs at once, on top (default 8)
	PollSeconds      int      `json:"poll_interval_seconds"`
	HeartbeatSeconds int      `json:"heartbeat_seconds"`
	Claude           struct {
		adapter.ClaudeConfig
		TimeoutSeconds int `json:"timeout_seconds"`
	} `json:"claude"`
	Agy struct {
		Home           string   `json:"home"`
		Command        []string `json:"command"`
		TimeoutSeconds int      `json:"timeout_seconds"`
		AllowCommands  bool     `json:"allow_commands"`
	} `json:"agy"`
	Codex struct {
		adapter.CodexConfig
		TimeoutSeconds int `json:"timeout_seconds"`
	} `json:"codex"`
}

// readFileConfig parses the local file without loading credentials or rebuilding adapters.
func readFileConfig(path string) (FileConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return FileConfig{}, err
	}
	var fc FileConfig
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fc); err != nil {
		return FileConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return FileConfig{}, fmt.Errorf("%s: unexpected content after configuration", path)
	}
	return fc, nil
}

// LoadConfig reads a FileConfig and builds a worker Config.
func LoadConfig(path string, logger *slog.Logger) (Config, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return Config{}, err
	}
	fc, err := readFileConfig(path)
	if err != nil {
		return Config{}, err
	}
	token := os.Getenv("AJQ_TOKEN")
	if token == "" && fc.TokenFile != "" {
		tb, err := os.ReadFile(fc.TokenFile)
		if err != nil {
			return Config{}, fmt.Errorf("token_file: %w", err)
		}
		token = strings.TrimSpace(string(tb))
	}
	if token == "" {
		return Config{}, fmt.Errorf("no token: set AJQ_TOKEN or token_file")
	}
	if fc.ServerURL == "" {
		return Config{}, fmt.Errorf("server_url is required")
	}
	cfg := Config{
		configPath:          path,
		Client:              client.New(fc.ServerURL, token),
		Adapters:            map[string]adapter.Adapter{},
		Timeouts:            map[string]time.Duration{},
		DataDir:             fc.DataDir,
		ArtifactsDir:        fc.ArtifactsDir,
		AllowedWorkdirs:     fc.AllowedWorkdirs,
		Concurrency:         fc.Concurrency,
		ReadOnlyConcurrency: fc.ReadOnly,
		PollInterval:        time.Duration(fc.PollSeconds) * time.Second,
		HeartbeatInterval:   time.Duration(fc.HeartbeatSeconds) * time.Second,
		Logger:              logger,
	}
	for _, patterns := range [][]string{fc.Claude.SessionNotFoundPatterns, fc.Codex.SessionNotFoundPatterns} {
		for _, pattern := range patterns {
			if _, err := regexp.Compile(pattern); err != nil {
				return Config{}, fmt.Errorf("session_not_found_patterns: %w", err)
			}
		}
	}
	for _, a := range fc.Agents {
		switch a {
		case "claude":
			if err := adapter.CheckForbidden(fc.Claude.ExtraArgs); err != nil {
				return Config{}, fmt.Errorf("claude.extra_args: %w", err)
			}
			cfg.Adapters[a] = adapter.NewClaude(fc.Claude.ClaudeConfig)
			cfg.Timeouts[a] = time.Duration(fc.Claude.TimeoutSeconds) * time.Second
		case "agy":
			if len(fc.Agy.Command) > 1 {
				return Config{}, fmt.Errorf("agy.command must contain only the executable")
			}
			if fc.Agy.Home != "" && !filepath.IsAbs(fc.Agy.Home) {
				return Config{}, fmt.Errorf("agy.home must be an absolute path")
			}
			agy := adapter.NewAgy(fc.Agy.Command)
			agy.Home = fc.Agy.Home
			agy.AllowCommands = fc.Agy.AllowCommands
			cfg.Adapters[a] = agy
			cfg.Timeouts[a] = time.Duration(fc.Agy.TimeoutSeconds) * time.Second
		case "codex":
			if err := adapter.CheckForbidden(fc.Codex.ExtraArgs); err != nil {
				return Config{}, fmt.Errorf("codex.extra_args: %w", err)
			}
			cfg.Adapters[a] = adapter.NewCodex(fc.Codex.CodexConfig)
			cfg.Timeouts[a] = time.Duration(fc.Codex.TimeoutSeconds) * time.Second
		default:
			return Config{}, fmt.Errorf("unknown agent %q (supported: claude, codex, agy)", a)
		}
	}
	return cfg, nil
}
