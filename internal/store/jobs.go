package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/workpath"
)

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidateAgentSessionID checks optional IDs before storage or use as CLI arguments.
func ValidateAgentSessionID(id string) error {
	if id != "" && !sessionIDRE.MatchString(id) {
		return validationErr("invalid agent_session_id")
	}
	return nil
}

var agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func validationErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrValidation, fmt.Sprintf(format, args...))
}

func validateNewJob(nj *NewJob) error {
	if strings.TrimSpace(nj.IdempotencyKey) == "" || len(nj.IdempotencyKey) > 200 {
		return validationErr("idempotency_key is required (max 200 chars)")
	}
	if nj.Tier != "" && !validTier(nj.Tier) {
		return validationErr("tier must be light, standard or deep")
	}
	if nj.Model != "" && !modelName.MatchString(nj.Model) {
		return validationErr("invalid model name")
	}
	nj.TargetWorker = strings.TrimSpace(nj.TargetWorker)
	nj.Title = strings.TrimSpace(nj.Title)
	if utf8.RuneCountInString(nj.Title) > 200 || strings.ContainsAny(nj.Title, "\r\n") {
		return validationErr("title must be one line of at most 200 characters")
	}
	if nj.Kind == "" {
		nj.Kind = KindProduce
	}
	if nj.Kind != KindProduce {
		return validationErr("only kind=produce can be submitted; review and fix jobs are created by the workflow")
	}
	if !agentNameRE.MatchString(nj.Agent) {
		return validationErr("agent must match %s", agentNameRE)
	}
	if nj.ReviewAgent != "" && !agentNameRE.MatchString(nj.ReviewAgent) {
		return validationErr("review_agent must match %s", agentNameRE)
	}
	if nj.Mode == "" {
		nj.Mode = ModeNew
	}
	switch nj.Mode {
	case ModeNew:
		if nj.AgentSessionID != "" {
			return validationErr("agent_session_id is only allowed with mode=resume")
		}
	case ModeResume:
		if err := ValidateAgentSessionID(nj.AgentSessionID); err != nil {
			return err
		}
		if nj.AgentSessionID == "" {
			return validationErr("mode=resume requires agent_session_id")
		}
	default:
		return validationErr("mode must be new or resume")
	}
	if nj.Permission != PermReadOnly && nj.Permission != PermWorkspaceWrite {
		return validationErr("permission must be read_only or workspace_write")
	}
	if strings.TrimSpace(nj.Workdir) == "" {
		return validationErr("workdir is required")
	}
	if strings.TrimSpace(nj.Prompt) == "" {
		return validationErr("prompt is required")
	}
	if len(nj.OutputSchema) > 0 {
		var obj map[string]any
		if err := json.Unmarshal(nj.OutputSchema, &obj); err != nil {
			return validationErr("output_schema must be a JSON object")
		}
	}
	for _, a := range nj.ExpectedArtifacts {
		if err := validateArtifactPath(a); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, op := range nj.Ops {
		if (op != OpPush && op != OpCommit && op != OpNetwork) || seen[op] {
			return validationErr("ops may hold %q, %q and %q, each once", OpPush, OpCommit, OpNetwork)
		}
		seen[op] = true
	}
	if seen[OpCommit] && nj.Permission != PermWorkspaceWrite {
		return validationErr("a commit job needs permission=workspace_write")
	}
	if seen[OpCommit] && seen[OpPush] {
		// The worker commits after the run, so a push in the same run would miss it.
		return validationErr("push and commit cannot be combined; submit them as separate jobs")
	}
	if seen[OpPush] && seen[OpNetwork] {
		return validationErr("push already includes network; drop the network mark")
	}
	// Codex opens the network only in its workspace-write sandbox; Claude
	// gets its web tools in either permission. agy has no switch for it.
	if seen[OpNetwork] && !(nj.Agent == "claude" || nj.Agent == "codex" && nj.Permission == PermWorkspaceWrite) {
		return validationErr("a network job needs agent claude, or codex with permission=workspace_write")
	}
	if seen[OpPush] && (nj.Permission != PermWorkspaceWrite || (nj.Agent != "claude" && nj.Agent != "codex")) {
		return validationErr("a push job needs permission=workspace_write and agent claude or codex")
	}
	if nj.MaxAttempts == 0 {
		nj.MaxAttempts = 3
	}
	if nj.MaxAttempts < 1 || nj.MaxAttempts > 20 {
		return validationErr("max_attempts must be between 1 and 20")
	}
	if nj.MaxReviewRounds == 0 {
		nj.MaxReviewRounds = defaultReviewRounds
	}
	if nj.MaxReviewRounds < 1 || nj.MaxReviewRounds > 10 {
		return validationErr("max_review_rounds must be between 1 and 10")
	}
	return nil
}

// validateArtifactPath accepts only relative, slash-separated paths that stay inside
// the artifact directory.
func validateArtifactPath(p string) error {
	if p == "" || strings.Contains(p, `\`) || strings.HasPrefix(p, "/") || strings.Contains(p, ":") {
		return validationErr("expected_artifacts entries must be relative slash-separated paths: %q", p)
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return validationErr("expected_artifacts entry escapes the artifact directory: %q", p)
	}
	return nil
}

// CreateJob inserts a produce job. If a job with the same idempotency key exists,
// it is returned unchanged and created is false.
func (s *Store) CreateJob(ctx context.Context, nj NewJob, actor string, requireApproval bool) (job Job, created bool, err error) {
	return s.CreateFor(ctx, nj, auth.Principal{Name: actor}, requireApproval)
}

func (s *Store) CreateFor(ctx context.Context, nj NewJob, p auth.Principal, requireApproval bool) (job Job, created bool, err error) {
	actor := p.Name
	if p.MCP {
		if nj.Project != "" || nj.Session != nil || nj.Model != "" || nj.AgentSessionID != "" || nj.ReviewAgent != "" || nj.OutputSchema != nil || nj.Kind != KindProduce || nj.Mode != ModeNew {
			return Job{}, false, validationErr("unsupported MCP proposal")
		}
		if len(nj.Ops) > 0 {
			return Job{}, false, validationErr("unsupported MCP proposal")
		}
		nj.AutoReview = new(bool)
		requireApproval = true
	}
	if slices.Contains(nj.Ops, OpPush) {
		// A push job always waits for the owner and is never reviewed by another run.
		nj.AutoReview = new(bool)
		requireApproval = true
	}
	raw, e := json.Marshal(struct {
		Job      NewJob
		Approval bool
	}{nj, requireApproval})
	if e != nil {
		return Job{}, false, validationErr("invalid job")
	}
	digest := sha256.Sum256(raw)
	state := StateQueued
	if requireApproval {
		state = StateAwaitingApproval
	}
	autoReview := true
	if nj.AutoReview != nil {
		autoReview = *nj.AutoReview
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var e error
		job, e = scanJob(tx.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE created_by=? AND request_key=?", actor, nj.IdempotencyKey))
		if e == nil {
			var hash []byte
			if err := tx.QueryRowContext(ctx, "SELECT request_hash FROM jobs WHERE id=?", job.ID).Scan(&hash); err != nil {
				return err
			}
			if !bytes.Equal(hash, digest[:]) {
				return ErrConflict
			}
			return nil
		}
		if e != sql.ErrNoRows {
			return e
		}
		if p.MCP {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE created_by=? AND state=?", actor, StateAwaitingApproval).Scan(&count); err != nil {
				return err
			}
			if count >= p.MaxPending {
				return ErrPending
			}
		}
		nj.TargetWorker = strings.TrimSpace(nj.TargetWorker)
		lane, e := s.resolveLane(ctx, tx, &nj, actor)
		if e != nil {
			return e
		}
		if err := validateNewJob(&nj); err != nil {
			return err
		}
		if nj.TargetWorker != "" && s.opts.IsWorker != nil && !s.opts.IsWorker(nj.TargetWorker) {
			return validationErr("target_worker %q is not a registered worker (a token with the worker scope)", nj.TargetWorker)
		}
		if nj.TargetWorker == "" && nj.Mode == ModeResume && nj.AgentSessionID != "" {
			// A session lives on the machine that ran it.
			w, err := sessionWorker(ctx, tx, nj.AgentSessionID)
			if err != nil {
				return err
			}
			nj.TargetWorker = w
		}
		if s.opts.Route != nil {
			w, err := s.opts.Route(nj.TargetWorker)
			if err != nil {
				return validationErr("%v", err)
			}
			nj.TargetWorker = w
		}
		if state == StateQueued && !p.LaneAdmin() {
			foreign, err := foreignSession(tx, nj, lane, actor)
			if err != nil {
				return err
			}
			if foreign {
				state = StateAwaitingApproval
			}
		}
		job, created, e = insertJob(ctx, tx, s.now(), jobRow{
			project: nj.Project, orchestrator: p.Orchestrator, delegates: p.Delegates, hash: digest[:], mcp: p.MCP, lane: lane, key: nj.IdempotencyKey, title: nj.Title, kind: nj.Kind, agent: nj.Agent, reviewAgent: nj.ReviewAgent,
			tier: nj.Tier, model: nj.Model, mode: nj.Mode, permission: nj.Permission, workdir: nj.Workdir, prompt: nj.Prompt,
			schema: nj.OutputSchema, artifacts: nj.ExpectedArtifacts, ops: nj.Ops, state: state,
			maxAttempts: nj.MaxAttempts, session: nj.AgentSessionID, autoReview: autoReview,
			maxReviewRounds: nj.MaxReviewRounds, createdBy: actor, target: nj.TargetWorker,
		})
		return e
	})
	return job, created, err
}

// foreignSession reports whether the job would continue a CLI session or
// lane that actor did not start: a lane created by someone else, or a
// resumed session whose recorded owner is someone else or unknown. Such jobs
// wait for approval instead of being queued.
func foreignSession(tx *sql.Tx, nj NewJob, lane, actor string) (bool, error) {
	if lane != "" {
		var creator string
		if err := tx.QueryRow("SELECT created_by FROM session_lanes WHERE id=?", lane).Scan(&creator); err != nil {
			return false, err
		}
		return creator != actor, nil
	}
	if nj.Mode != ModeResume {
		return false, nil
	}
	owner, ok, err := sessionOwner(tx, nj.AgentSessionID)
	return !ok || owner != actor, err
}

type jobRow struct {
	project                                                                               string
	orchestrator                                                                          bool
	delegates                                                                             map[string]*auth.ApproveLimits
	hash                                                                                  []byte
	mcp                                                                                   bool
	lane, op                                                                              string
	tier, model                                                                           string
	key, title, parent, root, kind, agent, reviewAgent, mode, permission, workdir, prompt string
	schema                                                                                json.RawMessage
	artifacts, ops                                                                        []string
	state, target, session, createdBy                                                     string
	maxAttempts, reviewRound, maxReviewRounds                                             int
	autoReview                                                                            bool
}

func insertJob(ctx context.Context, tx *sql.Tx, now int64, r jobRow) (Job, bool, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Job{}, false, err
	}
	if r.artifacts == nil {
		r.artifacts = []string{}
	}
	arts, _ := json.Marshal(r.artifacts)
	var ops any
	if len(r.ops) > 0 {
		b, _ := json.Marshal(r.ops)
		ops = string(b)
	}
	var schema any
	if len(r.schema) > 0 {
		schema = string(r.schema)
	}
	auto := 0
	if r.autoReview {
		auto = 1
	}
	// The legacy globally unique column uses a BLOB UUID for new rows,
	// disjoint from all existing TEXT keys. request_key holds the API key.
	if r.lane != "" {
		var name string
		if err := tx.QueryRowContext(ctx, "SELECT project FROM session_lanes WHERE id=?", r.lane).Scan(&name); err != nil {
			return Job{}, false, err
		}
		if r.project != "" && r.project != name {
			return Job{}, false, validationErr("project differs from session")
		}
		r.project = name
	}
	if r.project != "" && !laneName.MatchString(r.project) {
		return Job{}, false, validationErr("invalid project")
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO jobs (request_key,request_hash,mcp,id, idempotency_key, parent_id, root_id, kind, agent,
		review_agent, mode, permission, workdir, prompt, output_schema, expected_artifacts, state,
		max_attempts, target_worker, agent_session_id, auto_review, review_round, max_review_rounds,
		created_by, created_at, updated_at, title, tier, model,lane_id,lane_op,project)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(created_by,request_key) DO NOTHING`,
		r.key, r.hash, r.mcp, id.String(), []byte(id.String()), nullStr(r.parent), nullStr(r.root), r.kind, r.agent,
		nullStr(r.reviewAgent), r.mode, r.permission, r.workdir, r.prompt, schema, string(arts), r.state,
		r.maxAttempts, nullStr(r.target), nullStr(r.session), auto, r.reviewRound, r.maxReviewRounds,
		r.createdBy, now, now, nullStr(r.title), nullStr(r.tier), nullStr(r.model), nullStr(r.lane), nullStr(r.op), nullStr(r.project))
	if err != nil {
		return Job{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE created_by=? AND request_key=?`, r.createdBy, r.key))
		return j, false, err
	}
	if r.project != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_state(project) VALUES(?) ON CONFLICT(project) DO UPDATE SET done=0,round=CASE WHEN ? THEN 0 ELSE round END`, r.project, !r.orchestrator && r.root == "" && r.op == ""); err != nil {
			return Job{}, false, err
		}
	}
	if ops != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_ops (job_id, ops) VALUES (?, ?)`, id.String(), ops); err != nil {
			return Job{}, false, err
		}
	}
	j, err := getJob(ctx, tx, id.String())
	if err != nil {
		return Job{}, false, err
	}
	var detail any
	if r.state == StateAwaitingApproval && len(r.delegates) > 0 {
		eligible := []string{}
		for name, l := range r.delegates {
			if permits(l, j, r.mcp) {
				eligible = append(eligible, name)
			}
		}
		slices.Sort(eligible)
		detail = map[string]any{"eligible_delegates": eligible}
	}
	if err := addEvent(ctx, tx, now, id.String(), "created", "", r.state, 0, r.createdBy, detail); err != nil {
		return Job{}, false, err
	}
	return j, true, nil
}

type Approval struct {
	Basis  string `json:"basis"`
	Reason string `json:"reason"`
}

// Approve moves an awaiting_approval job to queued.
func (s *Store) Approve(ctx context.Context, id string, actor auth.Principal, detail Approval) (Job, error) {
	var out Job
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := getJob(ctx, tx, id)
		if err != nil {
			return err
		}
		// Only the owner approves a push, whatever other approval rights a token has.
		push := slices.Contains(j.Ops, OpPush)
		if push && !actor.Has(auth.ScopeTokensWrite) {
			return ErrForbidden
		}
		// Nobody approves their own job, except the owner's own push job: only
		// the owner may approve a push, so it would otherwise never run.
		if j.CreatedBy == actor.Name && !push {
			return ErrForbidden
		}
		if limits := actor.ApproveLimits; limits != nil {
			var mcp bool
			if err := tx.QueryRowContext(ctx, `SELECT mcp FROM jobs WHERE id=?`, id).Scan(&mcp); err != nil {
				return err
			}
			if !permits(limits, j, mcp) {
				return ErrForbidden
			}
			// Legacy proposals have no registration snapshot. Always apply current limits.
			var eligible bool
			if err := tx.QueryRowContext(ctx, `SELECT json_extract(detail,'$.eligible_delegates') IS NULL OR EXISTS
 (SELECT 1 FROM json_each(job_events.detail,'$.eligible_delegates') WHERE value=?)
 FROM job_events WHERE job_id=? AND type='created' ORDER BY id LIMIT 1`, actor.Name, id).Scan(&eligible); err != nil {
				return err
			}
			if !eligible {
				return ErrForbidden
			}
			if !autoBasis.MatchString(detail.Basis) {
				return validationErr("basis must be auto:<rule>")
			}
			if (limits.RequireReason || detail.Reason != "") && strings.TrimSpace(detail.Reason) == "" {
				return validationErr("reason is required")
			}
		}
		if utf8.RuneCountInString(detail.Basis) > 500 || utf8.RuneCountInString(detail.Reason) > 500 {
			return validationErr("basis and reason must each be at most 500 characters")
		}
		rule, auto := strings.CutPrefix(detail.Basis, "auto:")
		if detail.Basis != "manual" && (!auto || strings.TrimSpace(rule) == "") {
			return validationErr("basis must be manual or auto:<rule>")
		}
		if j.State != StateAwaitingApproval {
			return fmt.Errorf("%w: job is %s", ErrInvalidState, j.State)
		}
		now := s.now()
		if actor.Has(auth.ScopeTokensWrite) && j.Project != "" {
			if _, err := tx.ExecContext(ctx, "UPDATE project_state SET round=0 WHERE project=?", j.Project); err != nil {
				return err
			}
		}
		if err := setState(ctx, tx, now, j, StateQueued, "approved", actor.Name, detail); err != nil {
			return err
		}
		out, err = getJob(ctx, tx, id)
		return err
	})
	return out, err
}

// Cancel stops a job that has not finished. Cancelling a root also cancels its
// unfinished workflow children; cancelling a child escalates the workflow.
func (s *Store) Cancel(ctx context.Context, id, actor string) (Job, error) {
	var out Job
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := getJob(ctx, tx, id)
		if err != nil {
			return err
		}
		if isTerminal(j.State) {
			return fmt.Errorf("%w: job is %s", ErrInvalidState, j.State)
		}
		now := s.now()
		if err := cancelOne(ctx, tx, now, j, actor); err != nil {
			return err
		}
		if j.RootID == "" {
			rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs
				WHERE root_id = ? AND state NOT IN ('succeeded','dead','cancelled')`, j.ID)
			if err != nil {
				return err
			}
			children := []Job{}
			for rows.Next() {
				c, err := scanJob(rows)
				if err != nil {
					rows.Close()
					return err
				}
				children = append(children, c)
			}
			rows.Close()
			for _, c := range children {
				if err := cancelOne(ctx, tx, now, c, actor); err != nil {
					return err
				}
			}
		} else if err := escalate(ctx, tx, now, j.RootID, actor, "a workflow job was cancelled"); err != nil {
			return err
		}
		out, err = getJob(ctx, tx, id)
		return err
	})
	return out, err
}

func cancelOne(ctx context.Context, tx *sql.Tx, now int64, j Job, actor string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET lease_until = NULL, finished_at = ? WHERE id = ?`, now, j.ID); err != nil {
		return err
	}
	if err := setState(ctx, tx, now, j, StateCancelled, "cancelled", actor, nil); err != nil {
		return err
	}
	return finishLane(ctx, tx, now, j, StateCancelled, "cancelled", "", nil)
}

func isTerminal(state string) bool {
	return state == StateSucceeded || state == StateDead || state == StateCancelled
}

func setState(ctx context.Context, tx *sql.Tx, now int64, j Job, to, event, actor string, detail any) error {
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET state = ?, updated_at = ? WHERE id = ?`, to, now, j.ID); err != nil {
		return err
	}
	return addEvent(ctx, tx, now, j.ID, event, j.State, to, j.Attempt, actor, detail)
}

// sessionWorker returns the worker that last ran (or was aimed at) the
// session, or "" if none is known.
func sessionWorker(ctx context.Context, q querier, session string) (string, error) {
	var w string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(lease_owner, target_worker) FROM jobs
		WHERE agent_session_id = ? AND COALESCE(lease_owner, target_worker) IS NOT NULL
		ORDER BY created_at DESC, id DESC LIMIT 1`, session).Scan(&w)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return w, err
}

// Claim hands out at most one queued job to worker, inside one write transaction.
// It first returns expired leases to the queue, so correctness does not depend on
// the separate reaper process running.
func (s *Store) Claim(ctx context.Context, worker string, agents []string) (*Job, error) {
	return s.ClaimIn(ctx, worker, agents, nil)
}

// ClaimIn is Claim restricted to jobs whose workdir lies inside one of roots
// (compared as path text; the worker still resolves symlinks before running).
// No roots means no restriction, which keeps older workers working.
func (s *Store) ClaimIn(ctx context.Context, worker string, agents, roots []string, features ...string) (*Job, error) {
	return s.ClaimFor(ctx, worker, ClaimFilter{Agents: agents, Roots: roots, Features: features})
}

// ClaimFilter says which queued jobs a claim may take.
type ClaimFilter struct {
	Agents []string
	Roots  []string // workdir roots; empty means any
	// Permissions limits the claim to these permissions; empty means any. A
	// worker whose write slots are full asks for read_only only.
	Permissions []string
	Features    []string
}

// ClaimFor is Claim with every filter.
func (s *Store) ClaimFor(ctx context.Context, worker string, f ClaimFilter) (*Job, error) {
	agents, roots := f.Agents, f.Roots
	for _, p := range f.Permissions {
		if p != PermReadOnly && p != PermWorkspaceWrite {
			return nil, validationErr("unknown permission %q", p)
		}
	}
	if len(agents) == 0 {
		return nil, validationErr("agents must not be empty")
	}
	var out *Job
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if _, err := s.reapTx(ctx, tx, now); err != nil {
			return err
		}
		if stop, err := killSwitchEngaged(ctx, tx); err != nil || stop {
			return err
		}
		var id string
		for {
			var err error
			id, err = nextClaimable(ctx, tx, now, worker, agents, roots, f.Permissions, slices.Contains(f.Features, "session_lanes"))
			if err != nil || id == "" {
				return err
			}
			// A job whose workflow has used up its budget is stopped instead of run.
			over, err := s.budgetSpent(ctx, tx, now, id)
			if err != nil {
				return err
			}
			if !over {
				break
			}
		}
		if ok, e := bindLane(ctx, tx, now, id, worker); e != nil || !ok {
			return e
		}
		j, err := scanJob(tx.QueryRowContext(ctx, `UPDATE jobs SET state = 'running', attempt = attempt + 1,
			resolved_model = COALESCE(jobs.model,
				(SELECT w.model FROM worker_model_tiers w WHERE w.worker = ?
					AND w.agent = jobs.agent AND w.tier = COALESCE(jobs.tier, 'standard')),
				(SELECT m.model FROM model_tiers m
					WHERE m.agent = jobs.agent AND m.tier = COALESCE(jobs.tier, 'standard'))),
			lease_owner = ?, lease_until = ?, updated_at = ?, error_class = NULL, error_message = NULL
			WHERE id = ? AND state = 'queued'
			RETURNING `+jobColumns, worker, worker, now+s.opts.Lease.Milliseconds(), now, id))
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if err := addEvent(ctx, tx, now, j.ID, "claimed", StateQueued, StateRunning, j.Attempt, worker, nil); err != nil {
			return err
		}
		out = &j
		return nil
	})
	return out, err
}

// nextClaimable returns the oldest job worker may take now, or "" if none.
func nextClaimable(ctx context.Context, tx *sql.Tx, now int64, worker string, agents, roots, perms []string, lanes bool) (string, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(agents)), ",")
	args := []any{now}
	for _, a := range agents {
		args = append(args, a)
	}
	permFilter := ""
	if len(perms) > 0 {
		permFilter = "AND j.permission IN (" + strings.TrimSuffix(strings.Repeat("?,", len(perms)), ",") + ")"
		for _, p := range perms {
			args = append(args, p)
		}
	}
	args = append(args, worker, now, lanes)
	rows, err := tx.QueryContext(ctx, `SELECT j.id, j.workdir FROM jobs j
        LEFT JOIN session_lanes l ON l.id=j.lane_id
        LEFT JOIN agent_sessions g ON g.id=l.current_generation_id
        WHERE j.state = 'queued'
          AND (j.not_before IS NULL OR j.not_before <= ?)
          AND j.agent IN (`+placeholders+`) `+permFilter+`
          AND (j.target_worker IS NULL OR j.target_worker = ?)
          AND NOT EXISTS (SELECT 1 FROM agent_status a WHERE a.agent = j.agent AND a.paused_until > ?)
          AND (j.lane_id IS NULL OR (
            ? AND NOT EXISTS (
              SELECT 1 FROM jobs r WHERE r.lane_id=j.lane_id AND r.state='running')
            AND (
              (l.state='rotating' AND j.lane_op='handoff')
              OR (l.state='active' AND j.lane_op IS NULL
                AND NOT EXISTS (
                  SELECT 1 FROM jobs r WHERE r.lane_id=j.lane_id
                    AND r.review_status IN ('pending','changes_requested') AND r.id IS NOT j.root_id)
                -- The fix must precede ordinary jobs waiting behind its review.
                AND (j.kind='fix' OR NOT EXISTS (
                  SELECT 1 FROM jobs r WHERE r.lane_id=j.lane_id AND r.state='queued'
                    AND (r.created_at,r.id)<(j.created_at,j.id)))
              )
            )
          ))
          AND NOT EXISTS (
            SELECT 1 FROM jobs r WHERE r.state='running' AND r.agent_session_id=
              CASE WHEN j.lane_id IS NULL OR (j.mode='resume' AND j.generation_id IS NULL)
                   THEN j.agent_session_id ELSE g.agent_session_id END)
        ORDER BY j.created_at, j.id`, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, wd string
		if err := rows.Scan(&id, &wd); err != nil {
			return "", err
		}
		if len(roots) == 0 || workpath.Within(wd, roots) {
			return id, rows.Err()
		}
	}
	return "", rows.Err()
}

// checkLease returns the job if l is the attempt currently holding an unexpired lease.
func checkLease(j Job, l Lease, now int64) error {
	if j.State != StateRunning || j.LeaseOwner != l.Owner || j.Attempt != l.Attempt ||
		j.LeaseUntil == nil || j.LeaseUntil.UnixMilli() < now {
		return fmt.Errorf("%w: job %s is %s (owner %q, attempt %d)", ErrLeaseMismatch, j.ID, j.State, j.LeaseOwner, j.Attempt)
	}
	return nil
}

// alreadyReported reports whether this attempt already produced an event of type typ,
// which makes resends from the worker's outbox idempotent.
func alreadyReported(ctx context.Context, q querier, jobID, typ string, l Lease) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_events WHERE job_id = ? AND type = ? AND attempt = ? AND actor = ?`,
		jobID, typ, l.Attempt, l.Owner).Scan(&n)
	return n > 0, err
}

func (s *Store) Heartbeat(ctx context.Context, id string, l Lease, in HeartbeatInput) (Job, error) {
	if err := ValidateAgentSessionID(in.AgentSessionID); err != nil {
		return Job{}, err
	}
	var out Job
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := getJob(ctx, tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		if err := checkLease(j, l, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET lease_until = ?, updated_at = ?,
			agent_session_id = COALESCE(?, agent_session_id) WHERE id = ?`,
			now+s.opts.Lease.Milliseconds(), now, nullStr(in.AgentSessionID), id); err != nil {
			return err
		}
		if err := recordSession(tx, now, j, in.AgentSessionID); err != nil {
			return err
		}
		if err := recordOwner(tx, now, j, in.AgentSessionID); err != nil {
			return err
		}
		if in.Started && j.StartedAt == nil {
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET started_at = ? WHERE id = ?`, now, id); err != nil {
				return err
			}
			if err := addEvent(ctx, tx, now, id, "started", "", "", l.Attempt, l.Owner, nil); err != nil {
				return err
			}
		}
		out, err = getJob(ctx, tx, id)
		return err
	})
	return out, err
}

// Complete records a successful attempt and advances the review workflow.
func (s *Store) Complete(ctx context.Context, id string, l Lease, in CompleteInput) (Job, error) {
	if err := ValidateAgentSessionID(in.AgentSessionID); err != nil {
		return Job{}, err
	}
	var out Job
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := getJob(ctx, tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		if j.State == StateSucceeded {
			if ok, err := alreadyReported(ctx, tx, id, "completed", l); err != nil {
				return err
			} else if ok {
				out = j
				return nil
			}
		}
		if err := checkLease(j, l, now); err != nil {
			return err
		}
		var result any
		if len(in.Result) > 0 {
			if !json.Valid(in.Result) {
				return validationErr("result must be valid JSON")
			}
			result = string(in.Result)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET result_json = ?, lease_until = NULL, finished_at = ?,
			agent_session_id = COALESCE(?, agent_session_id), error_class = NULL, error_message = NULL
			WHERE id = ?`, result, now, nullStr(in.AgentSessionID), id); err != nil {
			return err
		}
		if err := setState(ctx, tx, now, j, StateSucceeded, "completed", l.Owner, nil); err != nil {
			return err
		}
		if err := recordOwner(tx, now, j, in.AgentSessionID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_status SET consecutive_limits = 0, updated_at = ? WHERE agent = ?`, now, j.Agent); err != nil {
			return err
		}
		done, err := getJob(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := finishLane(ctx, tx, now, j, StateSucceeded, "", in.AgentSessionID, in.Result); err != nil {
			return err
		}
		if err := s.onSucceeded(ctx, tx, now, done); err != nil {
			return err
		}
		out, err = getJob(ctx, tx, id)
		return err
	})
	return out, err
}

// Fail records a failed attempt. The job is requeued with backoff, or becomes dead
// once max_attempts is reached. rate_limited and session_busy do not consume an attempt.
func (s *Store) Fail(ctx context.Context, id string, l Lease, in FailInput) (Job, error) {
	if err := ValidateAgentSessionID(in.AgentSessionID); err != nil {
		return Job{}, err
	}
	if in.ErrorClass == "" {
		return Job{}, validationErr("error_class is required")
	}
	var out Job
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := getJob(ctx, tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		if ok, err := alreadyReported(ctx, tx, id, "failed", l); err != nil {
			return err
		} else if ok { // resend of a failure that was already recorded
			out = j
			return nil
		}
		if err := checkLease(j, l, now); err != nil {
			return err
		}
		detail := map[string]any{"error_class": in.ErrorClass, "error_message": in.ErrorMessage}
		if len(in.Result) > 0 && json.Valid(in.Result) {
			detail["result"] = json.RawMessage(in.Result)
		}
		// attempt is the fencing token and never decreases. A failure that should not
		// count against the retry budget raises max_attempts instead.
		maxAttempts := j.MaxAttempts
		var to string
		var notBefore any
		if in.ErrorClass == ErrClassRateLimited {
			// Free requeues are capped so a job whose output merely looks like a
			// limit cannot retry forever and keep pausing the whole agent.
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_events WHERE job_id = ? AND type = 'failed'
				AND json_extract(detail, '$.error_class') IN (?, ?)`, id, ErrClassRateLimited, ErrClassRateLimitExhausted).Scan(&n); err != nil {
				return err
			}
			if n >= MaxRateLimitRequeues {
				in.ErrorClass = ErrClassRateLimitExhausted
				detail["error_class"] = in.ErrorClass
			}
		}
		switch in.ErrorClass {
		case ErrClassRateLimited:
			until, err := s.pauseAgent(ctx, tx, now, j.Agent, in.RetryAfter, in.ErrorMessage)
			if err != nil {
				return err
			}
			maxAttempts, to, notBefore = j.MaxAttempts+1, StateQueued, until
		case ErrClassSessionBusy:
			maxAttempts, to, notBefore = j.MaxAttempts+1, StateQueued, now+(30*time.Second).Milliseconds()
		default:
			if j.Attempt >= j.MaxAttempts || in.ErrorClass == ErrClassProtectedPathModified || in.ErrorClass == ErrClassDirtyOverlap || in.ErrorClass == ErrClassNothingToCommit ||
				in.ErrorClass == ErrClassPermissionDenied ||
				(j.LaneOp == "handoff" && in.ErrorClass == ErrClassSessionNotFound) {
				to = StateDead
			} else {
				to, notBefore = StateQueued, now+s.backoff(j.Attempt).Milliseconds()
			}
		}
		// The same cause failing again in the workflow stops it (Q8 budget).
		var sameCause *overBudget
		if max := s.opts.Budget.MaxSameCause; max > 0 && to == StateQueued &&
			in.ErrorClass != ErrClassRateLimited && in.ErrorClass != ErrClassSessionBusy {
			u, err := budgetUsage(ctx, tx, now, rootOf(j))
			if err != nil {
				return err
			}
			// u counts jobs; this job's earlier failures of the class are in it already.
			n := u.SameCause[in.ErrorClass]
			var earlier int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_events WHERE job_id = ? AND type = 'failed'
				AND json_extract(detail, '$.error_class') = ?`, id, in.ErrorClass).Scan(&earlier); err != nil {
				return err
			}
			if earlier == 0 {
				n++
			}
			if n >= max {
				sameCause = &overBudget{limit: BudgetSameCause, used: int64(n), max: int64(max), errorClass: in.ErrorClass}
				to, notBefore = StateDead, nil
			}
		}
		var finished any
		if to == StateDead {
			finished = now
		}
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET max_attempts = ?, lease_owner = NULL, lease_until = NULL,
			not_before = ?, error_class = ?, error_message = ?, finished_at = ?,
			agent_session_id = COALESCE(?, agent_session_id) WHERE id = ?`,
			maxAttempts, notBefore, in.ErrorClass, nullStr(in.ErrorMessage), finished, nullStr(in.AgentSessionID), id); err != nil {
			return err
		}
		if err := setState(ctx, tx, now, j, to, "failed", l.Owner, detail); err != nil {
			return err
		}
		if err := recordOwner(tx, now, j, in.AgentSessionID); err != nil {
			return err
		}
		if err := finishLane(ctx, tx, now, j, to, in.ErrorClass, in.AgentSessionID, in.Result); err != nil {
			return err
		}
		switch {
		case sameCause != nil:
			// The budget escalation replaces the one for the error class.
			if err := escalateBudget(ctx, tx, now, j, *sameCause); err != nil {
				return err
			}
			out, err = getJob(ctx, tx, id)
			return err
		case in.ErrorClass == ErrClassRateLimited:
			if err := addEscalation(ctx, tx, now, j.ID, ErrClassRateLimited, map[string]any{
				"agent": j.Agent, "paused_until": time.UnixMilli(notBefore.(int64)).UTC().Format(time.RFC3339)}); err != nil {
				return err
			}
		case to == StateDead:
			if err := addEscalation(ctx, tx, now, j.ID, in.ErrorClass, map[string]any{
				"agent": j.Agent, "error_class": in.ErrorClass, "attempt": j.Attempt}); err != nil {
				return err
			}
		}
		if to == StateDead && j.RootID != "" {
			if err := escalate(ctx, tx, now, j.RootID, "system", "a workflow job is dead: "+in.ErrorClass); err != nil {
				return err
			}
		}
		out, err = getJob(ctx, tx, id)
		return err
	})
	return out, err
}

func (s *Store) backoff(attempt int) time.Duration {
	d := s.opts.RetryBase
	for i := 1; i < attempt && d < s.opts.RetryMax; i++ {
		d *= 2
	}
	if d > s.opts.RetryMax {
		d = s.opts.RetryMax
	}
	return d
}

// pauseAgent pauses agent with exponential backoff and returns the pause end (ms).
func (s *Store) pauseAgent(ctx context.Context, tx *sql.Tx, now int64, agent string, retryAfter time.Duration, reason string) (int64, error) {
	var k int
	err := tx.QueryRowContext(ctx, `SELECT consecutive_limits FROM agent_status WHERE agent = ?`, agent).Scan(&k)
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	d := s.opts.PauseBase
	for i := 0; i < k && d < s.opts.PauseMax; i++ {
		d *= 2
	}
	if d > s.opts.PauseMax {
		d = s.opts.PauseMax
	}
	if retryAfter > d {
		d = retryAfter
	}
	until := now + d.Milliseconds()
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_status (agent, paused_until, reason, consecutive_limits, updated_at)
		VALUES (?, ?, ?, 1, ?)
		ON CONFLICT(agent) DO UPDATE SET paused_until = excluded.paused_until, reason = excluded.reason,
			consecutive_limits = agent_status.consecutive_limits + 1, updated_at = excluded.updated_at`,
		agent, until, nullStr(reason), now)
	return until, err
}

// Reap returns running jobs whose lease expired to the queue (or dead at max_attempts).
func (s *Store) Reap(ctx context.Context) (int, error) {
	var n int
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		n, err = s.reapTx(ctx, tx, s.now())
		return err
	})
	return n, err
}

func (s *Store) reapTx(ctx context.Context, tx *sql.Tx, now int64) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE state = 'running' AND lease_until < ?`, now)
	if err != nil {
		return 0, err
	}
	expired := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		expired = append(expired, j)
	}
	rows.Close()
	for _, j := range expired {
		to := StateQueued
		var finished any
		if j.Attempt >= j.MaxAttempts {
			to, finished = StateDead, now
		}
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET lease_owner = NULL, lease_until = NULL, not_before = NULL,
			error_class = ?, error_message = 'lease expired', finished_at = ? WHERE id = ?`,
			ErrClassLeaseExpired, finished, j.ID); err != nil {
			return 0, err
		}
		if err := setState(ctx, tx, now, j, to, "lease_expired", "reaper", map[string]any{"lease_owner": j.LeaseOwner}); err != nil {
			return 0, err
		}
		if err := finishLane(ctx, tx, now, j, to, ErrClassLeaseExpired, "", nil); err != nil {
			return 0, err
		}
		if to == StateDead {
			if err := addEscalation(ctx, tx, now, j.ID, ErrClassLeaseExpired, map[string]any{
				"agent": j.Agent, "error_class": ErrClassLeaseExpired, "attempt": j.Attempt}); err != nil {
				return 0, err
			}
		}
		if to == StateDead && j.RootID != "" {
			if err := escalate(ctx, tx, now, j.RootID, "reaper", "a workflow job is dead: lease expired"); err != nil {
				return 0, err
			}
		}
	}
	return len(expired), nil
}

var autoBasis = regexp.MustCompile(`^auto:[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// permits reports whether a delegate's limits cover the job. Besides the
// configured limits it always requires a read_only proposal from an MCP
// participant (ADR-0012), whatever the tokens file says.
func permits(l *auth.ApproveLimits, j Job, mcp bool) bool {
	if !mcp || j.Permission != PermReadOnly {
		return false
	}
	tier := j.Tier
	if tier == "" {
		tier = "standard"
	}
	return j.Kind == KindProduce && j.Mode == ModeNew && j.AgentSessionID == "" && j.LaneID == "" && j.LaneOp == "" && j.GenerationID == "" && j.Model == "" && !j.AutoReview && j.MaxAttempts <= l.MaxAttempts &&
		slices.Contains(l.Requesters, j.CreatedBy) && slices.Contains(l.Permissions, j.Permission) && slices.Contains(l.Agents, j.Agent) && slices.Contains(l.Tiers, tier) &&
		slices.Contains(l.Destinations[j.CreatedBy], auth.Destination{TargetWorker: j.TargetWorker, Workdir: j.Workdir})
}
