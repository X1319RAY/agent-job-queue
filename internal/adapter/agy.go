package adapter

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

type Agy struct {
	command       []string
	Home          string // optional login home for the agy child process
	AllowCommands bool   // workspace_write: replace command(*) with agyAllowCommands
}

// agyAllowCommands are the terminal commands a workspace_write job may run
// when AllowCommands is set. agyDenyCommands stay denied even then.
//
// UNVERIFIED (U19): command(<prefix>) matching is taken from the CLI's bundled
// automation skill ("command(gh pr list)"). Not confirmed on a live run: deny
// vs allow precedence, what happens to unmatched commands in print mode
// (toolPermission=request-review), and how compound commands (&&, |, ;) and
// trailing arguments are matched. A prefix cannot restrict trailing arguments
// (gofmt -w <path>, git diff --output=<path>), and go test runs code the job
// wrote. The terminal sandbox is unavailable on hosts that restrict user
// namespaces, so these rules are the only limit there; live logs there show
// the check as unsandboxed(<whole command line>), compound commands included,
// so "git status && rm -rf x" may pass an allow prefix. Hence off by default.
var (
	agyAllowCommands = []string{
		"git status", "git diff", "git log", "git show", "git add", "git commit",
		"go test", "go vet", "go build", "gofmt", "node --check",
		"ls", "grep", "cat", "head", "tail", "wc", "pwd",
	}
	agyDenyCommands = []string{
		"git push", "git remote", "git config", "git fetch", "git pull", "git clone", "git submodule", "git credential",
		"go get", "go install", "go run",
		"rm", "sudo", "curl", "wget", "ssh", "scp", "rsync", "nc",
	}
)

func agyCommandRules(cmds []string) []string {
	out := make([]string, len(cmds))
	for i, c := range cmds {
		out[i] = "command(" + c + ")"
	}
	return out
}

func NewAgy(command []string) *Agy {
	if len(command) == 0 {
		command = []string{"agy"}
	}
	return &Agy{command: command}
}

func (a *Agy) Build(r Run) (Command, error) {
	if err := store.ValidateAgentSessionID(r.sessionID()); err != nil {
		return Command{}, err
	}
	// UNVERIFIED: confirm effective tool restrictions on the logged-in server host.
	allow := []string{}
	deny := []string{"mcp(*)", "execute_url(*)", "download_url(*)"}
	switch {
	case r.Job.Permission != store.PermWorkspaceWrite:
		// UNVERIFIED: agy must match this recursive glob against resolved paths
		// and reject traversal and symlink targets outside the allowed directory.
		dir := filepath.ToSlash(filepath.Clean(r.Job.Workdir))
		if filepath.IsAbs(r.Job.Workdir) && !strings.ContainsAny(dir, "*?[]{}()!\\") {
			allow = append(allow, "read_file("+filepath.ToSlash(filepath.Join(r.Job.Workdir, "**"))+")")
		}
		deny = append(deny, "command(*)", "write_file(*)")
	case a.AllowCommands:
		allow = agyCommandRules(agyAllowCommands)
		deny = append(deny, agyCommandRules(agyDenyCommands)...)
	default:
		deny = append(deny, "command(*)")
	}
	settings, _ := json.Marshal(map[string]any{"permissions": map[string][]string{"allow": allow, "deny": deny}})
	effort := "medium"
	switch r.Job.Tier {
	case "light":
		effort = "low"
	case "deep":
		effort = "high"
	}
	args := append([]string{}, a.command...)
	args = append(args, "--no-server", "--disable-slash-commands", "--sandbox", "--settings", string(settings), "--effort", effort, "--output-format", "json")
	if r.Job.Permission == store.PermWorkspaceWrite {
		args = append(args, "--mode", "accept-edits")
	}
	if r.Job.Mode == store.ModeResume {
		if r.sessionID() == "" {
			return Command{}, fmt.Errorf("agy: resume requires a conversation id")
		}
		args = append(args, "--conversation", r.sessionID())
	}
	if r.Job.ResolvedModel != "" {
		args = append(args, "--model", r.Job.ResolvedModel)
	}
	if r.ArtifactDir != "" && r.Job.Permission == store.PermWorkspaceWrite {
		args = append(args, "--add-dir", r.ArtifactDir)
	} else if r.Job.Permission == store.PermReadOnly && r.Job.Kind == store.KindReview && filepath.IsAbs(r.ReviewArtifactDir) {
		// UNVERIFIED: confirm workspace reads and deny-rule precedence with --add-dir.
		args = append(args, "--add-dir", r.ReviewArtifactDir)
	}
	if len(r.Job.OutputSchema) > 0 {
		args = append(args, "--json-schema", string(r.Job.OutputSchema))
	}
	env := []string{"GEMINI_FORCE_FILE_STORAGE=true"}
	if a.Home != "" {
		env = append(env, "HOME="+a.Home)
	}
	return Command{Dir: r.Job.Workdir, Args: append(args, "-p", r.Prompt), Env: env}, nil
}

var agyLimits = compilePatterns(nil)

func (a *Agy) Parse(r Run, exit int, stdout, stderr, _ []byte) Result {
	var v struct {
		ID            string `json:"conversation_id"`
		Status        string
		Response      string
		Error         string
		Usage         map[string]any
		DeniedActions []struct {
			Action string `json:"action"`
		} `json:"denied_actions"`
	}
	err := json.Unmarshal(stdout, &v)
	out := Result{SessionID: v.ID, Text: v.Response, Details: map[string]any{"usage": v.Usage}}
	switch {
	// json_schema can echo the requested schema even when no answer was produced.
	case err == nil && len(v.DeniedActions) > 0 && strings.TrimSpace(v.Response) == "":
		out.ErrorClass = store.ErrClassPermissionDenied
		out.Message = "agy produced no response after a tool permission denial"
		if action := v.DeniedActions[0].Action; action != "" {
			out.Message += ": " + action
		}
	case exit != 0:
		out.ErrorClass = "nonzero_exit"
		out.Message = fmt.Sprintf("agy exit %d: %s", exit, v.Error)
	case err != nil || v.Status == "":
		return Result{ErrorClass: "bad_output", Message: "invalid agy JSON or missing status"}
	// UNVERIFIED: SUCCESS on agy 1.6.4 with Gemini Helium.
	case strings.EqualFold(v.Status, "SUCCESS") && v.Error == "":
		out.OK = true
		return out
	default:
		out.ErrorClass = "agent_error"
		out.Message = "agy " + v.Status + ": " + v.Error
	}
	// v.Response is the model's answer and is never checked (M-4).
	if matchesAny(agyLimits, v.Error, string(stderr)) {
		out.ErrorClass = store.ErrClassRateLimited
	}
	return out
}
