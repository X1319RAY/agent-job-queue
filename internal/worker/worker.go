// Package worker claims jobs from the API, runs the matching CLI, and reports
// the result. Success is judged from the process exit code and the CLI's
// structured output, plus artifact and schema checks — never from the agent's
// own claim that it is done.
package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
	"github.com/X1319RAY/agent-job-queue/internal/client"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

type Config struct {
	configPath        string // local configuration source, when loaded from a file
	Client            *client.Client
	Adapters          map[string]adapter.Adapter // agent name -> adapter
	Timeouts          map[string]time.Duration   // agent name -> process timeout
	DataDir           string                     // outbox, logs, locks
	ArtifactsDir      string                     // <job_id>/attempt-<n>/ and <job_id>/final/
	AllowedWorkdirs   []string                   // a job's workdir must be inside one of these
	HeartbeatInterval time.Duration
	PollInterval      time.Duration
	// Concurrency limits the jobs that may write (permission workspace_write)
	// running at once. read_only jobs do not count against it.
	Concurrency int
	// ReadOnlyConcurrency is a separate safety limit for read_only jobs.
	ReadOnlyConcurrency int
	Logger              *slog.Logger
}

// DefaultReadOnlyConcurrency is the read_only limit when none is set. It is
// high because read_only jobs are not meant to be limited; it only stops a
// flood of jobs from starting dozens of CLI processes.
const DefaultReadOnlyConcurrency = 8

type Worker struct {
	cfg      Config
	agents   []string
	log      *slog.Logger
	outboxMu sync.Mutex
}

var (
	errLeaseLost = errors.New("lease lost")
	errTimeout   = errors.New("timeout")
)

func New(cfg Config) (*Worker, error) {
	if cfg.Client == nil || len(cfg.Adapters) == 0 {
		return nil, fmt.Errorf("worker: client and at least one adapter are required")
	}
	if cfg.DataDir == "" || cfg.ArtifactsDir == "" {
		return nil, fmt.Errorf("worker: data_dir and artifacts_dir are required")
	}
	if len(cfg.AllowedWorkdirs) == 0 {
		return nil, fmt.Errorf("worker: allowed_workdirs must list at least one directory")
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = 30 * time.Second
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 10 * time.Second
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	if cfg.ReadOnlyConcurrency <= 0 {
		cfg.ReadOnlyConcurrency = DefaultReadOnlyConcurrency
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Timeouts == nil {
		cfg.Timeouts = map[string]time.Duration{}
	}
	for _, d := range []string{cfg.DataDir, cfg.ArtifactsDir, filepath.Join(cfg.DataDir, "outbox")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	w := &Worker{cfg: cfg, log: cfg.Logger}
	for name := range cfg.Adapters {
		w.agents = append(w.agents, name)
	}
	return w, nil
}

// Run polls until ctx is cancelled. Jobs that may write (workspace_write) run
// at most Concurrency at a time; read_only jobs run beside them, up to their
// own ReadOnlyConcurrency. When one kind is full, the worker asks the server
// for the other kind only, so a waiting write job never holds up reads.
// Lane order and session locks are still enforced by the server's claim.
func (w *Worker) Run(ctx context.Context) error {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		running = map[string]int{}
		freed   = make(chan struct{}, 1) // a job finished; claim again now
	)
	defer wg.Wait()
	limits := map[string]int{store.PermReadOnly: w.cfg.ReadOnlyConcurrency, store.PermWorkspaceWrite: w.cfg.Concurrency}
	// Model lists are gathered once per start, beside polling (agy may be slow).
	wg.Add(1)
	go func() {
		defer wg.Done()
		w.reportModels(ctx)
	}()
	for ctx.Err() == nil {
		var perms []string
		mu.Lock()
		for _, p := range []string{store.PermReadOnly, store.PermWorkspaceWrite} {
			if running[p] < limits[p] {
				perms = append(perms, p)
			}
		}
		mu.Unlock()
		switch len(perms) {
		case 0: // every slot busy: wait for a job to finish
			select {
			case <-ctx.Done():
			case <-freed:
			}
			continue
		case len(limits):
			perms = nil // no filter; also keeps older servers working
		}
		j, err := w.claim(ctx, perms)
		if err != nil {
			w.log.Warn("poll failed", "err", err)
		}
		if j == nil {
			jitter := time.Duration(rand.Int64N(int64(w.cfg.PollInterval)/5 + 1))
			select {
			case <-ctx.Done():
			case <-freed:
			case <-time.After(w.cfg.PollInterval + jitter):
			}
			continue
		}
		slot := slotOf(j.Permission)
		mu.Lock()
		running[slot]++
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.runJob(ctx, *j)
			mu.Lock()
			running[slot]--
			mu.Unlock()
			select {
			case freed <- struct{}{}:
			default:
			}
		}()
	}
	return nil
}

// slotOf is the limit a job counts against: anything but read_only writes.
func slotOf(permission string) string {
	if permission == store.PermReadOnly {
		return store.PermReadOnly
	}
	return store.PermWorkspaceWrite
}

// RunOnce flushes the outbox, then claims and runs at most one job of any permission.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	j, err := w.claim(ctx, nil)
	if err != nil || j == nil {
		return false, err
	}
	w.runJob(ctx, *j)
	return true, nil
}

// claim flushes the outbox, then claims one job with one of perms (nil: any).
// It claims nothing while a quarantine marker exists (see protect.go).
func (w *Worker) claim(ctx context.Context, perms []string) (*store.Job, error) {
	w.FlushOutbox(ctx)
	if m := w.quarantined(); m != "" {
		return nil, fmt.Errorf("in quarantine: inspect the affected working tree, then delete %s", m)
	}
	roots, err := w.allowedWorkdirs()
	if err != nil {
		return nil, err
	}
	return w.cfg.Client.Claim(ctx, w.agents, perms, claimRoots(roots), roots)
}

// failure is reported with error_class; result may carry partial output.
type failure struct {
	class, msg string
	retryAfter time.Duration
	result     map[string]any
	session    string
}

func (w *Worker) runJob(ctx context.Context, j store.Job) {
	log := w.log.With("job", j.ID, "kind", j.Kind, "agent", j.Agent, "attempt", j.Attempt)
	log.Info("running")
	jobDir := filepath.Join(w.cfg.ArtifactsDir, j.ID)
	attemptDir := filepath.Join(jobDir, fmt.Sprintf("attempt-%d", j.Attempt))
	finalDir := filepath.Join(jobDir, "final")
	logDir := filepath.Join(w.cfg.DataDir, "logs", j.ID, fmt.Sprintf("attempt-%d", j.Attempt))

	result, f, leaseLost := w.execute(ctx, j, attemptDir, finalDir, logDir)
	if leaseLost {
		// The server has already moved on (cancelled, or the lease expired and the
		// job was requeued). Reporting would be rejected, so only log it.
		log.Warn("lease lost; result discarded")
		return
	}
	if f != nil {
		log.Warn("attempt failed", "class", f.class, "msg", f.msg)
		body := map[string]any{"attempt": j.Attempt, "error_class": f.class, "error_message": truncate(f.msg, 4000)}
		if f.retryAfter > 0 {
			body["retry_after_seconds"] = (f.retryAfter + time.Second - 1) / time.Second
		}
		if f.result != nil {
			body["result"] = f.result
		}
		if f.session != "" {
			body["agent_session_id"] = f.session
		}
		w.report(ctx, outboxEntry{Kind: "fail", JobID: j.ID, Attempt: j.Attempt, Body: mustJSON(body)})
		return
	}
	body := map[string]any{"attempt": j.Attempt, "result": result}
	if s, _ := result["agent_session_id"].(string); s != "" {
		body["agent_session_id"] = s
	}
	e := outboxEntry{Kind: "complete", JobID: j.ID, Attempt: j.Attempt, Body: mustJSON(body)}
	if _, err := os.Stat(attemptDir); err == nil {
		e.PromoteFrom, e.PromoteTo = attemptDir, finalDir
	}
	w.report(ctx, e)
	log.Info("succeeded")
}

// execute runs one attempt. It returns either a result or a failure, or leaseLost.
func (w *Worker) execute(ctx context.Context, j store.Job, attemptDir, finalDir, logDir string) (map[string]any, *failure, bool) {
	ad, ok := w.cfg.Adapters[j.Agent]
	if !ok {
		return nil, &failure{class: "unsupported_agent", msg: "no adapter for agent " + j.Agent}, false
	}
	if err := w.checkCurrentWorkdir(j.Workdir); err != nil {
		return nil, &failure{class: "forbidden_workdir", msg: err.Error()}, false
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, &failure{class: "internal", msg: err.Error()}, false
	}
	artDir := ""
	if j.Permission == store.PermWorkspaceWrite {
		artDir = attemptDir
		_ = os.RemoveAll(artDir) // leftovers from a crashed run of this same attempt
		if err := os.MkdirAll(artDir, 0o755); err != nil {
			return nil, &failure{class: "internal", msg: err.Error()}, false
		}
	}

	sessionID := ""
	switch {
	case j.Mode == store.ModeResume:
		sessionID = j.AgentSessionID
	case j.Agent == "claude":
		sessionID = uuid.NewString() // the worker decides the id up front
	}
	if err := store.ValidateAgentSessionID(sessionID); err != nil {
		return nil, &failure{class: "invalid_session_id", msg: err.Error()}, false
	}
	if sessionID != "" {
		release, err := acquireLock(filepath.Join(w.cfg.DataDir, "locks"), "session-"+sessionID, w.timeout(j.Agent)+10*time.Minute)
		if err != nil {
			return nil, &failure{class: store.ErrClassSessionBusy, msg: err.Error()}, false
		}
		defer release()
	}

	var snap gitSnapshot
	commit := j.Permission == store.PermWorkspaceWrite && slices.Contains(j.Ops, store.OpCommit)
	if commit {
		var err error
		if snap, err = jobSnapshot(ctx, j.Workdir, filepath.Join(filepath.Dir(attemptDir), "git-snapshot.json")); err != nil {
			return nil, &failure{class: "commit_failed", msg: errNotRepo.Error() + ": " + err.Error()}, false
		}
	}
	prompt := buildPrompt(j, artDir)
	if commit {
		prompt += existingChangesNote(snap)
	}
	run := adapter.Run{Job: j, Prompt: prompt, SessionID: sessionID, ArtifactDir: artDir,
		OutputFile: filepath.Join(logDir, "last_message.txt")}
	if j.Agent == "agy" && j.Kind == store.KindReview && j.Permission == store.PermReadOnly {
		// The workflow sets ParentID to the produce or fix job under review.
		// Build the path locally, independent of the prompt and result JSON.
		if id, err := uuid.Parse(j.ParentID); err == nil && id.String() == j.ParentID {
			run.ReviewArtifactDir, err = filepath.Abs(filepath.Join(w.cfg.ArtifactsDir, j.ParentID, "final"))
			if err != nil {
				return nil, &failure{class: "internal", msg: err.Error()}, false
			}
		}
	}
	if len(j.OutputSchema) > 0 {
		run.SchemaFile = filepath.Join(logDir, "output_schema.json")
		if err := os.WriteFile(run.SchemaFile, j.OutputSchema, 0o600); err != nil {
			return nil, &failure{class: "internal", msg: err.Error()}, false
		}
	}
	cmd, err := ad.Build(run)
	if err != nil {
		return nil, &failure{class: "build_failed", msg: err.Error()}, false
	}
	if err := adapter.CheckForbidden(cmd.Args); err != nil {
		return nil, &failure{class: "forbidden_flag", msg: err.Error()}, false
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timeoutCtx, cancelTimeout := context.WithTimeoutCause(runCtx, w.timeout(j.Agent), errTimeout)
	defer cancelTimeout()

	var hbWG sync.WaitGroup
	hbCtx, stopHB := context.WithCancel(runCtx)
	onStart := func() {
		hbWG.Add(1)
		go func() {
			defer hbWG.Done()
			w.heartbeatLoop(hbCtx, j, sessionID, func() { cancel(errLeaseLost) })
		}()
	}
	env := jobEnv(j, w.cfg.DataDir)
	roots, err := w.allowedWorkdirs()
	if err == nil {
		err = checkWorkdir(j.Workdir, roots)
	}
	if err != nil {
		stopHB()
		return nil, &failure{class: "forbidden_workdir", msg: err.Error()}, false
	}
	// Only write jobs are compared: read_only jobs cannot write files.
	var scan []string
	var before protectedSnapshot
	if j.Permission == store.PermWorkspaceWrite {
		if scan, err = scanDirs(j.Workdir, roots); err != nil {
			stopHB()
			return nil, &failure{class: "forbidden_workdir", msg: err.Error()}, false
		}
		before = snapshotProtected(scan)
	}
	pr := runProcess(timeoutCtx, cmd, env, logDir, onStart)
	stopHB()
	hbWG.Wait()

	// Checked whatever the outcome: the files exist even if the run failed.
	var changes []protectedChange
	if scan != nil {
		changes = diffProtected(before, snapshotProtected(scan))
	}
	var pf *failure
	blocked := atLevel(changes, levelBlock)
	if len(blocked) > 0 {
		pf = w.holdClaims(j, changes, blocked, sessionID)
	} else if failed := atLevel(changes, levelFail); len(failed) > 0 {
		pf = w.failInstructions(j, changes, failed, sessionID)
	}
	leaseLost := errors.Is(context.Cause(runCtx), errLeaseLost)
	if pf != nil && !leaseLost {
		return nil, pf, false
	}
	var result map[string]any
	var f *failure
	if !leaseLost {
		result, f, leaseLost = w.evaluate(ctx, timeoutCtx, j, ad, run, pr, sessionID, artDir, finalDir, logDir)
	}
	if commit && f == nil && !leaseLost && result != nil {
		// The CLI can exit before the heartbeat sees a cancellation.
		err := w.cfg.Client.Heartbeat(ctx, j.ID, j.Attempt, false, sessionID)
		switch {
		case errors.Is(err, client.ErrConflict):
			leaseLost = true
		case err != nil:
			f = &failure{class: "commit_failed", msg: "check lease before commit: " + err.Error(), result: result, session: sessionID}
			result = nil
		}
	}
	if leaseLost {
		if commit && len(blocked) == 0 {
			marker, err := w.writeQuarantine(j, "interrupted_commit", nil)
			if err != nil {
				w.log.Error("could not record interrupted commit", "job", j.ID, "workdir", j.Workdir, "marker", marker, "err", err)
			} else {
				w.log.Warn("commit interrupted; inspect the working tree before clearing quarantine",
					"job", j.ID, "workdir", j.Workdir, "marker", marker)
			}
		}
		return nil, nil, true
	}
	if commit && f == nil && result != nil {
		var decision commitDecision
		if text, ok := result["text"].(string); ok {
			var found bool
			if text, decision, found = parseCommitDecision(text); found {
				result["text"] = text
			}
		}
		c, err := commitJob(ctx, snap, j.Workdir, j.Title, j.ID, decision)
		var overlap *dirtyOverlap
		switch {
		case errors.As(err, &overlap):
			f = &failure{class: store.ErrClassDirtyOverlap, msg: err.Error(), result: result, session: sessionID}
			result = nil
		case err != nil:
			f = &failure{class: "commit_failed", msg: err.Error(), result: result, session: sessionID}
			result = nil
		case len(c.Paths) == 0:
			f = &failure{class: store.ErrClassNothingToCommit, msg: "the job finished without changing any file to commit", result: result, session: sessionID}
			result = nil
		default:
			result["commit"] = c
		}
	}
	if len(changes) > 0 {
		if f != nil {
			if f.result == nil {
				f.result = map[string]any{}
			}
			f.result["protected_changes"] = changes
		} else if result != nil {
			result["protected_changes"] = changes
		}
	}
	return result, f, leaseLost
}

// childEnv is the allow-listed environment every CLI process gets. It is
// non-nil even if the parent has none of the allowed variables.
func childEnv() []string {
	env := make([]string, 0)
	for _, key := range []string{
		"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TERM",
		"TMPDIR", "TMP", "TEMP", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
		"CODEX_HOME", "CLAUDE_CONFIG_DIR", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
		"SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "HOMEDRIVE", "HOMEPATH",
	} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// jobEnv is the CLI's environment for job j. Only a job marked push keeps
// the git credential helper and the gh login; for every other job git has
// no helper (an empty credential.helper resets the list from all config
// files) and gh reads an empty config directory, so opening the network with
// the network mark does not also let the job push (ADR-0019). A job can still
// read credential files directly: this is a barrier, not a sandbox.
func jobEnv(j store.Job, dataDir string) []string {
	env := childEnv()
	if slices.Contains(j.Ops, store.OpPush) {
		return env
	}
	empty := filepath.Join(dataDir, "no-credentials")
	_ = os.MkdirAll(empty, 0o700)
	return append(env,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=",
		"GH_CONFIG_DIR="+empty, "GIT_TERMINAL_PROMPT=0")
}

// modelLists collects each enabled agent's model list. Adapters that cannot
// list models report the built-in suggestions.
func (w *Worker) modelLists(ctx context.Context) map[string]store.AgentModels {
	out := map[string]store.AgentModels{}
	env := childEnv()
	for name, ad := range w.cfg.Adapters {
		if l, ok := ad.(adapter.ModelLister); ok {
			out[name] = l.ListModels(ctx, env, w.cfg.DataDir)
		} else {
			list := store.AgentModels{Source: "builtin", Models: []store.ModelInfo{}}
			for _, id := range adapter.BuiltinModels[name] {
				list.Models = append(list.Models, store.ModelInfo{ID: id})
			}
			out[name] = list
		}
		if e := out[name].Error; e != "" {
			w.log.Warn("model list unavailable, using built-in list", "agent", name, "err", e)
		}
	}
	return out
}

// reportModels sends the model lists once at startup. Failure only logs: an
// older server answers 404, and the lists are suggestions for people.
func (w *Worker) reportModels(ctx context.Context) {
	lists := w.modelLists(ctx)
	if ctx.Err() != nil {
		return
	}
	if err := w.cfg.Client.ReportModels(ctx, lists); err != nil {
		w.log.Warn("model list report failed", "err", err)
		return
	}
	w.log.Info("model lists reported", "agents", len(lists))
}

// evaluate judges a finished run from its exit, output and artifacts.
func (w *Worker) evaluate(ctx, timeoutCtx context.Context, j store.Job, ad adapter.Adapter, run adapter.Run, pr procResult,
	sessionID, artDir, finalDir, logDir string) (map[string]any, *failure, bool) {
	switch cause := context.Cause(timeoutCtx); {
	case errors.Is(cause, errLeaseLost):
		return nil, nil, true
	case errors.Is(cause, errTimeout):
		return nil, &failure{class: "timeout", msg: fmt.Sprintf("killed after %s", w.timeout(j.Agent)), session: sessionID}, false
	case ctx.Err() != nil:
		return nil, &failure{class: "worker_shutdown", msg: "worker stopped during the run"}, false
	}
	if pr.startErr != nil {
		return nil, &failure{class: "spawn_failed", msg: pr.startErr.Error()}, false
	}

	outFile, _ := os.ReadFile(run.OutputFile)
	res := ad.Parse(run, pr.exitCode, pr.stdout, pr.stderr, outFile)
	if err := store.ValidateAgentSessionID(res.SessionID); err != nil {
		return nil, &failure{class: "invalid_session_id", msg: err.Error()}, false
	}
	if res.SessionID == "" {
		res.SessionID = sessionID
	}
	result := map[string]any{"text": res.Text, "exit_code": pr.exitCode, "agent": res.Details,
		"agent_session_id": res.SessionID, "log_dir": logDir}
	if usage, ok := res.Details["usage"].(map[string]any); ok {
		u := map[string]any{}
		for _, k := range []string{"input_tokens", "cached_input_tokens", "output_tokens"} {
			if v, ok := usage[k].(float64); ok {
				u[k] = v
			}
		}
		if v, ok := usage["cache_read_input_tokens"].(float64); ok {
			u["cached_input_tokens"] = v
		}
		if len(u) > 0 {
			result["usage"] = u
		}
	}
	if asksForSignal(j) {
		if text, sig := splitSignal(res.Text); sig != nil {
			result["text"], result["session_signal"] = text, sig
		}
	}
	if res.Model != "" {
		result["model"], result["model_source"] = res.Model, "cli"
	} else if j.ResolvedModel != "" {
		result["model"], result["model_source"] = j.ResolvedModel, "resolved"
	}
	if !res.OK {
		return nil, &failure{class: res.ErrorClass, msg: res.Message, retryAfter: res.RetryAfter, result: result, session: res.SessionID}, false
	}

	// Deliverables are checked by the worker, not taken on the agent's word.
	arts, err := listArtifacts(artDir)
	if err != nil {
		return nil, &failure{class: "internal", msg: err.Error()}, false
	}
	for _, want := range j.ExpectedArtifacts {
		if _, ok := arts[want]; !ok {
			return nil, &failure{class: "artifact_missing", msg: "expected artifact not produced: " + want, result: result, session: res.SessionID}, false
		}
	}
	if len(j.OutputSchema) > 0 {
		out, err := adapter.ExtractJSON(res.Text)
		if err == nil {
			err = validateSchema(j.OutputSchema, out)
		}
		if err != nil {
			return nil, &failure{class: "schema_invalid", msg: err.Error(), result: result, session: res.SessionID}, false
		}
		result["output"] = out
	}
	list := []map[string]any{}
	for _, a := range sortedKeys(arts) {
		list = append(list, arts[a])
	}
	result["artifacts"] = list
	if artDir != "" {
		result["artifact_dir"] = finalDir
	}
	return result, nil, false
}

func (w *Worker) timeout(agent string) time.Duration {
	if d, ok := w.cfg.Timeouts[agent]; ok && d > 0 {
		return d
	}
	return time.Hour
}

func (w *Worker) heartbeatLoop(ctx context.Context, j store.Job, session string, leaseLost func()) {
	send := func(started bool) {
		err := w.cfg.Client.Heartbeat(ctx, j.ID, j.Attempt, started, session)
		if errors.Is(err, client.ErrConflict) {
			leaseLost()
		} else if err != nil && ctx.Err() == nil {
			w.log.Warn("heartbeat failed", "job", j.ID, "err", err)
		}
	}
	send(true)
	t := time.NewTicker(w.cfg.HeartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			send(false)
		}
	}
}

func buildPrompt(j store.Job, artDir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[ajq job %s, %s, attempt %d]\n\n%s", j.ID, j.Kind, j.Attempt, j.SessionPreamble)
	if j.SessionPreamble != "" {
		b.WriteString("\n\n")
	}
	b.WriteString(j.Prompt)
	if artDir != "" {
		fmt.Fprintf(&b, "\n\nWrite this job's deliverable files into this directory: %s", artDir)
		if len(j.ExpectedArtifacts) > 0 {
			fmt.Fprintf(&b, "\nRequired files (relative to that directory): %s", strings.Join(j.ExpectedArtifacts, ", "))
		}
	}
	// Notes from the worker about the job's structured marks (never from the prompt).
	if slices.Contains(j.Ops, store.OpCommit) {
		b.WriteString("\n\n[ajq commit] The worker commits this job's changes after a successful run. Do not commit yourself.")
	}
	if slices.Contains(j.Ops, store.OpPush) {
		b.WriteString("\n\n[ajq push] This job carries the push mark, which only the queue owner can approve; the worker grants push, tag and release for this run only. Do only the push, tag or release the job asks for.")
	}
	if asksForSignal(j) {
		b.WriteString(`

[ajq session]
This job continues a long-running session. If you judge that this session should be replaced by a fresh one
— your understanding of earlier context is confused, the task's premises have changed substantially,
or the conversation has grown too large to work reliably — finish your normal answer, then add one final line:
AJQ-SESSION-ROTATE: {"reason": "confusion|premise_change|context_bloat|other", "detail": "<one sentence>"}
Do not add this line otherwise. It does not stop or change this job.`)
	}
	return b.String()
}

// existingChangesNote tells a commit job which files already had
// uncommitted changes and how to say what to do with them.
func existingChangesNote(snap gitSnapshot) string {
	if len(snap.dirty) == 0 {
		return ""
	}
	paths := make([]string, 0, len(snap.dirty))
	for p := range snap.dirty {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	if len(paths) > 50 {
		paths = append(paths[:50], fmt.Sprintf("... (%d more)", len(paths)-50))
	}
	return `

[ajq commit: existing changes]
These files already had uncommitted changes when this job started (paths relative to the repository root):
- ` + strings.Join(paths, "\n- ") + `
They may be the user's work or an earlier job's leftovers. You may work on top of them. Decide for each:
include it in this job's commit if it belongs to this work, or leave it uncommitted. In a file you leave,
the worker commits only your own changes, if they can be separated from the existing ones.
End your answer with one line:
AJQ-COMMIT: {"include": ["<path>", ...], "leave": [{"path": "<path>", "reason": "<why it stays uncommitted>"}]}
If you leave any file uncommitted, also write in your report which files and why.`
}

func asksForSignal(j store.Job) bool {
	return j.LaneID != "" && j.LaneOp == "" && len(j.OutputSchema) == 0
}
func splitSignal(text string) (string, *store.SessionSignal) {
	v := strings.TrimRight(text, "\r\n")
	i := strings.LastIndexByte(v, '\n') + 1
	raw, ok := strings.CutPrefix(v[i:], "AJQ-SESSION-ROTATE: ")
	var sig store.SessionSignal
	if !ok || json.Unmarshal([]byte(raw), &sig) != nil || !sig.Valid() {
		return text, nil
	}
	sig.Rotate = true
	return strings.TrimRight(v[:i], "\r\n"), &sig
}

// allowedWorkdirs reads a fresh snapshot at each decision point. Failed
// reads never fall back to the startup allowlist.
func (w *Worker) allowedWorkdirs() ([]string, error) {
	roots := w.cfg.AllowedWorkdirs
	if w.cfg.configPath != "" {
		fc, err := readFileConfig(w.cfg.configPath)
		if err != nil {
			return nil, fmt.Errorf("reload worker config: %w", err)
		}
		roots = fc.AllowedWorkdirs
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("allowed_workdirs must list at least one directory")
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			return nil, fmt.Errorf("allowed_workdirs must contain absolute paths: %q", root)
		}
	}
	return roots, nil
}

func (w *Worker) checkCurrentWorkdir(workdir string) error {
	roots, err := w.allowedWorkdirs()
	if err != nil {
		return err
	}
	return checkWorkdir(workdir, roots)
}

// claimRoots is what the worker tells the server it may run in: each allowed
// root as written and, when different, with symlinks resolved, because a job
// may name either form. checkWorkdir still decides before anything runs.
func claimRoots(roots []string) []string {
	out := make([]string, 0, 2*len(roots))
	for _, r := range roots {
		out = append(out, r)
		if real, err := filepath.EvalSymlinks(r); err == nil && real != r {
			out = append(out, real)
		}
	}
	return out
}

// checkWorkdir requires workdir to exist and to be inside one of roots, after
// resolving symlinks. The job text cannot widen this.
func checkWorkdir(workdir string, roots []string) error {
	if !filepath.IsAbs(workdir) {
		return fmt.Errorf("workdir must be absolute: %q", workdir)
	}
	wd, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		return fmt.Errorf("workdir: %w", err)
	}
	for _, r := range roots {
		root, err := filepath.EvalSymlinks(r)
		if err == nil && inside(root, wd) {
			return nil
		}
	}
	return fmt.Errorf("workdir %q is outside allowed_workdirs", workdir)
}

// inside reports whether path p is root or below it. Both must be resolved.
func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func listArtifacts(dir string) (map[string]map[string]any, error) {
	out := map[string]map[string]any{}
	if dir == "" {
		return out, nil
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		out[key] = map[string]any{"path": key, "bytes": n, "sha256": hex.EncodeToString(h.Sum(nil))}
		return nil
	})
	return out, err
}

func validateSchema(schema, doc json.RawMessage) error {
	sdoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return fmt.Errorf("output_schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("output_schema.json", sdoc); err != nil {
		return err
	}
	sch, err := c.Compile("output_schema.json")
	if err != nil {
		return fmt.Errorf("output_schema: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		return err
	}
	if err := sch.Validate(inst); err != nil {
		return fmt.Errorf("output does not match output_schema: %v", err)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	for i := 1; i < len(ks); i++ {
		for k := i; k > 0 && ks[k] < ks[k-1]; k-- {
			ks[k], ks[k-1] = ks[k-1], ks[k]
		}
	}
	return ks
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
