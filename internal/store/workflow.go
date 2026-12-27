package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const defaultReviewRounds = 2

// ReviewOutputSchema is the fixed output schema for review jobs. It follows the
// strict structured-output rules (every property required, no extra properties)
// so it can be passed to `codex exec --output-schema` as-is.
const ReviewOutputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["verdict", "severity", "issues"],
  "properties": {
    "verdict": {"type": "string", "enum": ["approved", "changes_requested", "blocked"]},
    "severity": {"type": "string", "enum": ["none", "minor", "major", "critical"]},
    "issues": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "title", "detail"],
        "properties": {
          "id": {"type": "string"},
          "title": {"type": "string"},
          "detail": {"type": "string"}
        }
      }
    }
  }
}`

type reviewOutput struct {
	Verdict  string        `json:"verdict"`
	Severity string        `json:"severity"`
	Issues   []reviewIssue `json:"issues"`
}

type reviewIssue struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

// onSucceeded drives the review loop. The state machine, not an AI, decides
// what happens next.
func (s *Store) onSucceeded(ctx context.Context, tx *sql.Tx, now int64, j Job) error {
	switch {
	case j.Kind == KindProduce && j.AutoReview:
		if err := setReviewStatus(ctx, tx, now, j.ID, ReviewPending, "system", nil); err != nil {
			return err
		}
		root, err := getJob(ctx, tx, j.ID)
		if err != nil {
			return err
		}
		return s.createReview(ctx, tx, now, root, j, 1)
	case j.Kind == KindReview && j.RootID != "":
		return s.onReviewDone(ctx, tx, now, j)
	case j.Kind == KindFix && j.RootID != "":
		root, err := getJob(ctx, tx, j.RootID)
		if err != nil {
			return err
		}
		if err := setReviewStatus(ctx, tx, now, root.ID, ReviewPending, "system", nil); err != nil {
			return err
		}
		return s.createReview(ctx, tx, now, root, j, j.ReviewRound+1)
	}
	return nil
}

func (s *Store) onReviewDone(ctx context.Context, tx *sql.Tx, now int64, review Job) error {
	root, err := getJob(ctx, tx, review.RootID)
	if err != nil {
		return err
	}
	out, err := parseReview(review.Result)
	if err != nil {
		return escalate(ctx, tx, now, root.ID, "system", "invalid review output: "+err.Error())
	}
	switch out.Verdict {
	case "approved":
		return setReviewStatus(ctx, tx, now, root.ID, ReviewApproved, "system", map[string]any{"review_job": review.ID})
	case "blocked":
		return escalate(ctx, tx, now, root.ID, "system", "reviewer returned blocked")
	case "changes_requested":
		if review.ReviewRound >= root.MaxReviewRounds {
			return escalate(ctx, tx, now, root.ID, "system",
				fmt.Sprintf("review round limit reached (%d)", root.MaxReviewRounds))
		}
		if prev, ok, err := previousReview(ctx, tx, root.ID, review.ReviewRound-1); err != nil {
			return err
		} else if ok {
			if po, err := parseReview(prev.Result); err == nil && issueKey(po.Issues) == issueKey(out.Issues) {
				return escalate(ctx, tx, now, root.ID, "system", "reviewer repeated the previous issues")
			}
		}
		if err := setReviewStatus(ctx, tx, now, root.ID, ReviewChangesRequested, "system", map[string]any{"review_job": review.ID}); err != nil {
			return err
		}
		return s.createFix(ctx, tx, now, root, review, out)
	default:
		return escalate(ctx, tx, now, root.ID, "system", "unknown verdict "+out.Verdict)
	}
}

// parseReview reads the structured output the worker placed at result.output.
func parseReview(result json.RawMessage) (reviewOutput, error) {
	var env struct {
		Output *reviewOutput `json:"output"`
	}
	if err := json.Unmarshal(result, &env); err != nil {
		return reviewOutput{}, err
	}
	if env.Output == nil {
		return reviewOutput{}, fmt.Errorf("result.output is missing")
	}
	return *env.Output, nil
}

// issueKey identifies a set of issues independent of order. IDs are preferred;
// titles are the fallback when the reviewer left IDs empty.
func issueKey(issues []reviewIssue) string {
	keys := []string{}
	for _, i := range issues {
		k := strings.TrimSpace(i.ID)
		if k == "" {
			k = strings.ToLower(strings.TrimSpace(i.Title))
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, "\x00")
}

func previousReview(ctx context.Context, tx *sql.Tx, rootID string, round int) (Job, bool, error) {
	if round < 1 {
		return Job{}, false, nil
	}
	j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs
		WHERE root_id = ? AND kind = 'review' AND review_round = ? AND state = 'succeeded'`, rootID, round))
	if err == sql.ErrNoRows {
		return Job{}, false, nil
	}
	return j, err == nil, err
}

func (s *Store) reviewerFor(root Job) string {
	if root.ReviewAgent != "" {
		return root.ReviewAgent
	}
	return s.opts.ReviewAgentFor[root.Agent]
}

// workflowTarget is the worker a workflow runs on: the one the root was aimed
// at, or else the one that ran it. Children run there because the working
// directory and the agent's session files are on that machine.
func workflowTarget(root Job) string {
	if root.TargetWorker != "" {
		return root.TargetWorker
	}
	return root.LeaseOwner
}

func (s *Store) createReview(ctx context.Context, tx *sql.Tx, now int64, root, subject Job, round int) error {
	reviewer := s.reviewerFor(root)
	if reviewer == "" || reviewer == root.Agent {
		return escalate(ctx, tx, now, root.ID, "system", "no reviewer from a different vendor is configured for agent "+root.Agent)
	}
	prompt := fmt.Sprintf(`You are reviewing work that another AI agent produced. Do not modify any files.

## Original task
%s

## Working directory
%s

## Producer's final report (JSON, review round %d)
%s

## How to answer
Inspect the work in the working directory. Reply with JSON only, matching the provided schema:
verdict is "approved", "changes_requested" or "blocked" (blocked = cannot be fixed by the producer
without a human decision). Give every issue a short stable id (for example "missing-tests") so that
repeated issues can be detected across rounds.`, root.Prompt, root.Workdir, round, string(subject.Result))
	tier := root.Tier
	if tier == "light" {
		tier = "standard"
	}
	_, _, err := insertJob(ctx, tx, now, jobRow{project: root.Project,
		tier: tier,
		key:  fmt.Sprintf("%s:review:%d", root.ID, round), title: root.Title, parent: subject.ID, root: root.ID,
		kind: KindReview, agent: reviewer, mode: ModeNew, permission: PermReadOnly,
		workdir: root.Workdir, prompt: prompt, schema: json.RawMessage(ReviewOutputSchema),
		state: StateQueued, target: workflowTarget(root), maxAttempts: root.MaxAttempts,
		reviewRound: round, maxReviewRounds: root.MaxReviewRounds, createdBy: "system",
	})
	return err
}

func (s *Store) createFix(ctx context.Context, tx *sql.Tx, now int64, root, review Job, out reviewOutput) error {
	issues, _ := json.MarshalIndent(out.Issues, "", "  ")
	var session string
	var err error
	if root.LaneID == "" {
		session, err = latestProducerSession(ctx, tx, root.ID)
		if err != nil {
			return err
		}
	}
	mode := ModeResume
	prompt := fmt.Sprintf(`A reviewer requested changes to your previous work (review round %d, severity %s).
Address every issue below, then reply with the complete corrected result in the format the original task asks for.
Do not add a summary of your changes unless the original task asks for one: the reviewer checks your reply against the original task.

## Issues (JSON)
%s`, review.ReviewRound, out.Severity, issues)
	if root.LaneID != "" {
		// bindLane adds the original task only if claim selects a new session.
		mode = ModeNew
	} else if session == "" {
		// No session to resume (e.g. the CLI did not report one): start fresh with full context.
		mode = ModeNew
		prompt = fmt.Sprintf("## Original task\n%s\n\n%s", root.Prompt, prompt)
	}
	_, _, err = insertJob(ctx, tx, now, jobRow{project: root.Project,
		key: fmt.Sprintf("%s:fix:%d", root.ID, review.ReviewRound), title: root.Title, parent: review.ID, root: root.ID,
		lane: root.LaneID, tier: root.Tier, model: root.Model, kind: KindFix, agent: root.Agent, mode: mode, permission: root.Permission,
		workdir: root.Workdir, prompt: prompt, artifacts: root.ExpectedArtifacts, schema: root.OutputSchema,
		state: StateQueued, target: workflowTarget(root), session: session, maxAttempts: root.MaxAttempts,
		reviewRound: review.ReviewRound, maxReviewRounds: root.MaxReviewRounds, createdBy: "system",
	})
	return err
}

func latestProducerSession(ctx context.Context, tx *sql.Tx, rootID string) (string, error) {
	var sess sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT agent_session_id FROM jobs
		WHERE (id = ? OR root_id = ?) AND kind IN ('produce','fix') AND state = 'succeeded'
		  AND agent_session_id IS NOT NULL
		ORDER BY review_round DESC LIMIT 1`, rootID, rootID).Scan(&sess)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return sess.String, err
}

func setReviewStatus(ctx context.Context, tx *sql.Tx, now int64, rootID, status, actor string, detail map[string]any) error {
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET review_status = ?, updated_at = ? WHERE id = ?`, status, now, rootID); err != nil {
		return err
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["review_status"] = status
	return addEvent(ctx, tx, now, rootID, "review_status", "", "", 0, actor, detail)
}

func escalate(ctx context.Context, tx *sql.Tx, now int64, rootID, actor, reason string) error {
	var cur sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT review_status FROM jobs WHERE id = ?`, rootID).Scan(&cur); err != nil {
		return err
	}
	if cur.String == ReviewEscalated || cur.String == ReviewApproved {
		return nil
	}
	if err := setReviewStatus(ctx, tx, now, rootID, ReviewEscalated, actor, map[string]any{"reason": reason}); err != nil {
		return err
	}
	return addEscalation(ctx, tx, now, rootID, ReasonReviewEscalated, nil)
}
