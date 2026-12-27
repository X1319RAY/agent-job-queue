package api

import (
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func TestProjectIdleResolve(t *testing.T) {
	now := time.Now()
	st, err := store.Open(t.TempDir()+"/jobs.db", store.Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := server{st: st, log: slog.New(slog.DiscardHandler)}
	p := auth.Principal{Name: "orch", Orchestrator: true}
	ctx := t.Context()
	n := store.NewJob{IdempotencyKey: "first", Project: "demo", Kind: "produce", Agent: "claude", Mode: "new", Permission: "workspace_write", Workdir: "/work/x", Prompt: "test"}
	j, _, err := st.CreateFor(ctx, n, p, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Cancel(ctx, j.ID, p.Name); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Minute)
	if err := st.CheckIdle(ctx, 3*time.Minute, 5); err != nil {
		t.Fatal(err)
	}
	es, err := st.ListEscalations(ctx, store.EscalationFilter{})
	if err != nil || len(es) != 1 {
		t.Fatal(es, err)
	}
	resolve := func(body string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("id", strconv.FormatInt(es[0].ID, 10))
		w := httptest.NewRecorder()
		s.resolveEscalation(w, r, p)
		if w.Code != want {
			t.Fatalf("resolve %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	resolve(`{"action":"close"}`, 400)
	resolve(`{"action":"close","outcome":"next"}`, 409)
	resolve(`{"action":"forward","outcome":"done"}`, 400)
	resolve(`{"action":"forward"}`, 200)
	resolve(`{"action":"close","outcome":"done"}`, 200)
}
