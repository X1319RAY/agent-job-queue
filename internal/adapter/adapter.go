// Package adapter turns a job into a CLI invocation and judges the CLI's result.
// Each supported CLI (claude, codex, agy) is one Adapter. Permissions come only from
// the job definition (permission, mode), never from the prompt text.
package adapter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// Run is everything an adapter needs to build one invocation.
type Run struct {
	Job               store.Job
	Prompt            string // final prompt text, prepared by the worker
	SessionID         string // claude: pre-generated id for new sessions; any: session to resume
	ArtifactDir       string // writable directory for deliverables; empty for read-only jobs
	ReviewArtifactDir string // read-only directory for the review subject's published artifacts
	OutputFile        string // file the CLI writes its last message to (codex -o)
	SchemaFile        string // JSON Schema file for structured output, if the job has one
}

// Command is a process to start. Args[0] is the program.
type Command struct {
	Args  []string
	Dir   string
	Stdin string
	Env   []string
}

// Result is the adapter's verdict on one finished process.
type Result struct {
	Model      string // reported by the CLI, if available
	OK         bool
	ErrorClass string        // set when !OK
	RetryAfter time.Duration // optional delay for rate_limited
	Message    string
	SessionID  string
	Text       string         // the agent's final message
	Details    map[string]any // CLI-specific metadata kept in result_json
}

// sessionID returns the session to use: the explicit one, or for resume jobs the job's own.
func (r Run) sessionID() string {
	if r.SessionID == "" && r.Job.Mode == store.ModeResume {
		return r.Job.AgentSessionID
	}
	return r.SessionID
}

type Adapter interface {
	Build(r Run) (Command, error)
	Parse(r Run, exitCode int, stdout, stderr, outputFile []byte) Result
}

// DefaultRateLimitPatterns match usage-limit / rate-limit messages.
// UNVERIFIED: the exact wording of the CLIs' limit errors is not documented;
// see docs/open-questions.md. Patterns are configurable in the worker config.
var DefaultRateLimitPatterns = []string{
	`(?i)usage limit`,
	`(?i)rate.?limit`,
	`(?i)\b429\b`,
	`(?i)quota exceeded`,
}

func compilePatterns(ps []string) []*regexp.Regexp {
	if ps == nil {
		ps = DefaultRateLimitPatterns
	}
	out := []*regexp.Regexp{}
	for _, p := range ps {
		out = append(out, regexp.MustCompile(p))
	}
	return out
}

func matchesAny(res []*regexp.Regexp, texts ...string) bool {
	for _, t := range texts {
		for _, re := range res {
			if t != "" && re.MatchString(t) {
				return true
			}
		}
	}
	return false
}

// forbiddenFlags must never reach a CLI, whatever the configuration says.
var forbiddenFlags = map[string]bool{
	"--dangerously-skip-permissions":             true,
	"--allow-dangerously-skip-permissions":       true,
	"--dangerously-bypass-approvals-and-sandbox": true,
	"--full-auto": true, // official pages disagree on what it implies
	"--yolo":      true,
}

// CheckForbidden rejects dangerous flags. Each argument is compared as a whole,
// so a prompt that merely mentions a flag is not rejected.
func CheckForbidden(args []string) error {
	for i, a := range args {
		name, val, hasVal := strings.Cut(a, "=")
		if forbiddenFlags[a] || (hasVal && forbiddenFlags[name]) {
			return fmt.Errorf("forbidden flag %q", a)
		}
		if strings.HasPrefix(a, "-c") || strings.HasPrefix(a, "-s") {
			name = a[:2]
			val = strings.TrimPrefix(a[2:], "=")
			hasVal = len(a) > 2
		}
		if !hasVal && i+1 < len(args) {
			val = args[i+1]
		}
		switch {
		case name == "--permission-mode" && val == "bypassPermissions":
			return fmt.Errorf("forbidden permission mode bypassPermissions")
		case (name == "--sandbox" || name == "-s") && val == "danger-full-access":
			return fmt.Errorf("forbidden sandbox danger-full-access")
		case (name == "-c" || name == "--config") && strings.Contains(val, "danger-full-access"):
			return fmt.Errorf("forbidden config override")
		}
	}
	return nil
}

// ExtractJSON pulls one JSON object out of an agent's text answer, tolerating
// Markdown code fences and surrounding prose.
func ExtractJSON(text string) (json.RawMessage, error) {
	t := strings.TrimSpace(text)
	if json.Valid([]byte(t)) && strings.HasPrefix(t, "{") {
		return json.RawMessage(t), nil
	}
	start, end := strings.Index(t, "{"), strings.LastIndex(t, "}")
	if start >= 0 && end > start {
		c := t[start : end+1]
		if json.Valid([]byte(c)) {
			return json.RawMessage(c), nil
		}
	}
	return nil, fmt.Errorf("no JSON object found in the agent's answer")
}

func tail(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		s = "…" + s[len(s)-n:]
	}
	return s
}
