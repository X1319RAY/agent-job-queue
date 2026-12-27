package store

import (
	"context"
	"encoding/json"
	"fmt"
)

// Notice kinds sent to the user's webhook. Notices carry enumerated values
// only (IDs, token names, agent, permission, marks, reason codes), never
// titles, prompts or output (R17).
const (
	NoticeApproval   = "approval"   // a job waits for approval
	NoticeForwarded  = "forwarded"  // the orchestrator forwarded an escalation to the user
	NoticeEscalation = "escalation" // an open escalation, sent when no orchestrator is configured
)

type Notice struct {
	Project    string   `json:"project,omitempty"`
	Ref        string   `json:"ref"`
	Kind       string   `json:"kind"`
	JobID      string   `json:"job_id"`
	CreatedBy  string   `json:"created_by,omitempty"`
	Agent      string   `json:"agent,omitempty"`
	Permission string   `json:"permission,omitempty"`
	Ops        []string `json:"ops,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// PendingNotices lists notices not yet sent, oldest first. Open escalations
// that were not forwarded are included when allEscalations is true (there is
// no orchestrator). Emergency stops are included even after resolution.
func (s *Store) PendingNotices(ctx context.Context, allEscalations bool) ([]Notice, error) {
	out := []Notice{}
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_by, agent, permission,
		coalesce((SELECT ops FROM job_ops WHERE job_ops.job_id = jobs.id),'[]') FROM jobs
		WHERE state = 'awaiting_approval' AND NOT EXISTS (SELECT 1 FROM notify_sent WHERE ref = 'approval:' || jobs.id)
		ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var n Notice
		var ops string
		if err := rows.Scan(&n.JobID, &n.CreatedBy, &n.Agent, &n.Permission, &ops); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(ops), &n.Ops)
		n.Kind, n.Ref = NoticeApproval, "approval:"+n.JobID
		out = append(out, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Kill switch notices keep the same ref if the escalation is later forwarded.
	rows, err = s.db.QueryContext(ctx, `WITH pending AS (
		SELECT e.id, COALESCE(e.job_id,''), e.reason,
			e.forwarded = 1 AND e.reason <> 'kill_switch' AS forwarded_notice, COALESCE(j.agent,''),COALESCE(e.project,'')
		FROM escalations e LEFT JOIN jobs j ON j.id = e.job_id
		WHERE e.reason='kill_switch' OR (e.state = 'open' AND (e.forwarded = 1 OR (? AND e.job_id IS NOT NULL)))
	)
	SELECT * FROM pending
	WHERE NOT EXISTS (SELECT 1 FROM notify_sent WHERE ref = (CASE WHEN forwarded_notice THEN 'forward:' ELSE 'escalation:' END) || pending.id)
	ORDER BY id`, allEscalations)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n Notice
		var id int64
		var forwarded bool
		if err := rows.Scan(&id, &n.JobID, &n.Reason, &forwarded, &n.Agent, &n.Project); err != nil {
			return nil, err
		}
		n.Kind, n.Ref = NoticeEscalation, fmt.Sprintf("escalation:%d", id)
		if forwarded {
			n.Kind, n.Ref = NoticeForwarded, fmt.Sprintf("forward:%d", id)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// MarkNoticesSent records refs as delivered.
func (s *Store) MarkNoticesSent(ctx context.Context, refs ...string) error {
	now := s.now()
	for _, r := range refs {
		if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO notify_sent (ref, sent_at) VALUES (?, ?)`, r, now); err != nil {
			return err
		}
	}
	return nil
}

// MarkAllNoticesSent marks everything currently pending as sent, so that
// turning the webhook on does not replay old items.
func (s *Store) MarkAllNoticesSent(ctx context.Context) error {
	ns, err := s.PendingNotices(ctx, true)
	if err != nil {
		return err
	}
	refs := make([]string, len(ns))
	for i, n := range ns {
		refs[i] = n.Ref
	}
	return s.MarkNoticesSent(ctx, refs...)
}
