package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/X1319RAY/agent-job-queue/internal/workpath"
	"github.com/google/uuid"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	ErrLaneConflict = errors.New("lane conflict")
	ErrLaneMismatch = errors.New("lane mismatch")
	ErrLaneClosed   = errors.New("lane closed")
	// ErrUnknownSession is also returned for sessions owned by someone else,
	// so adopt_session_id does not reveal which sessions exist.
	ErrUnknownSession = validationErr("unknown or mismatched session")
	laneName          = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// sessionOwner returns the principal who started the CLI session, as
// recorded by recordOwner. ok is false for sessions with no recorded owner.
func sessionOwner(tx *sql.Tx, session string) (owner string, ok bool, err error) {
	err = tx.QueryRow("SELECT owner FROM session_owners WHERE agent_session_id=?", session).Scan(&owner)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return owner, err == nil, err
}

// recordOwner records who started the CLI session id that job j reported.
// The first owner wins. A lane session belongs to the lane creator; a
// mode=new job's session to its submitter (for review jobs, the root job's
// submitter). Resume jobs name an existing session in their request, so
// they never confer ownership: if the CLI reports a new ID, it inherits the
// resumed session's owner, if any.
func recordOwner(tx *sql.Tx, now int64, j Job, id string) error {
	if id == "" {
		return nil
	}
	var q, arg string
	switch {
	case j.LaneID != "":
		q, arg = "SELECT created_by AS v FROM session_lanes WHERE id=?", j.LaneID
	case j.Mode == ModeResume:
		q, arg = "SELECT owner AS v FROM session_owners WHERE agent_session_id=?", j.AgentSessionID
	case j.RootID != "":
		q, arg = "SELECT created_by AS v FROM jobs WHERE id=?", j.RootID
	default:
		q, arg = "SELECT ? AS v", j.CreatedBy
	}
	_, err := tx.Exec("INSERT OR IGNORE INTO session_owners(agent_session_id,owner,created_at) SELECT ?,o.v,? FROM ("+q+") o", id, now, arg)
	return err
}

type SessionSpec struct {
	Project string `json:"project"`
	Role    string `json:"role"`
	Charter string `json:"charter"`
}
type Policy struct {
	SelfReport   bool   `json:"self_report"`
	MaxInput     *int   `json:"max_input_tokens"`
	MaxJobs      *int   `json:"max_jobs_per_generation"`
	MinJobs      int    `json:"min_jobs_before_self_rotate"`
	MaxRotations int    `json:"max_rotations_per_day"`
	History      string `json:"on_history_lost"`
	Warn         int    `json:"warn_after_failures"`
}

func parsePolicy(raw json.RawMessage) (Policy, error) {
	p := Policy{SelfReport: true, MinJobs: 1, MaxRotations: 3, History: "rotate", Warn: 3}
	if len(raw) > 0 {
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if d.Decode(&p) != nil {
			return p, validationErr("invalid policy")
		}
	}
	if p.MinJobs < 0 || p.MaxRotations < 0 || p.Warn < 1 || p.History != "rotate" && p.History != "block" || p.MaxInput != nil && *p.MaxInput < 1 || p.MaxJobs != nil && *p.MaxJobs < 1 {
		return p, validationErr("invalid policy")
	}
	return p, nil
}

type NewLane struct {
	SessionSpec
	Agent   string          `json:"agent"`
	Worker  string          `json:"target_worker"`
	Workdir string          `json:"workdir"`
	Adopt   string          `json:"adopt_session_id,omitempty"`
	Policy  json.RawMessage `json:"policy"`
}
type Lane struct {
	NewLane
	ID          string          `json:"id"`
	State       string          `json:"state"`
	CurrentID   string          `json:"current_generation_id"`
	Request     *Rotation       `json:"rotation_request,omitempty"`
	Blocked     json.RawMessage `json:"blocked_reason,omitempty"`
	Failures    int             `json:"consecutive_failures"`
	Creator     string          `json:"created_by"`
	Created     int64           `json:"created_at"`
	Updated     int64           `json:"updated_at"`
	Queued      int             `json:"queued"`
	Running     int             `json:"running"`
	Online      bool            `json:"online"`
	Current     Generation      `json:"current_generation"`
	Generations []Generation    `json:"generations,omitempty"`
}
type Generation struct {
	ID         string          `json:"id"`
	Number     int             `json:"generation"`
	Session    string          `json:"agent_session_id,omitempty"`
	Worker     string          `json:"worker"`
	Workdir    string          `json:"workdir"`
	State      string          `json:"state"`
	Previous   string          `json:"predecessor_id,omitempty"`
	Trigger    string          `json:"switch_trigger"`
	Reason     json.RawMessage `json:"switch_reason,omitempty"`
	Handoff    json.RawMessage `json:"handoff_json,omitempty"`
	Source     string          `json:"handoff_source,omitempty"`
	Degraded   bool            `json:"degraded"`
	HandoffJob string          `json:"handoff_job_id,omitempty"`
	Count      int             `json:"job_count"`
	Input      *int            `json:"last_input_tokens,omitempty"`
	Failures   int             `json:"resume_failures"`
	End        string          `json:"last_end,omitempty"`
	Created    int64           `json:"created_at"`
	Activated  *int64          `json:"activated_at,omitempty"`
	Ended      *int64          `json:"ended_at,omitempty"`
	Used       *int64          `json:"last_used_at,omitempty"`
}

func encoded(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
func laneEvent(tx *sql.Tx, now int64, l Lane, job, typ, actor string, detail any) error {
	_, err := tx.Exec("INSERT INTO session_events(lane_id,generation_id,job_id,at,type,actor,detail) VALUES(?,?,?,?,?,?,?)", l.ID, l.CurrentID, nullStr(job), now, typ, actor, encoded(detail))
	return err
}
func loadLane(ctx context.Context, q querier, id string, all bool) (Lane, error) {
	var l Lane
	var policy, req, blocked string
	err := q.QueryRowContext(ctx, `SELECT id,project,agent,role,target_worker,workdir,state,current_generation_id,coalesce(charter,''),policy,coalesce(rotation_request,'null'),coalesce(blocked_reason,''),consecutive_failures,created_by,created_at,updated_at,
 (SELECT count(*) FROM jobs WHERE lane_id=l.id AND state='queued'),(SELECT count(*) FROM jobs WHERE lane_id=l.id AND state='running')
 FROM session_lanes l WHERE id=?`, id).Scan(&l.ID, &l.Project, &l.Agent, &l.Role, &l.Worker, &l.Workdir, &l.State, &l.CurrentID, &l.Charter, &policy, &req, &blocked, &l.Failures, &l.Creator, &l.Created, &l.Updated, &l.Queued, &l.Running)
	if err == sql.ErrNoRows {
		return l, ErrNotFound
	}
	if err != nil {
		return l, err
	}
	l.Policy = json.RawMessage(policy)
	l.Blocked = json.RawMessage(blocked)
	if err = json.Unmarshal([]byte(req), &l.Request); err != nil {
		return l, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id,generation,coalesce(agent_session_id,''),worker,workdir,state,coalesce(predecessor_id,''),switch_trigger,coalesce(switch_reason,''),coalesce(handoff_json,''),coalesce(handoff_source,''),degraded,coalesce(handoff_job_id,''),job_count,last_input_tokens,resume_failures,coalesce(last_end,''),created_at,activated_at,ended_at,last_used_at FROM agent_sessions WHERE lane_id=? AND (? OR id=?) ORDER BY generation DESC`, id, all, l.CurrentID)
	if err != nil {
		return l, err
	}
	defer rows.Close()
	for rows.Next() {
		var g Generation
		var reason, h string
		if err = rows.Scan(&g.ID, &g.Number, &g.Session, &g.Worker, &g.Workdir, &g.State, &g.Previous, &g.Trigger, &reason, &h, &g.Source, &g.Degraded, &g.HandoffJob, &g.Count, &g.Input, &g.Failures, &g.End, &g.Created, &g.Activated, &g.Ended, &g.Used); err != nil {
			return l, err
		}
		g.Reason = json.RawMessage(reason)
		g.Handoff = json.RawMessage(h)
		if g.ID == l.CurrentID {
			l.Current = g
		}
		if all {
			l.Generations = append(l.Generations, g)
		}
	}
	return l, rows.Err()
}
func (s *Store) Lane(ctx context.Context, id string) (Lane, error) {
	return loadLane(ctx, s.db, id, true)
}
func (s *Store) Lanes(ctx context.Context, project, state string) ([]Lane, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT id FROM session_lanes WHERE (?='' OR project=?) AND (?='' OR state=?) ORDER BY project,agent,role", project, project, state, state)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Lane{}
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			return nil, e
		}
		l, e := loadLane(ctx, s.db, id, false)
		if e != nil {
			return nil, e
		}
		l.Current.Handoff = nil
		out = append(out, l)
	}
	return out, rows.Err()
}
func (s *Store) LaneEvents(ctx context.Context, id string) ([]json.RawMessage, error) {
	if _, err := loadLane(ctx, s.db, id, false); err != nil {
		return nil, err
	}
	rows, e := s.db.QueryContext(ctx, `SELECT json_object('id',id,'lane_id',lane_id,'generation_id',generation_id,'job_id',job_id,'at',at,'type',type,'actor',actor,'detail',json(detail)) FROM session_events WHERE lane_id=? ORDER BY id`, id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var v string
		if e = rows.Scan(&v); e != nil {
			return nil, e
		}
		out = append(out, json.RawMessage(v))
	}
	return out, rows.Err()
}
func sameDir(a, b string) bool {
	return workpath.Within(a, []string{b}) && workpath.Within(b, []string{a})
}
func (s *Store) destination(w, dir string) (string, error) {
	if s.opts.Route != nil {
		var err error
		w, err = s.opts.Route(w)
		if err != nil {
			return "", validationErr("%v", err)
		}
	}
	if strings.TrimSpace(w) == "" || s.opts.IsWorker != nil && !s.opts.IsWorker(w) || !workpath.IsAbs(dir) {
		return "", validationErr("registered target_worker and absolute workdir required")
	}
	return w, nil
}

// CreateLane creates a lane explicitly. Unless anySession is set (the
// owner), adopt_session_id only accepts sessions actor started; the check
// runs in the same transaction as the import.
func (s *Store) CreateLane(ctx context.Context, n NewLane, actor string, anySession bool) (l Lane, created bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if n.Adopt != "" && !anySession {
			owner, ok, e := sessionOwner(tx, n.Adopt)
			if e != nil {
				return e
			}
			if !ok || owner != actor {
				return ErrUnknownSession
			}
		}
		var e error
		l, created, e = s.ensureLane(ctx, tx, n, actor, false)
		return e
	})
	return
}
func (s *Store) ensureLane(ctx context.Context, tx *sql.Tx, n NewLane, actor string, auto bool) (Lane, bool, error) {
	var l Lane
	var id string
	if n.Role == "" {
		n.Role = "main"
	}
	if !laneName.MatchString(n.Project) || !laneName.MatchString(n.Role) || utf8.RuneCountInString(n.Charter) > 8000 {
		return l, false, validationErr("invalid project, role or charter")
	}
	if n.Adopt != "" {
		var a, w, d string
		err := tx.QueryRow("SELECT agent,coalesce(lease_owner,target_worker,''),workdir FROM jobs WHERE agent_session_id=? AND attempt>0 ORDER BY updated_at DESC,id DESC LIMIT 1", n.Adopt).Scan(&a, &w, &d)
		if err != nil && err != sql.ErrNoRows {
			return l, false, err
		}
		if err != nil || n.Agent != "" && n.Agent != a || n.Worker != "" && n.Worker != w || n.Workdir != "" && !sameDir(n.Workdir, d) {
			return l, false, ErrUnknownSession
		}
		n.Agent, n.Worker, n.Workdir = a, w, d
	}
	if n.Agent != "claude" && n.Agent != "codex" && n.Agent != "agy" {
		return l, false, validationErr("unsupported session agent")
	}
	p, err := parsePolicy(n.Policy)
	if err != nil {
		return l, false, err
	}
	err = tx.QueryRow("SELECT id FROM session_lanes WHERE project=? AND agent=? AND role=?", n.Project, n.Agent, n.Role).Scan(&id)
	if err == nil {
		l, err = loadLane(ctx, tx, id, false)
		if err != nil {
			return l, false, err
		}
		if auto && l.State == "closed" {
			return l, false, ErrLaneClosed
		}
		if n.Worker != "" && n.Worker != l.Worker || n.Workdir != "" && !sameDir(n.Workdir, l.Workdir) {
			if auto {
				return l, false, fmt.Errorf("%w: expected %s %s", ErrLaneMismatch, l.Worker, l.Workdir)
			}
			return l, false, ErrLaneConflict
		}
		if !auto && (l.Charter != n.Charter || string(l.Policy) != encoded(p) || n.Adopt != "" && n.Adopt != l.Current.Session || n.Adopt == "" && l.Current.Trigger == "adopt") {
			return l, false, ErrLaneConflict
		}
		return l, false, nil
	}
	if err != sql.ErrNoRows {
		return l, false, err
	}
	n.Worker, err = s.destination(n.Worker, n.Workdir)
	if err != nil {
		return l, false, err
	}
	now := s.now()
	l.ID = uuid.Must(uuid.NewV7()).String()
	l.CurrentID = uuid.Must(uuid.NewV7()).String()
	_, err = tx.Exec("INSERT INTO session_lanes(id,project,agent,role,target_worker,workdir,state,charter,policy,created_by,created_at,updated_at) VALUES(?,?,?,?,?,?,'active',?,?,?,?,?)", l.ID, n.Project, n.Agent, n.Role, n.Worker, n.Workdir, n.Charter, encoded(p), actor, now, now)
	if err != nil {
		return l, false, err
	}
	state, trigger := "pending", "initial"
	var activated any
	if n.Adopt != "" {
		state, trigger, activated = "active", "adopt", now
	}
	res, err := tx.Exec("INSERT INTO agent_sessions(id,lane_id,generation,agent,agent_session_id,worker,workdir,state,switch_trigger,created_at,activated_at) VALUES(?,?,1,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING", l.CurrentID, l.ID, n.Agent, nullStr(n.Adopt), n.Worker, n.Workdir, state, trigger, now, activated)
	if err != nil {
		return l, false, err
	}
	if count, _ := res.RowsAffected(); count == 0 {
		return l, false, ErrLaneConflict
	}
	if _, err = tx.Exec("UPDATE session_lanes SET current_generation_id=? WHERE id=?", l.CurrentID, l.ID); err != nil {
		return l, false, err
	}
	events := []string{"lane_created", "generation_started"}
	if n.Adopt != "" {
		events = append(events, "session_adopted")
	}
	for _, typ := range events {
		if err = laneEvent(tx, now, l, "", typ, actor, trigger); err != nil {
			return l, false, err
		}
	}
	l, err = loadLane(ctx, tx, l.ID, false)
	return l, true, err
}
func (s *Store) resolveLane(ctx context.Context, tx *sql.Tx, n *NewJob, actor string) (string, error) {
	spec := n.Session
	if spec != nil && (n.Mode == ModeResume || n.AgentSessionID != "") {
		return "", validationErr("session cannot specify a CLI session")
	}
	if spec == nil && n.Mode == ModeResume {
		var key SessionSpec
		err := tx.QueryRow("SELECT l.project,l.role FROM session_lanes l JOIN agent_sessions g ON l.current_generation_id=g.id WHERE l.state <> 'closed' AND g.agent=? AND g.agent_session_id=? AND g.state IN ('active','pending')", n.Agent, n.AgentSessionID).Scan(&key.Project, &key.Role)
		if err == sql.ErrNoRows {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		spec = &key
	}
	if spec == nil {
		return "", nil
	}
	l, _, err := s.ensureLane(ctx, tx, NewLane{SessionSpec: *spec, Agent: n.Agent, Worker: n.TargetWorker, Workdir: n.Workdir}, actor, true)
	if err != nil {
		return "", err
	}
	n.TargetWorker, n.Workdir = l.Worker, l.Workdir
	return l.ID, nil
}
