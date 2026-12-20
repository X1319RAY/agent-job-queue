package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/client"
)

// outboxEntry is a result waiting to be delivered. It is written to disk before
// the first send attempt, so a network outage or a worker crash does not lose it.
type outboxEntry struct {
	Kind        string          `json:"kind"` // complete | fail
	JobID       string          `json:"job_id"`
	Attempt     int             `json:"attempt"`
	Body        json.RawMessage `json:"body"`
	PromoteFrom string          `json:"promote_from,omitempty"` // attempt dir, renamed on accepted completion
	PromoteTo   string          `json:"promote_to,omitempty"`
}

func (w *Worker) outboxDir() string { return filepath.Join(w.cfg.DataDir, "outbox") }

func (w *Worker) report(ctx context.Context, e outboxEntry) {
	path := filepath.Join(w.outboxDir(), fmt.Sprintf("%s-%d-%s.json", e.JobID, e.Attempt, e.Kind))
	if err := writeFileAtomic(path, mustJSON(e)); err != nil {
		w.log.Error("outbox write failed; sending directly", "job", e.JobID, "err", err)
	}
	w.outboxMu.Lock()
	defer w.outboxMu.Unlock()
	w.deliver(ctx, path, e)
}

// FlushOutbox retries every pending result.
func (w *Worker) FlushOutbox(ctx context.Context) {
	w.outboxMu.Lock()
	defer w.outboxMu.Unlock()
	files, _ := filepath.Glob(filepath.Join(w.outboxDir(), "*.json"))
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var e outboxEntry
		if err := json.Unmarshal(b, &e); err != nil {
			w.log.Error("corrupt outbox entry", "file", p, "err", err)
			w.quarantine(p)
			continue
		}
		w.deliver(ctx, p, e)
	}
}

func (w *Worker) deliver(ctx context.Context, path string, e outboxEntry) {
	sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := w.cfg.Client.Report(sendCtx, e.Kind, e.JobID, e.Body)
	var he *client.HTTPError
	switch {
	case err == nil:
		if e.PromoteFrom != "" {
			if perr := promote(e.PromoteFrom, e.PromoteTo); perr != nil {
				w.log.Error("artifact promotion failed; will retry", "job", e.JobID, "err", perr)
				return // keep the entry; resend is idempotent
			}
		}
		_ = os.Remove(path)
	case errors.Is(err, client.ErrConflict):
		// The attempt is stale (lease expired or job cancelled): drop the report and
		// leave the attempt directory unpublished.
		w.log.Warn("report rejected as stale", "job", e.JobID, "attempt", e.Attempt, "err", err)
		_ = os.Remove(path)
	case errors.As(err, &he) && !he.Retryable():
		w.log.Error("report rejected", "job", e.JobID, "err", err)
		w.quarantine(path)
	default:
		w.log.Warn("report not delivered; kept in outbox", "job", e.JobID, "err", err)
	}
}

func (w *Worker) quarantine(path string) {
	dir := filepath.Join(w.outboxDir(), "rejected")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.Rename(path, filepath.Join(dir, filepath.Base(path)))
}

// promote publishes an attempt directory by renaming it. It is safe to call again
// after a crash between rename and outbox cleanup.
func promote(from, to string) error {
	if _, err := os.Stat(from); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Stat(to); err == nil {
			return nil // already promoted
		}
		return fmt.Errorf("attempt dir %s is missing", from)
	}
	if _, err := os.Stat(to); err == nil {
		return fmt.Errorf("final dir %s already exists", to)
	}
	return os.Rename(from, to)
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+strings.TrimSuffix(filepath.Base(path), ".json")+"-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
