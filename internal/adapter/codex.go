package adapter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

type CodexConfig struct {
	Command                 []string `json:"command"`             // default ["codex"]
	SkipGitRepoCheck        bool     `json:"skip_git_repo_check"` // needed for non-git workdirs
	ExtraArgs               []string `json:"extra_args"`
	SessionNotFoundPatterns []string `json:"session_not_found_patterns"`
	RateLimitPatterns       []string `json:"rate_limit_patterns"`
}

type Codex struct {
	cfg       CodexConfig
	missing   []*regexp.Regexp
	rateLimit []*regexp.Regexp
}

func NewCodex(cfg CodexConfig) *Codex {
	if len(cfg.Command) == 0 {
		cfg.Command = []string{"codex"}
	}
	// UNVERIFIED: U-S2, CLI wording varies across releases.
	if cfg.SessionNotFoundPatterns == nil {
		cfg.SessionNotFoundPatterns = []string{`(?i)(no (rollout|session|thread) found|session .* not found)`}
	}
	return &Codex{cfg: cfg, missing: compilePatterns(cfg.SessionNotFoundPatterns), rateLimit: compilePatterns(cfg.RateLimitPatterns)}
}

func sandboxMode(perm string) string {
	if perm == store.PermWorkspaceWrite {
		return "workspace-write"
	}
	return "read-only"
}

// Build produces, with the prompt on stdin:
//
//	new:    codex exec --json --sandbox <mode> -C <workdir> -o <file> [--output-schema <f>] [--add-dir <art>] -
//	resume: codex exec resume --json -o <file> -c sandbox_mode="<mode>" [...] <SESSION_ID> -
//
// Verified against codex-cli 0.166 --help: `exec resume` has no --sandbox, -C or
// --add-dir, so the sandbox is set with -c and the workdir is the process cwd.
// UNVERIFIED: the sandbox_workspace_write.writable_roots key used for the
// artifact directory on resume.
// codexNetwork lets the workspace-write sandbox reach the network. It is
// passed only for a job marked "push" (store.OpPush), which waits for the
// owner's approval. UNVERIFIED: that git push and gh authenticate from inside
// the sandbox with this setting alone.
const codexNetwork = "sandbox_workspace_write.network_access=true"

func (c *Codex) Build(r Run) (Command, error) {
	if err := store.ValidateAgentSessionID(r.sessionID()); err != nil {
		return Command{}, err
	}
	if r.OutputFile == "" {
		return Command{}, fmt.Errorf("codex: output file is required")
	}
	mode := sandboxMode(r.Job.Permission)
	args := append([]string{}, c.cfg.Command...)
	if r.Job.Mode == store.ModeResume {
		if r.sessionID() == "" {
			return Command{}, fmt.Errorf("codex: resume requires a session id")
		}
		args = append(args, "exec", "resume", "--json", "-o", r.OutputFile, "-c", fmt.Sprintf("sandbox_mode=%q", mode))
		if r.ArtifactDir != "" && r.Job.Permission == store.PermWorkspaceWrite {
			args = append(args, "-c", fmt.Sprintf("sandbox_workspace_write.writable_roots=['%s']", r.ArtifactDir))
		}
	} else {
		args = append(args, "exec", "--json", "--sandbox", mode, "-C", r.Job.Workdir, "-o", r.OutputFile)
		if r.ArtifactDir != "" && r.Job.Permission == store.PermWorkspaceWrite {
			args = append(args, "--add-dir", r.ArtifactDir)
		}
	}
	if store.HasNetwork(r.Job.Ops) && r.Job.Permission == store.PermWorkspaceWrite {
		args = append(args, "-c", codexNetwork)
	}
	if r.SchemaFile != "" {
		args = append(args, "--output-schema", r.SchemaFile)
	}
	if c.cfg.SkipGitRepoCheck {
		args = append(args, "--skip-git-repo-check")
	}
	// UNVERIFIED: switching models on a live resumed session may depend on the CLI/provider.
	if r.Job.ResolvedModel != "" {
		args = append(args, "--model", r.Job.ResolvedModel)
	}
	args = append(args, c.cfg.ExtraArgs...)
	if r.Job.Mode == store.ModeResume {
		args = append(args, r.sessionID())
	}
	args = append(args, "-")
	return Command{Args: args, Dir: r.Job.Workdir, Stdin: r.Prompt}, nil
}

// Parse: success means exit code 0, a turn.completed event, and no turn.failed
// or error event. UNVERIFIED: field layout of turn.failed / error events and the
// thread.started event; messages are looked up leniently.
func (c *Codex) Parse(r Run, exitCode int, stdout, stderr, outputFile []byte) Result {
	out := Result{Text: strings.TrimSpace(string(outputFile)), Details: map[string]any{}}
	completed, failed := false, false
	msgs := []string{}
	for _, line := range strings.Split(string(stdout), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		// UNVERIFIED: model is optional in exec JSONL events.
		if model, ok := ev["model"].(string); ok && model != "" {
			out.Model = model
		}
		switch ev["type"] {
		case "thread.started":
			if id, ok := ev["thread_id"].(string); ok {
				out.SessionID = id
			}
		case "turn.completed":
			completed = true
			if u, ok := ev["usage"]; ok {
				out.Details["usage"] = u
			}
		case "turn.failed", "error":
			failed = true
			msgs = append(msgs, eventMessage(ev))
		}
	}
	msg := strings.Join(msgs, "; ")
	limited := matchesAny(c.rateLimit, msg, string(stderr))
	switch {
	case exitCode != 0:
		out.ErrorClass, out.Message = "nonzero_exit", fmt.Sprintf("exit code %d: %s %s", exitCode, msg, tail(stderr, 1500))
	case failed:
		out.ErrorClass, out.Message = "agent_error", msg
	case !completed:
		out.ErrorClass, out.Message = "bad_output", "no turn.completed event: "+tail(stderr, 1000)
		limited = false
	default:
		out.OK = true
		return out
	}
	if exitCode != 0 && r.Job.Mode == store.ModeResume && matchesAny(c.missing, string(stderr), msg, out.Text) {
		out.ErrorClass = store.ErrClassSessionNotFound
	} else if limited {
		out.ErrorClass = store.ErrClassRateLimited
		now := time.Now()
		out.RetryAfter = parseResetTime(msg, now)
		if out.RetryAfter == 0 {
			out.RetryAfter = parseResetTime(string(stderr), now)
		}
	}
	return out
}

// UNVERIFIED: U2, Codex can report "try again at 7:40 PM" in a usage-limit
// error. Interpret the displayed clock time in the worker's local zone.
var codexResetTime = regexp.MustCompile(`(?i)\btry again at (0?[1-9]|1[0-2]):([0-5][0-9]) (AM|PM)\b`)

func parseResetTime(message string, now time.Time) time.Duration {
	match := codexResetTime.FindStringSubmatch(message)
	if match == nil {
		return 0
	}
	clock, err := time.Parse("3:04 PM", match[1]+":"+match[2]+" "+strings.ToUpper(match[3]))
	if err != nil {
		return 0
	}
	year, month, day := now.Date()
	hour, minute := clock.Hour(), clock.Minute()
	reset := time.Date(year, month, day, hour, minute, 0, 0, now.Location())
	if reset.Hour() != hour || reset.Minute() != minute {
		return 0
	}
	if reset.Before(now) {
		reset = time.Date(year, month, day+1, hour, minute, 0, 0, now.Location())
		if reset.Hour() != hour || reset.Minute() != minute {
			return 0
		}
	}
	delay := reset.Sub(now)
	if delay <= 0 || delay > 24*time.Hour {
		return 0
	}
	return delay
}

func eventMessage(ev map[string]any) string {
	if e, ok := ev["error"].(map[string]any); ok {
		if m, ok := e["message"].(string); ok {
			return m
		}
	}
	if m, ok := ev["message"].(string); ok {
		return m
	}
	b, _ := json.Marshal(ev)
	return string(b)
}
