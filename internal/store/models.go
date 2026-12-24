package store

import (
	"context"
	"database/sql"
	"regexp"
)

type Models map[string]map[string]string

var modelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+@\[\]-]{0,255}$`)

func validTier(t string) bool { return t == "light" || t == "standard" || t == "deep" }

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

// SetModels replaces the whole table atomically. Missing entries use CLI defaults.
func (s *Store) SetModels(ctx context.Context, m Models) error {
	if m == nil {
		return validationErr("expected a model table")
	}
	for agent, tiers := range m {
		if (agent != "claude" && agent != "codex" && agent != "agy") || tiers == nil {
			return validationErr("expected tiers for claude, codex or agy")
		}
		for tier, model := range tiers {
			if !validTier(tier) || !modelName.MatchString(model) {
				return validationErr("invalid tier or model")
			}
		}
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
