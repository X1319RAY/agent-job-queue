package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Models is a tier table: agent -> tier -> model.
type Models map[string]map[string]string

var modelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+@\[\]-]{0,255}$`)

func validTier(t string) bool { return t == "light" || t == "standard" || t == "deep" }

func validModelAgent(a string) bool { return a == "claude" || a == "codex" || a == "agy" }

func validateTiers(m Models) error {
	if m == nil {
		return validationErr("expected a model table")
	}
	for agent, tiers := range m {
		if !validModelAgent(agent) || tiers == nil {
			return validationErr("expected tiers for claude, codex or agy")
		}
		for tier, model := range tiers {
			if !validTier(tier) || !modelName.MatchString(model) {
				return validationErr("invalid tier or model")
			}
		}
	}
	return nil
}

// Models returns the global tier table (the default for workers without their own).
func (s *Store) Models(ctx context.Context) (Models, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT agent,tier,model FROM model_tiers")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := Models{}
	for rows.Next() {
		var agent, tier, model string
		if err := rows.Scan(&agent, &tier, &model); err != nil {
			return nil, err
		}
		if m[agent] == nil {
			m[agent] = map[string]string{}
		}
		m[agent][tier] = model
	}
	return m, rows.Err()
}

// SetModels replaces the global table atomically. Missing entries use CLI defaults.
func (s *Store) SetModels(ctx context.Context, m Models) error {
	if err := validateTiers(m); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM model_tiers"); err != nil {
			return err
		}
		for agent, tiers := range m {
			for tier, model := range tiers {
				if _, err := tx.ExecContext(ctx, "INSERT INTO model_tiers(agent,tier,model) VALUES(?,?,?)", agent, tier, model); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// WorkerTiers returns worker's own tier table (empty if it uses the global one).
func (s *Store) WorkerTiers(ctx context.Context, worker string) (Models, error) {
	all, err := s.workerTiers(ctx, "WHERE worker = ?", worker)
	if err != nil {
		return nil, err
	}
	if m := all[worker]; m != nil {
		return m, nil
	}
	return Models{}, nil
}

// AllWorkerTiers returns every worker's own tier table, keyed by worker.
func (s *Store) AllWorkerTiers(ctx context.Context) (map[string]Models, error) {
	return s.workerTiers(ctx, "")
}

func (s *Store) workerTiers(ctx context.Context, where string, args ...any) (map[string]Models, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT worker,agent,tier,model FROM worker_model_tiers "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Models{}
	for rows.Next() {
		var worker, agent, tier, model string
		if err := rows.Scan(&worker, &agent, &tier, &model); err != nil {
			return nil, err
		}
		if out[worker] == nil {
			out[worker] = Models{}
		}
		if out[worker][agent] == nil {
			out[worker][agent] = map[string]string{}
		}
		out[worker][agent][tier] = model
	}
	return out, rows.Err()
}

// SetWorkerTiers replaces worker's own tier table. Entries it leaves out fall
// back to the global table; an empty table makes the worker use the global
// one again. Models need not appear in any reported list.
func (s *Store) SetWorkerTiers(ctx context.Context, worker string, m Models) error {
	if worker == "" || len(worker) > 200 {
		return validationErr("worker is required")
	}
	if err := validateTiers(m); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM worker_model_tiers WHERE worker = ?", worker); err != nil {
			return err
		}
		for agent, tiers := range m {
			for tier, model := range tiers {
				if _, err := tx.ExecContext(ctx, "INSERT INTO worker_model_tiers(worker,agent,tier,model) VALUES(?,?,?,?)",
					worker, agent, tier, model); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ModelInfo is one model a worker can use.
type ModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
}

// AgentModels is the model list one worker reported for one agent. It is a
// list of candidates for people choosing a model; it never decides which jobs
// a worker may take or what a job is allowed to do.
type AgentModels struct {
	Source     string      `json:"source"` // static | cache | command | builtin
	FetchedAt  *time.Time  `json:"fetched_at,omitempty"`
	Models     []ModelInfo `json:"models"`
	Error      string      `json:"error,omitempty"`
	ReportedAt time.Time   `json:"reported_at"`
}

const maxReportedModels = 200

func validateAgentModels(agent string, a AgentModels) error {
	if !validModelAgent(agent) {
		return validationErr("expected models for claude, codex or agy")
	}
	switch a.Source {
	case "static", "cache", "command", "builtin":
	default:
		return validationErr("source must be static, cache, command or builtin")
	}
	if len(a.Models) > maxReportedModels {
		return validationErr("at most %d models per agent", maxReportedModels)
	}
	for _, m := range a.Models {
		if !modelName.MatchString(m.ID) || !plainText(m.DisplayName, 128) {
			return validationErr("invalid model id or display name")
		}
	}
	if !plainText(a.Error, 500) {
		return validationErr("invalid error text")
	}
	return nil
}

func plainText(v string, limit int) bool {
	if len(v) > limit || !utf8.ValidString(v) {
		return false
	}
	return !strings.ContainsFunc(v, unicode.IsControl)
}

// SetWorkerModels stores worker's complete report: agents left out are dropped.
func (s *Store) SetWorkerModels(ctx context.Context, worker string, report map[string]AgentModels) error {
	if worker == "" {
		return validationErr("worker is required")
	}
	for agent, a := range report {
		if err := validateAgentModels(agent, a); err != nil {
			return err
		}
	}
	now := s.now()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM worker_models WHERE worker = ?", worker); err != nil {
			return err
		}
		for agent, a := range report {
			list := a.Models
			if list == nil {
				list = []ModelInfo{}
			}
			body, err := json.Marshal(list)
			if err != nil {
				return err
			}
			var fetched any
			if a.FetchedAt != nil {
				fetched = a.FetchedAt.UnixMilli()
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO worker_models(worker,agent,source,models_json,error,fetched_at,reported_at)
				VALUES(?,?,?,?,?,?,?)`, worker, agent, a.Source, string(body), nullStr(a.Error), fetched, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// WorkerModels returns every stored report, keyed by worker and agent.
func (s *Store) WorkerModels(ctx context.Context) (map[string]map[string]AgentModels, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT worker,agent,source,models_json,error,fetched_at,reported_at FROM worker_models")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]AgentModels{}
	for rows.Next() {
		var worker, agent, body string
		var a AgentModels
		var errText sql.NullString
		var fetched sql.NullInt64
		var reported int64
		if err := rows.Scan(&worker, &agent, &a.Source, &body, &errText, &fetched, &reported); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(body), &a.Models); err != nil {
			return nil, err
		}
		if a.Models == nil {
			a.Models = []ModelInfo{}
		}
		a.Error = errText.String
		if fetched.Valid {
			t := time.UnixMilli(fetched.Int64).UTC()
			a.FetchedAt = &t
		}
		a.ReportedAt = time.UnixMilli(reported).UTC()
		if out[worker] == nil {
			out[worker] = map[string]AgentModels{}
		}
		out[worker][agent] = a
	}
	return out, rows.Err()
}
