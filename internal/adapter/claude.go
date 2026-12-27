package adapter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// editTools are removed from read-only jobs even if configured, and passed as
// --disallowedTools. Bash is included because it can modify files; Agent and
// Task because a subagent could edit on the job's behalf (open-questions U13).
var editTools = []string{"Edit", "Write", "MultiEdit", "NotebookEdit", "Bash", "Agent", "Task"}

var defaultClaudeTools = map[string][]string{
	store.PermReadOnly:       {"Read", "Grep", "Glob"},
	store.PermWorkspaceWrite: {"Read", "Grep", "Glob", "Edit", "Write", "MultiEdit"},
}

type ClaudeConfig struct {
	Command                 []string            `json:"command"`       // default ["claude"]
	Tools                   map[string][]string `json:"allowed_tools"` // per permission
	MaxTurns                int                 `json:"max_turns"`     // default 30
	ExtraArgs               []string            `json:"extra_args"`    // checked by CheckForbidden
	SessionNotFoundPatterns []string            `json:"session_not_found_patterns"`
	RateLimitPatterns       []string            `json:"rate_limit_patterns"` // default DefaultRateLimitPatterns
}

type Claude struct {
	cfg       ClaudeConfig
	missing   []*regexp.Regexp
	rateLimit []*regexp.Regexp
}

func NewClaude(cfg ClaudeConfig) *Claude {
	if len(cfg.Command) == 0 {
		cfg.Command = []string{"claude"}
	}
	if cfg.MaxTurns == 0 {
		cfg.MaxTurns = 30
	}
	tools := map[string][]string{}
	for k, v := range defaultClaudeTools {
		tools[k] = v
	}
	for k, v := range cfg.Tools {
		tools[k] = v
	}
	cfg.Tools = tools
	// UNVERIFIED: U-S2, CLI wording varies across releases.
	if cfg.SessionNotFoundPatterns == nil {
		cfg.SessionNotFoundPatterns = []string{`(?i)no conversation found`}
	}
	return &Claude{cfg: cfg, missing: compilePatterns(cfg.SessionNotFoundPatterns), rateLimit: compilePatterns(cfg.RateLimitPatterns)}
}

// PushTools are added to the allowed tools of a job marked "push" (store.OpPush),
// and to no other job. The server makes such a job wait for the owner's approval.
var PushTools = []string{"Bash(git push:*)", "Bash(git tag:*)", "Bash(gh release:*)"}

func isPush(j store.Job) bool { return slices.Contains(j.Ops, store.OpPush) }

// NetworkTools reach the network. They are allowed only for a job whose marks
// open the network (store.OpNetwork, or OpPush), and denied otherwise.
var NetworkTools = []string{"WebFetch", "WebSearch"}

func isEditTool(t string) bool {
	name, _, _ := strings.Cut(t, "(")
	for _, e := range editTools {
		if strings.EqualFold(strings.TrimSpace(name), e) {
			return true
		}
	}
	return false
}

// Build produces:
//
//	claude -p <prompt> --output-format json (--session-id <uuid> | --resume <id>)
//	  --permission-mode acceptEdits --allowedTools <list> --max-turns <n>
//	  [--disallowedTools <edit tools>]   (read_only)
//	  [--add-dir <artifact dir>]         (workspace_write)
func (c *Claude) Build(r Run) (Command, error) {
	if err := store.ValidateAgentSessionID(r.sessionID()); err != nil {
		return Command{}, err
	}
	if r.sessionID() == "" {
		return Command{}, fmt.Errorf("claude: session id is required")
	}
	tools := []string{}
	for _, t := range c.cfg.Tools[r.Job.Permission] {
		if r.Job.Permission == store.PermReadOnly && isEditTool(t) {
			continue
		}
		tools = append(tools, t)
	}
	network := store.HasNetwork(r.Job.Ops)
	tools = slices.DeleteFunc(tools, func(t string) bool { return !network && slices.Contains(NetworkTools, t) })
	if network {
		for _, t := range NetworkTools {
			if !slices.Contains(tools, t) {
				tools = append(tools, t)
			}
		}
	}
	if isPush(r.Job) && r.Job.Permission == store.PermWorkspaceWrite {
		tools = append(tools, PushTools...)
	}
	prompt := r.Prompt
	if len(r.Job.OutputSchema) > 0 {
		// UNVERIFIED alternative: newer Claude Code versions may offer a native
		// JSON-schema flag. Until verified, the schema is given in the prompt and
		// the worker validates the answer.
		prompt += "\n\nReply with a single JSON object that matches this JSON Schema, and nothing else:\n" + string(r.Job.OutputSchema)
	}
	args := append([]string{}, c.cfg.Command...)
	args = append(args, "-p", prompt, "--output-format", "json")
	if r.Job.Mode == store.ModeResume {
		args = append(args, "--resume", r.sessionID())
	} else {
		args = append(args, "--session-id", r.sessionID())
	}
	args = append(args, "--permission-mode", "acceptEdits",
		"--allowedTools", strings.Join(tools, ","),
		"--max-turns", strconv.Itoa(c.cfg.MaxTurns))
	var denied []string
	if r.Job.Permission == store.PermReadOnly {
		denied = append(denied, editTools...)
	}
	if !network {
		denied = append(denied, NetworkTools...)
	}
	if len(denied) > 0 {
		args = append(args, "--disallowedTools", strings.Join(denied, ","))
	}
	if r.Job.Permission != store.PermReadOnly && r.ArtifactDir != "" {
		args = append(args, "--add-dir", r.ArtifactDir)
	}
	// UNVERIFIED: switching models on a live resumed session may depend on the CLI/provider.
	if r.Job.ResolvedModel != "" {
		args = append(args, "--model", r.Job.ResolvedModel)
	}
	args = append(args, c.cfg.ExtraArgs...)
	return Command{Args: args, Dir: r.Job.Workdir}, nil
}

type claudeResult struct {
	// UNVERIFIED: U-S3, cache accounting varies by version.
	Usage map[string]any `json:"usage"`
	// UNVERIFIED: optional model metadata varies by CLI version.
	Model        string                     `json:"model"`
	ModelUsage   map[string]json.RawMessage `json:"modelUsage"`
	Type         string                     `json:"type"`
	Subtype      string                     `json:"subtype"`
	IsError      bool                       `json:"is_error"`
	Result       string                     `json:"result"`
	SessionID    string                     `json:"session_id"`
	NumTurns     int                        `json:"num_turns"`
	DurationMS   int64                      `json:"duration_ms"`
	TotalCostUSD *float64                   `json:"total_cost_usd"`
	// UNVERIFIED (U-PD): the shape of each entry (tool_name, tool_use_id,
	// tool_input). Only the count and tool_name are relied on.
	PermissionDenials []any `json:"permission_denials"`
}

// parseClaudeJSON reads the final result object. It accepts either one JSON
// document or several lines where the last JSON line is the result.
func parseClaudeJSON(stdout []byte) (claudeResult, bool) {
	var r claudeResult
	if err := json.Unmarshal(stdout, &r); err == nil {
		return r, true
	}
	lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if err := json.Unmarshal([]byte(lines[i]), &r); err == nil && r.Type == "result" {
			return r, true
		}
	}
	return r, false
}

// Parse: success means exit code 0 AND is_error == false. subtype alone is not
// trusted, because an API error can still end with subtype "success".
func (c *Claude) Parse(r Run, exitCode int, stdout, stderr, _ []byte) Result {
	res, ok := parseClaudeJSON(stdout)
	out := Result{SessionID: res.SessionID, Text: res.Result, Details: map[string]any{
		"subtype": res.Subtype, "is_error": res.IsError, "num_turns": res.NumTurns, "duration_ms": res.DurationMS,
	}}
	if res.Usage != nil {
		out.Details["usage"] = res.Usage
	}
	out.Model = res.Model
	if out.Model == "" && len(res.ModelUsage) == 1 {
		for name := range res.ModelUsage {
			out.Model = name
		}
	}
	if res.TotalCostUSD != nil {
		out.Details["total_cost_usd"] = *res.TotalCostUSD
	}
	if len(res.PermissionDenials) > 0 {
		out.Details["permission_denials"] = res.PermissionDenials
	}
	// Only the CLI's own stderr is checked: res.Result is the model's answer,
	// which a job can make say anything (M-4).
	// UNVERIFIED: claude reports usage limits on stderr, not only in result (U2).
	limited := matchesAny(c.rateLimit, string(stderr))
	switch {
	case exitCode != 0:
		out.ErrorClass, out.Message = "nonzero_exit", fmt.Sprintf("exit code %d: %s", exitCode, tail(stderr, 1500))
		if res.Result != "" {
			out.Message += " | " + tail([]byte(res.Result), 500)
		}
	case !ok:
		out.ErrorClass, out.Message = "bad_output", "could not parse claude JSON output: "+tail(stdout, 500)
		limited = false
	case res.IsError:
		out.ErrorClass, out.Message = "agent_error", fmt.Sprintf("is_error=true (subtype %s): %s", res.Subtype, tail([]byte(res.Result), 1500))
	default:
		out.OK = true
		return out
	}
	switch {
	case exitCode != 0 && r.Job.Mode == store.ModeResume && matchesAny(c.missing, string(stderr), res.Result):
		out.ErrorClass = store.ErrClassSessionNotFound
	case limited:
		out.ErrorClass = store.ErrClassRateLimited
	case len(res.PermissionDenials) > 0:
		// A failed run that was refused tools: retrying is refused again.
		out.ErrorClass = store.ErrClassPermissionDenied
		out.Message = "the CLI refused tools: " + strings.Join(deniedTools(res.PermissionDenials), ", ") + " | " + out.Message
	}
	return out
}

// deniedTools lists the tool_name of each permission denial, or "?" when an
// entry has none.
func deniedTools(denials []any) []string {
	out := make([]string, len(denials))
	for i, d := range denials {
		out[i] = "?"
		if m, ok := d.(map[string]any); ok {
			if name, ok := m["tool_name"].(string); ok && name != "" {
				out[i] = name
			}
		}
	}
	return out
}
