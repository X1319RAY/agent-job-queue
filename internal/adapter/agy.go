package adapter

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

type Agy struct {
	command []string
	Home    string // optional login home for the agy child process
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
	mode := "plan"
	// UNVERIFIED: confirm effective tool restrictions on the logged-in DW host.
	deny := []string{"command(*)", "mcp(*)", "execute_url(*)", "download_url(*)"}
	if r.Job.Permission == store.PermWorkspaceWrite {
		mode = "accept-edits"
	} else {
		deny = append(deny, "write_file(*)")
	}
	settings, _ := json.Marshal(map[string]any{"permissions": map[string][]string{"allow": {}, "deny": deny}})
	effort := "medium"
	switch r.Job.Tier {
	case "light":
		effort = "low"
	case "deep":
		effort = "high"
	}
	args := append([]string{}, a.command...)
	args = append(args, "--no-server", "--disable-slash-commands", "--sandbox", "--mode", mode, "--settings", string(settings), "--effort", effort, "--output-format", "json")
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
		ID       string `json:"conversation_id"`
		Status   string
		Response string
		Error    string
		Usage    map[string]any
	}
	err := json.Unmarshal(stdout, &v)
	out := Result{SessionID: v.ID, Text: v.Response, Details: map[string]any{"usage": v.Usage}}
	switch {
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
