package store

import (
	"encoding/json"
	"errors"
	"time"
)

// Job kinds.
const (
	KindProduce = "produce"
	KindReview  = "review"
	KindFix     = "fix"
)

// Session modes.
const (
	ModeNew    = "new"
	ModeResume = "resume"
)

// Permissions. The worker derives CLI flags from these alone.
const (
	PermReadOnly       = "read_only"
	PermWorkspaceWrite = "workspace_write"
)

// Ops are structured marks on a job, set by whoever submits it and never
// derived from the prompt. OpPush lets the job push, tag and release: it
// always waits for the owner's approval, and the worker grants the push
// tools to that job alone (ADR-0016).
const OpPush = "push"

// OpCommit asks the worker to commit the files a workspace_write job changed,
// leaving alone files that were already changed when it started (ADR-0017).
const OpCommit = "commit"

// OpNetwork opens the network for the job's run (fetching dependencies,
// reading web pages). Jobs without it, or without OpPush, which includes
// it, run with the network closed where the CLI can enforce that. Neither
// grants git or gh credentials: only OpPush does (ADR-0019).
const OpNetwork = "network"

// HasNetwork reports whether a job's marks open the network.
func HasNetwork(ops []string) bool {
	for _, op := range ops {
		if op == OpNetwork || op == OpPush {
			return true
		}
	}
	return false
}

// Execution states of a single job. See docs/state-machine.md.
const (
	StateAwaitingApproval = "awaiting_approval"
	StateQueued           = "queued"
	StateRunning          = "running"
	StateSucceeded        = "succeeded"
	StateDead             = "dead"
	StateCancelled        = "cancelled"
)

// Review status of a workflow, stored on its root (produce) job.
const (
	ReviewPending          = "pending"
	ReviewChangesRequested = "changes_requested"
	ReviewApproved         = "approved"
	ReviewEscalated        = "escalated"
)

// Error classes with special handling. Others are free-form strings chosen by the worker.
const (
	// ErrClassRateLimited pauses the agent and requeues without consuming an attempt.
	ErrClassRateLimited = "rate_limited"
	// ErrClassRateLimitExhausted replaces rate_limited once a job has used its
	// MaxRateLimitRequeues free requeues. It is an ordinary failure: it consumes an
	// attempt and does not pause the agent.
	ErrClassRateLimitExhausted = "rate_limit_exhausted"
	ErrClassSessionNotFound    = "session_not_found"
	// ErrClassSessionBusy requeues shortly without consuming an attempt.
	ErrClassSessionBusy = "session_busy"
	// ErrClassLeaseExpired is set by the reaper.
	ErrClassLeaseExpired = "lease_expired"
	// ErrClassProtectedPathModified means a job changed files that run outside
	// the sandbox later (CLI settings, git hooks). It is never retried.
	ErrClassProtectedPathModified = "protected_path_modified"
	// ErrClassDirtyOverlap means a job marked commit changed a file that
	// already had someone else's uncommitted changes. It is never retried.
	ErrClassDirtyOverlap = "dirty_overlap"
	// ErrClassNothingToCommit means a job marked commit finished without
	// changing any file it could commit. It is never retried, so the
	// orchestrator or the user looks at it (an escalation is raised).
	ErrClassNothingToCommit = "nothing_to_commit"
	// ErrClassPermissionDenied means the run ended with an explicit
	// permission error. It is never retried.
	ErrClassPermissionDenied = "permission_denied"
)

// MaxRateLimitRequeues is how many rate_limited failures of one job requeue it
// for free (and pause the agent). Later ones count as ordinary failures.
const MaxRateLimitRequeues = 5

var (
	ErrConflict      = errors.New("idempotency conflict")
	ErrPending       = errors.New("pending limit reached")
	ErrNotFound      = errors.New("not found")
	ErrForbidden     = errors.New("approval forbidden")
	ErrValidation    = errors.New("validation error")
	ErrInvalidState  = errors.New("invalid state for this operation")
	ErrLeaseMismatch = errors.New("lease is not held by this attempt")
)

// Job is one unit of work. JSON tags define the HTTP representation.
type Job struct {
	Project           string          `json:"project,omitempty"`
	LaneID            string          `json:"lane_id,omitempty"`
	GenerationID      string          `json:"generation_id,omitempty"`
	LaneOp            string          `json:"lane_op,omitempty"`
	SessionPreamble   string          `json:"session_preamble,omitempty"`
	ResolvedModel     string          `json:"resolved_model,omitempty"`
	ID                string          `json:"id"`
	IdempotencyKey    string          `json:"idempotency_key"`
	Title             string          `json:"title,omitempty"`
	ParentID          string          `json:"parent_id,omitempty"`
	RootID            string          `json:"root_id,omitempty"`
	Kind              string          `json:"kind"`
	Agent             string          `json:"agent"`
	ReviewAgent       string          `json:"review_agent,omitempty"`
	Tier              string          `json:"tier,omitempty"`
	Model             string          `json:"model,omitempty"`
	Mode              string          `json:"mode"`
	Permission        string          `json:"permission"`
	Workdir           string          `json:"workdir"`
	Prompt            string          `json:"prompt"`
	OutputSchema      json.RawMessage `json:"output_schema,omitempty"`
	ExpectedArtifacts []string        `json:"expected_artifacts"`
	Ops               []string        `json:"ops"`
	State             string          `json:"state"`
	Attempt           int             `json:"attempt"`
	MaxAttempts       int             `json:"max_attempts"`
	NotBefore         *time.Time      `json:"not_before,omitempty"`
	LeaseOwner        string          `json:"lease_owner,omitempty"`
	LeaseUntil        *time.Time      `json:"lease_until,omitempty"`
	TargetWorker      string          `json:"target_worker,omitempty"`
	AgentSessionID    string          `json:"agent_session_id,omitempty"`
	Result            json.RawMessage `json:"result_json,omitempty"`
	ErrorClass        string          `json:"error_class,omitempty"`
	ErrorMessage      string          `json:"error_message,omitempty"`
	AutoReview        bool            `json:"auto_review"`
	ReviewRound       int             `json:"review_round"`
	MaxReviewRounds   int             `json:"max_review_rounds"`
	ReviewStatus      string          `json:"review_status,omitempty"`
	CreatedBy         string          `json:"created_by"`
	StartedAt         *time.Time      `json:"started_at,omitempty"`
	FinishedAt        *time.Time      `json:"finished_at,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

// NewJob is the input for CreateJob.
type NewJob struct {
	Project           string          `json:"project,omitempty"`
	Session           *SessionSpec    `json:"session,omitempty"`
	IdempotencyKey    string          `json:"idempotency_key"`
	Title             string          `json:"title,omitempty"`
	Kind              string          `json:"kind"`
	Agent             string          `json:"agent"`
	ReviewAgent       string          `json:"review_agent,omitempty"`
	Tier              string          `json:"tier,omitempty"`
	Model             string          `json:"model,omitempty"`
	Mode              string          `json:"mode"`
	Permission        string          `json:"permission"`
	Workdir           string          `json:"workdir"`
	Prompt            string          `json:"prompt"`
	OutputSchema      json.RawMessage `json:"output_schema,omitempty"`
	ExpectedArtifacts []string        `json:"expected_artifacts,omitempty"`
	Ops               []string        `json:"ops,omitempty"`
	AgentSessionID    string          `json:"agent_session_id,omitempty"`
	TargetWorker      string          `json:"target_worker,omitempty"`
	MaxAttempts       int             `json:"max_attempts,omitempty"`
	AutoReview        *bool           `json:"auto_review,omitempty"`
	MaxReviewRounds   int             `json:"max_review_rounds,omitempty"`
}

// Lease identifies the attempt that is allowed to report on a running job.
type Lease struct {
	Owner   string
	Attempt int
}

type HeartbeatInput struct {
	Started        bool
	AgentSessionID string
}

type CompleteInput struct {
	Result         json.RawMessage
	AgentSessionID string
}

type FailInput struct {
	ErrorClass     string
	ErrorMessage   string
	RetryAfter     time.Duration
	Result         json.RawMessage
	AgentSessionID string
}

type ListFilter struct {
	Project        string `json:"project,omitempty"`
	ID             string
	Owner          string
	HideMCP        bool
	CreatedBy      string
	LaneID         string
	State          string
	RootID         string
	Limit          int
	IncludeReviews bool
}

type Event struct {
	ID        int64           `json:"id"`
	JobID     string          `json:"job_id"`
	At        time.Time       `json:"at"`
	Type      string          `json:"type"`
	FromState string          `json:"from_state,omitempty"`
	ToState   string          `json:"to_state,omitempty"`
	Attempt   int             `json:"attempt,omitempty"`
	Actor     string          `json:"actor"`
	Detail    json.RawMessage `json:"detail,omitempty"`
}

type AgentStatus struct {
	Agent             string     `json:"agent"`
	PausedUntil       *time.Time `json:"paused_until,omitempty"`
	Reason            string     `json:"reason,omitempty"`
	ConsecutiveLimits int        `json:"consecutive_limits"`
	UpdatedAt         time.Time  `json:"updated_at"`
}
