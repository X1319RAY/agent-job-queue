// Package store owns the SQLite database and every job state transition.
// All transitions run inside BEGIN IMMEDIATE transactions, so concurrent
// callers (several HTTP requests, or the API and the reaper process) are
// serialised by SQLite itself.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Options tunes timing behaviour. Zero values get defaults.
type Options struct {
	Now            func() time.Time
	Lease          time.Duration     // lease length granted by claim and heartbeat
	RetryBase      time.Duration     // backoff after the first failure; doubles per attempt
	RetryMax       time.Duration     // backoff cap
	PauseBase      time.Duration     // agent pause after the first rate limit; doubles
	PauseMax       time.Duration     // agent pause cap (unless the worker reports a longer retry-after)
	ReviewAgentFor map[string]string // producer agent -> reviewer agent
	// IsWorker reports whether a name belongs to a worker, so that a job
	// cannot be aimed at a worker that does not exist. Nil accepts any name.
	IsWorker func(name string) bool
	// Route decides the worker for a new job from its target_worker (may be
	// empty), or returns an error the caller sees as a 400. Nil skips routing
	// and leaves a job without a target open to any worker.
	Route func(target string) (string, error)
	// Budget limits each workflow (Q8). The zero value sets no limit.
	Budget Budget
}

func (o *Options) setDefaults() {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Lease == 0 {
		o.Lease = 2 * time.Minute
	}
	if o.RetryBase == 0 {
		o.RetryBase = 30 * time.Second
	}
	if o.RetryMax == 0 {
		o.RetryMax = 10 * time.Minute
	}
	if o.PauseBase == 0 {
		o.PauseBase = 5 * time.Minute
	}
	if o.PauseMax == 0 {
		o.PauseMax = 2 * time.Hour
	}
	if o.ReviewAgentFor == nil {
		o.ReviewAgentFor = map[string]string{"claude": "codex", "codex": "claude", "agy": "claude"}
	}
}

type Store struct {
	db   *sql.DB
	opts Options
}

// Open opens (creating if needed) the database at path and applies migrations.
func Open(path string, opts Options) (*Store, error) {
	opts.setDefaults()
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, opts: opts}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// migrate applies migrations/NNNN_*.sql in order, tracked by PRAGMA user_version.
func (s *Store) migrate() error {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)

	ctx := context.Background()
	// Migration 0007 rebuilds a referenced table to extend its CHECK constraint.
	// SQLite requires foreign_keys to be changed outside the transaction.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, "PRAGMA foreign_keys=ON")
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for i, name := range names {
		if i < version {
			continue
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			return err
		}
	}
	if version < len(names) {
		var violations int
		if err := tx.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil {
			return err
		}
		if violations != 0 {
			return fmt.Errorf("migration left %d foreign key violations", violations)
		}
	}
	return tx.Commit()
}

func (s *Store) now() int64 { return s.opts.Now().UnixMilli() }

const jobColumns = `id, request_key, parent_id, root_id, kind, agent, review_agent, mode,
permission, workdir, prompt, output_schema, expected_artifacts, state, attempt, max_attempts,
not_before, lease_owner, lease_until, target_worker, agent_session_id, result_json, error_class,
error_message, auto_review, review_round, max_review_rounds, review_status, created_by,
started_at, finished_at, created_at, updated_at, title, COALESCE(tier,''), COALESCE(model,''), COALESCE(resolved_model,''),coalesce(lane_id,''),coalesce(generation_id,''),coalesce(lane_op,''),coalesce(session_preamble,''),coalesce((SELECT ops FROM job_ops WHERE job_ops.job_id = jobs.id),'[]'),coalesce(project,'')`

type rowScanner interface{ Scan(dest ...any) error }

func scanJob(r rowScanner) (Job, error) {
	var (
		j                                                           Job
		parent, root, reviewAgent, schema, owner, pin, sess, result sql.NullString
		errClass, errMsg, reviewStatus, title                       sql.NullString
		artifacts, ops                                              string
		notBefore, leaseUntil, startedAt, finishedAt                sql.NullInt64
		created, updated                                            int64
		autoReview                                                  int
	)
	err := r.Scan(&j.ID, &j.IdempotencyKey, &parent, &root, &j.Kind, &j.Agent, &reviewAgent, &j.Mode,
		&j.Permission, &j.Workdir, &j.Prompt, &schema, &artifacts, &j.State, &j.Attempt, &j.MaxAttempts,
		&notBefore, &owner, &leaseUntil, &pin, &sess, &result, &errClass,
		&errMsg, &autoReview, &j.ReviewRound, &j.MaxReviewRounds, &reviewStatus, &j.CreatedBy,
		&startedAt, &finishedAt, &created, &updated, &title, &j.Tier, &j.Model, &j.ResolvedModel, &j.LaneID, &j.GenerationID, &j.LaneOp, &j.SessionPreamble, &ops, &j.Project)
	if err != nil {
		return j, err
	}
	j.ParentID, j.RootID, j.ReviewAgent = parent.String, root.String, reviewAgent.String
	j.LeaseOwner, j.TargetWorker, j.AgentSessionID = owner.String, pin.String, sess.String
	j.ErrorClass, j.ErrorMessage, j.ReviewStatus = errClass.String, errMsg.String, reviewStatus.String
	j.Title = title.String
	if schema.Valid {
		j.OutputSchema = json.RawMessage(schema.String)
	}
	if result.Valid {
		j.Result = json.RawMessage(result.String)
	}
	if err := json.Unmarshal([]byte(artifacts), &j.ExpectedArtifacts); err != nil {
		return j, err
	}
	if j.ExpectedArtifacts == nil {
		j.ExpectedArtifacts = []string{}
	}
	if err := json.Unmarshal([]byte(ops), &j.Ops); err != nil {
		return j, err
	}
	if j.Ops == nil {
		j.Ops = []string{}
	}
	j.AutoReview = autoReview != 0
	j.NotBefore, j.LeaseUntil = msPtr(notBefore), msPtr(leaseUntil)
	j.StartedAt, j.FinishedAt = msPtr(startedAt), msPtr(finishedAt)
	j.CreatedAt, j.UpdatedAt = msTime(created), msTime(updated)
	return j, nil
}

func msTime(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func msPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := msTime(v.Int64)
	return &t
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func getJob(ctx context.Context, q querier, id string) (Job, error) {
	j, err := scanJob(q.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return j, ErrNotFound
	}
	return j, err
}

func (s *Store) Get(ctx context.Context, id string) (Job, error) { return getJob(ctx, s.db, id) }

func (s *Store) List(ctx context.Context, f ListFilter) ([]Job, error) {
	where, args := []string{}, []any{}
	if f.ID != "" {
		where = append(where, "id=?")
		args = append(args, f.ID)
	}
	if f.Project != "" {
		where = append(where, "project=?")
		args = append(args, f.Project)
	}
	if f.Owner != "" {
		where = append(where, "coalesce(root_id,id) IN (SELECT id FROM jobs WHERE created_by=?)")
		args = append(args, f.Owner)
	}
	if f.HideMCP {
		where = append(where, "coalesce(root_id,id) NOT IN (SELECT id FROM jobs WHERE mcp=1)")
	}
	if f.LaneID != "" {
		where = append(where, "lane_id = ?")
		args = append(args, f.LaneID)
	}
	if f.State != "" {
		where = append(where, "state = ?")
		args = append(args, f.State)
	}
	if f.RootID != "" {
		where = append(where, "root_id = ?")
		args = append(args, f.RootID)
	}
	if f.CreatedBy != "" {
		where = append(where, "created_by = ?")
		args = append(args, f.CreatedBy)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	order := " ORDER BY created_at DESC, id DESC"
	if f.IncludeReviews {
		where = append(where, "kind != 'review'")
	}
	selection := ` FROM jobs`
	if len(where) > 0 {
		selection += " WHERE " + strings.Join(where, " AND ")
	}
	selection += order + fmt.Sprintf(" LIMIT %d", limit)
	q := `SELECT ` + jobColumns + selection
	if f.IncludeReviews {
		q = `WITH latest AS (SELECT id` + selection + `)
			SELECT ` + jobColumns + ` FROM jobs
			WHERE id IN (SELECT id FROM latest)
			   OR (kind = 'review' AND parent_id IN (SELECT id FROM latest)`
		if f.CreatedBy != "" {
			q += " AND created_by = ?"
			args = append(args, f.CreatedBy)
		}
		q += ")" + order
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

const eventColumns = "id, job_id, at, type, from_state, to_state, attempt, actor, detail"

func (s *Store) Events(ctx context.Context, jobID string) ([]Event, error) {
	return s.queryEvents(ctx, "SELECT "+eventColumns+" FROM job_events WHERE job_id = ? ORDER BY id", jobID)
}

func (s *Store) ListEvents(ctx context.Context, after int64, types []string, limit int) ([]Event, error) {
	return s.ListVisibleEvents(ctx, after, types, limit, false)
}
func (s *Store) ListVisibleEvents(ctx context.Context, after int64, types []string, limit int, hideMCP bool) ([]Event, error) {
	if limit <= 0 {
		limit = 100
	}
	q := "SELECT " + eventColumns + " FROM job_events WHERE id > ?"
	if hideMCP {
		q += " AND job_id IN (SELECT id FROM jobs WHERE coalesce(root_id,id) NOT IN (SELECT id FROM jobs WHERE mcp=1))"
	}
	args := []any{after}
	if len(types) > 0 {
		encoded, err := json.Marshal(types)
		if err != nil {
			return nil, err
		}
		q += " AND type IN (SELECT value FROM json_each(?))"
		args = append(args, string(encoded))
	}
	args = append(args, min(limit, 1000))
	return s.queryEvents(ctx, q+" ORDER BY id LIMIT ?", args...)
}

func (s *Store) queryEvents(ctx context.Context, query string, args ...any) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var (
			e             Event
			at            int64
			from, to, det sql.NullString
			attempt       sql.NullInt64
		)
		if err := rows.Scan(&e.ID, &e.JobID, &at, &e.Type, &from, &to, &attempt, &e.Actor, &det); err != nil {
			return nil, err
		}
		e.At, e.FromState, e.ToState, e.Attempt = msTime(at), from.String, to.String, int(attempt.Int64)
		if det.Valid {
			e.Detail = json.RawMessage(det.String)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) Agents(ctx context.Context) ([]AgentStatus, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT agent, paused_until, reason, consecutive_limits, updated_at
		FROM agent_status
		UNION ALL
		SELECT wm.agent, NULL, NULL, 0, MAX(wm.reported_at)
		FROM worker_models wm
		WHERE NOT EXISTS (SELECT 1 FROM agent_status a WHERE a.agent = wm.agent)
		GROUP BY wm.agent
		ORDER BY agent`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentStatus{}
	now := s.now()
	for rows.Next() {
		var (
			a       AgentStatus
			paused  sql.NullInt64
			reason  sql.NullString
			updated int64
		)
		if err := rows.Scan(&a.Agent, &paused, &reason, &a.ConsecutiveLimits, &updated); err != nil {
			return nil, err
		}
		if paused.Valid && paused.Int64 > now {
			a.PausedUntil = msPtr(paused)
			a.Reason = reason.String
		}
		a.UpdatedAt = msTime(updated)
		out = append(out, a)
	}
	return out, rows.Err()
}

// addEvent appends to job_events. detail may be nil.
func addEvent(ctx context.Context, q querier, now int64, jobID, typ, from, to string, attempt int, actor string, detail any) error {
	var det any
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		det = string(b)
	}
	_, err := q.ExecContext(ctx, `INSERT INTO job_events (job_id, at, type, from_state, to_state, attempt, actor, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, jobID, now, typ, nullStr(from), nullStr(to), attempt, actor, det)
	return err
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// inTx runs fn inside an immediate (write-locking) transaction.
func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ApprovalSummary never returns the rule, reason or approver.
func (s *Store) ApprovalSummary(ctx context.Context, id string) (*time.Time, string, error) {
	var at int64
	var basis string
	err := s.db.QueryRowContext(ctx, `SELECT at, CASE WHEN json_extract(detail,'$.basis') LIKE 'auto:%' THEN 'auto' ELSE 'manual' END FROM job_events WHERE job_id=? AND type='approved' ORDER BY id DESC LIMIT 1`, id).Scan(&at, &basis)
	if err == sql.ErrNoRows {
		return nil, "", nil
	}
	t := msTime(at)
	return &t, basis, err
}
