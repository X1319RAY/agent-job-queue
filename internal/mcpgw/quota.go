package mcpgw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"
)

type bucket struct {
	last      time.Time
	remaining float64
}

func (b *bucket) take(now time.Time, limit int, period time.Duration) bool {
	if b.last.IsZero() {
		b.remaining = float64(limit)
	} else {
		b.remaining = min(float64(limit), b.remaining+now.Sub(b.last).Seconds()*float64(limit)/period.Seconds())
	}
	b.last = now
	if b.remaining < 1 {
		return false
	}
	b.remaining--
	return true
}

const schema = `CREATE TABLE IF NOT EXISTS proposals(
 client TEXT NOT NULL, request_key TEXT PRIMARY KEY, digest BLOB NOT NULL,
 workspace TEXT NOT NULL, reserved INTEGER NOT NULL, job_id TEXT UNIQUE);
 CREATE INDEX IF NOT EXISTS daily ON proposals(client,reserved);
 CREATE TABLE IF NOT EXISTS publications(
 client TEXT NOT NULL, job_id TEXT NOT NULL, attempt INTEGER NOT NULL,
 body TEXT NOT NULL, digest BLOB NOT NULL, published_at INTEGER NOT NULL,
 PRIMARY KEY(client,job_id));`

func (g *Gateway) create(ctx context.Context, a *participant, p proposal) Result {
	// Serialize identical retries with their first submission, including the
	// upstream round trip. Different participants can submit independently.
	a.createMu.Lock()
	defer a.createMu.Unlock()
	if !g.healthy.Load() {
		return failure(unavailable)
	}
	now := time.Now()
	cutoff := now.Add(-24 * time.Hour).UnixNano()
	key := p.IdempotencyKey
	raw, _ := json.Marshal(struct {
		Workspace string
		Job       proposal
	}{p.Workspace, p})
	digest := sha256.Sum256(raw)
	if _, e := g.db.ExecContext(ctx, "DELETE FROM proposals WHERE client=? AND job_id IS NULL AND reserved<=?", a.Name, cutoff); e != nil {
		return failure("internal")
	}
	var previous []byte
	var id sql.NullString
	err := g.db.QueryRowContext(ctx, "SELECT digest,job_id FROM proposals WHERE request_key=?", key).Scan(&previous, &id)
	switch err {
	case nil:
		if !bytes.Equal(previous, digest[:]) {
			return failure("conflict")
		}
		if id.Valid {
			return g.get(ctx, a, id.String, true)
		}
		// A late retry may be the first POST that reaches the server.
		// Keep the slot for a full day from this attempt, even if its reply is lost.
		if _, e := g.db.ExecContext(ctx, "UPDATE proposals SET reserved=? WHERE request_key=? AND job_id IS NULL", now.UnixNano(), key); e != nil {
			return failure("internal")
		}
	case sql.ErrNoRows:
		if !a.hour.take(now, a.Limits.Hour, time.Hour) {
			return limited(time.Hour, a.Limits.Hour)
		}
		// A single SQLite statement makes the durable reservation conditional on
		// the rolling daily count. Uncertain outcomes count until reconciled.
		res, e := g.db.ExecContext(ctx, `INSERT INTO proposals(client,request_key,digest,workspace,reserved)
 SELECT ?,?,?,?,? WHERE (SELECT count(*) FROM proposals WHERE client=? AND reserved>?) < ?`, a.Name, key, digest[:], p.Workspace, now.UnixNano(), a.Name, cutoff, a.Limits.Day)
		if e != nil {
			return failure("internal")
		}
		n, e := res.RowsAffected()
		if e != nil {
			return failure("internal")
		}
		if n == 0 {
			a.hour.remaining++
			var oldest int64
			if e := g.db.QueryRowContext(ctx, "SELECT min(reserved) FROM proposals WHERE client=? AND reserved>?", a.Name, cutoff).Scan(&oldest); e != nil {
				return failure("internal")
			}
			return limited(time.Unix(0, oldest).Add(24*time.Hour).Sub(now), 1)
		}
	default:
		return failure("internal")
	}
	// POST with the same key is the upstream's idempotent lookup. Never
	// release on a transport failure: the server may already have committed.
	for attempt := 0; attempt < 2; attempt++ {
		var j job
		status, e := a.upstream.Do(ctx, "POST", "/jobs", p, &j)
		if e == nil && (status == 200 || status == 201) && j.ID != "" && j.State != "" {
			if _, e = g.db.ExecContext(ctx, "UPDATE proposals SET job_id=?,reserved=? WHERE request_key=?", j.ID, time.Now().UnixNano(), key); e != nil {
				return failure("internal")
			}
			return g.response(ctx, a, j, true)
		}
		code := map[int]string{400: "validation", 409: "conflict", 429: "too_many_pending"}[status]
		if code != "" {
			if _, e = g.db.ExecContext(ctx, "DELETE FROM proposals WHERE request_key=? AND job_id IS NULL", key); e != nil {
				return failure("internal")
			}
			if err == sql.ErrNoRows {
				a.hour.remaining++
			}
			return failure(code)
		}
		if ctx.Err() != nil || status != 0 || !g.healthy.Load() {
			break
		}
	}
	return failure(unavailable)
}

// Wait for one full token to refill, rounded up to whole seconds.
func limited(period time.Duration, count int) Result {
	r := failure("rate_limited")
	r.Structured.(object)["retry_after_seconds"] = max(1, (period/time.Duration(count)+time.Second-1)/time.Second)
	return r
}
