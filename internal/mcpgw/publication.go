package mcpgw

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Publish records an operator-reviewed copy. Only the local CLI may call it.
// For a fix, id is the source fix job's ID.
func (g *Gateway) Publish(ctx context.Context, name, id string, attempt int, text string) error {
	if !nameRE.MatchString(name) || uuid.Validate(id) != nil || attempt < 1 || !utf8.ValidString(text) {
		return errors.New("invalid publication")
	}
	digest := sha256.Sum256([]byte(text))
	_, err := g.db.ExecContext(ctx, `INSERT OR REPLACE INTO publications(client,job_id,attempt,body,digest,published_at) VALUES(?,?,?,?,?,?)`, name, id, attempt, text, digest[:], time.Now().UnixNano())
	return err
}

func (g *Gateway) publication(ctx context.Context, name, id string, v object) error {
	var text string
	err := g.db.QueryRowContext(ctx, `SELECT substr(body,1,8001) FROM publications WHERE client=? AND job_id=?`, name, id).Scan(&text)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	r := []rune(text)
	v["published"] = true
	v["result"] = object{"text": string(r[:min(len(r), 8000)]), "truncated": len(r) > 8000}
	return nil
}
