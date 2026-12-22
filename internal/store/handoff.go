package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"strings"
	"unicode/utf8"
)

const HandoffOutputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["purpose", "decisions", "artifacts", "open_tasks", "constraints", "notes"],
  "properties": {
    "purpose":     {"type": "string"},
    "decisions":   {"type": "array", "items": {"type": "object", "additionalProperties": false,
                    "required": ["decision", "reason"],
                    "properties": {"decision": {"type": "string"}, "reason": {"type": "string"}}}},
    "artifacts":   {"type": "array", "items": {"type": "object", "additionalProperties": false,
                    "required": ["path", "description"],
                    "properties": {"path": {"type": "string"}, "description": {"type": "string"}}}},
    "open_tasks":  {"type": "array", "items": {"type": "string"}},
    "constraints": {"type": "array", "items": {"type": "string"}},
    "notes":       {"type": "string"}
  }
}`

type digestJob struct {
	ID          string   `json:"job_id"`
	Title       string   `json:"title"`
	State       string   `json:"state"`
	Review      string   `json:"review_status,omitempty"`
	Finished    *int64   `json:"finished_at,omitempty"`
	ArtifactDir string   `json:"artifact_dir,omitempty"`
	Artifacts   []string `json:"artifacts,omitempty"`
	Tail        string   `json:"result_tail,omitempty"`
}
type digest struct {
	Recent []digestJob `json:"recent_jobs"`
	Open   []digestJob `json:"unfinished_jobs"`
}
type handoff struct {
	Lane      map[string]string `json:"lane"`
	From      int               `json:"from_generation"`
	To        int               `json:"to_generation"`
	Trigger   string            `json:"trigger"`
	Reason    string            `json:"reason"`
	Detail    string            `json:"detail"`
	Source    string            `json:"source"`
	Degraded  bool              `json:"degraded"`
	Charter   string            `json:"charter"`
	Output    map[string]any    `json:"agent_handoff,omitempty"`
	Digest    digest            `json:"digest"`
	Truncated bool              `json:"truncated,omitempty"`
}

func buildHandoff(tx *sql.Tx, l Lane, job string, out map[string]any) (handoff, error) {
	r, g := l.Request, l.Current
	h := handoff{Lane: map[string]string{"project": l.Project, "agent": l.Agent, "role": l.Role}, From: g.Number, To: g.Number + 1, Trigger: r.Trigger, Reason: r.Reason, Detail: r.Detail, Charter: l.Charter, Output: out, Source: "digest", Digest: digest{[]digestJob{}, []digestJob{}}}
	if out != nil {
		h.Source = "agent"
	} else {
		h.Degraded = g.State == "lost" || job != "" || r.Worker != "" && r.Worker != l.Worker || r.Workdir != "" && !sameDir(r.Workdir, l.Workdir)
	}
	rows, e := tx.Query(`SELECT id,coalesce(title,''),state,coalesce(review_status,''),finished_at,coalesce(result_json,'{}')
 FROM jobs WHERE lane_id=? AND lane_op IS NULL AND (
 state IN ('queued','running','awaiting_approval') OR id IN (
 SELECT id FROM jobs WHERE generation_id=? AND lane_op IS NULL AND state IN ('succeeded','dead','cancelled')
 ORDER BY created_at DESC,id DESC LIMIT 10))
 ORDER BY created_at DESC,id DESC`, l.ID, g.ID)
	if e != nil {
		return h, e
	}
	defer rows.Close()
	for rows.Next() {
		var j digestJob
		var raw string
		if e = rows.Scan(&j.ID, &j.Title, &j.State, &j.Review, &j.Finished, &raw); e != nil {
			return h, e
		}
		if !isTerminal(j.State) {
			h.Digest.Open = append(h.Digest.Open, j)
			continue
		}
		if len(h.Digest.Recent) >= 10 {
			continue
		}
		var result struct {
			Text      string
			Dir       string `json:"artifact_dir"`
			Artifacts []struct{ Path string }
		}
		_ = json.Unmarshal([]byte(raw), &result)
		j.ArtifactDir = result.Dir
		for _, a := range result.Artifacts {
			j.Artifacts = append(j.Artifacts, a.Path)
		}
		tail := []rune(result.Text)
		if len(tail) > 500 {
			tail = tail[len(tail)-500:]
		}
		j.Tail = string(tail)
		h.Digest.Recent = append(h.Digest.Recent, j)
	}
	if err := rows.Err(); err != nil {
		return h, err
	}
	// Keep the document valid JSON when shortening oversized answers.
	for size := utf8.RuneCountInString(encoded(h)); size > 32000; size = utf8.RuneCountInString(encoded(h)) {
		h.Truncated = true
		if notes, ok := out["notes"].(string); ok && notes != "" {
			runes := []rune(notes)
			out["notes"] = string(runes[:max(0, len(runes)-(size-32000))])
			continue
		}
		if utf8.RuneCountInString(h.Detail) > 1000 {
			h.Detail = string([]rune(h.Detail)[:1000])
			continue
		}
		if utf8.RuneCountInString(h.Reason) > 200 {
			h.Reason = string([]rune(h.Reason)[:200])
			continue
		}
		if n := len(h.Digest.Open); n > 0 {
			h.Digest.Open = h.Digest.Open[:n/2]
			continue
		}
		if n := len(h.Digest.Recent); n > 0 {
			h.Digest.Recent = h.Digest.Recent[:n-1]
			continue
		}
		if h.Output != nil {
			h.Output = nil
			h.Source = "digest"
			h.Degraded = true
			continue
		}
		h.Detail = ""
		h.Reason = "truncated"
		h.Charter = string([]rune(h.Charter)[:len([]rune(h.Charter))/2])
	}
	return h, nil
}
func nextGeneration(tx *sql.Tx, now int64, l Lane, job string, out map[string]any) error {
	h, e := buildHandoff(tx, l, job, out)
	if e != nil {
		return e
	}
	g, r := l.Current, l.Request
	if g.State != "lost" {
		if _, e = tx.Exec("UPDATE agent_sessions SET state='retired',ended_at=? WHERE id=?", now, g.ID); e != nil {
			return e
		}
		if e = laneEvent(tx, now, l, job, "generation_retired", r.Actor, r); e != nil {
			return e
		}
	}
	if r.Worker != "" {
		l.Worker = r.Worker
	}
	if r.Workdir != "" {
		l.Workdir = r.Workdir
	}
	l.CurrentID = uuid.Must(uuid.NewV7()).String()
	_, e = tx.Exec(`INSERT INTO agent_sessions(id,lane_id,generation,agent,worker,workdir,state,predecessor_id,switch_trigger,switch_reason,handoff_json,handoff_source,degraded,handoff_job_id,created_at) VALUES(?,?,?,?,?,?,'pending',?,?,?,?,?,?,?,?)`, l.CurrentID, l.ID, h.To, l.Agent, l.Worker, l.Workdir, g.ID, r.Trigger, encoded(r), encoded(h), h.Source, h.Degraded, nullStr(job), now)
	if e != nil {
		return e
	}
	_, e = tx.Exec("UPDATE session_lanes SET current_generation_id=?,state='active',rotation_request=NULL,blocked_reason=NULL,target_worker=?,workdir=?,updated_at=? WHERE id=?", l.CurrentID, l.Worker, l.Workdir, now, l.ID)
	if e != nil {
		return e
	}
	return laneEvent(tx, now, l, job, "generation_started", r.Actor, r)
}

// Manual reason and detail are caller-supplied audit data.
func rotationCode(trigger, reason string) string {
	if trigger == "manual" {
		return "manual"
	}
	return reason
}

func preamble(l Lane) string {
	var b strings.Builder
	var h handoff
	if len(l.Current.Handoff) > 0 {
		if json.Unmarshal(l.Current.Handoff, &h) != nil {
			h = handoff{To: l.Current.Number, Degraded: true, Reason: "unavailable"}
		}
		fmt.Fprintf(&b, "## ajq session handoff (%s / %s / %s, generation %d)\nYou are continuing work started in an earlier session.\nReason for the new session: %s\n", l.Project, l.Agent, l.Role, h.To, rotationCode(h.Trigger, h.Reason))
		if h.Degraded {
			b.WriteString("Warning (degraded handoff): rebuilt from ajq records only. Verify the current state of files before relying on it.\n")
		}
	}
	if l.Charter != "" {
		fmt.Fprintf(&b, "### Charter\n%s\n", l.Charter)
	}
	for _, key := range []string{"purpose", "decisions", "artifacts", "open_tasks", "constraints", "notes"} {
		if v, ok := h.Output[key]; ok {
			fmt.Fprintf(&b, "### %s\n%s\n", strings.ReplaceAll(key, "_", " "), encoded(v))
		}
	}
	if h.To > 0 {
		fmt.Fprintf(&b, "### Recent jobs\n%s\n", encoded(h.Digest))
	}
	if b.Len() > 0 {
		b.WriteString("---\n## This job")
	}
	return b.String()
}
