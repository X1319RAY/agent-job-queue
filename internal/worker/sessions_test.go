package worker

import (
	"context"
	"fmt"
	"github.com/X1319RAY/agent-job-queue/internal/store"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSessionCLI(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			e := setup(t)
			t.Setenv("FAKE_"+strings.ToUpper(agent), "ok")
			var jobs []store.Job
			for i := range 3 {
				jobs = append(jobs, e.create(t, func(n *store.NewJob) {
					n.IdempotencyKey = fmt.Sprint(i)
					n.Agent = agent
					n.TargetWorker = "win"
					n.Session = &store.SessionSpec{Project: "test"}
				}))
			}
			var id string
			for i, j := range jobs {
				e.runOnce(t)
				got := e.get(t, j.ID)
				if got.State != "succeeded" || got.AgentSessionID == "" {
					t.Fatal(got)
				}
				if i == 0 {
					id = got.AgentSessionID
					if got.Mode != "new" {
						t.Fatal(got)
					}
				} else if got.Mode != "resume" || got.AgentSessionID != id || !slices.Contains(e.lastArgs(t), id) {
					t.Fatal(got)
				}
			}
		})
	}
}
func TestSessionPrompt(t *testing.T) {
	j := store.Job{LaneID: "lane", SessionPreamble: "charter", Prompt: "task"}
	if p := buildPrompt(j, ""); !strings.Contains(p, "charter\n\ntask") || !strings.Contains(p, "AJQ-SESSION-ROTATE") {
		t.Fatal(p)
	}
	line := `AJQ-SESSION-ROTATE: {"reason":"other","detail":"change"}`
	for _, v := range []string{line + "\nmore", "AJQ-SESSION-ROTATE: {", strings.Replace(line, "other", "bad", 1)} {
		if _, s := splitSignal(v); s != nil {
			t.Fatal(v)
		}
	}
	if text, s := splitSignal("done\n" + line); text != "done" || s == nil || !s.Rotate {
		t.Fatal(text, s)
	}
	j.OutputSchema = []byte("{}")
	if strings.Contains(buildPrompt(j, ""), "AJQ-SESSION-ROTATE") {
		t.Fatal("schema")
	}
}

func TestLaneEndToEndRotation(t *testing.T) {
	for _, scenario := range []string{"signal", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			e := setup(t)
			create := func(key string) store.Job {
				return e.create(t, func(n *store.NewJob) {
					n.IdempotencyKey = key
					n.TargetWorker = "win"
					n.Session = &store.SessionSpec{Project: "project"}
				})
			}
			a := create("a")
			b := create("b")
			t.Setenv("FAKE_CLAUDE", "ok")
			e.runOnce(t)
			t.Setenv("FAKE_CLAUDE", scenario)
			e.runOnce(t)
			if scenario == "signal" {
				if got := e.get(t, b.ID); got.State != "succeeded" || !strings.Contains(string(got.Result), `"session_signal"`) || !strings.Contains(string(got.Result), `"text":"done"`) {
					t.Fatal(got)
				}
				b = create("c")
				t.Setenv("FAKE_CLAUDE", "handoff")
			}
			e.runOnce(t)
			t.Setenv("FAKE_CLAUDE", "ok")
			e.runOnce(t)
			got := e.get(t, b.ID)
			if got.Mode != "new" || got.State != "succeeded" || got.GenerationID == e.get(t, a.ID).GenerationID {
				t.Fatal(got)
			}
			want := "degraded"
			if scenario == "signal" {
				want = "purpose from old session"
			}
			if !strings.Contains(flagValue(e.lastArgs(t), "-p"), want) {
				t.Fatal(got.SessionPreamble)
			}
		})
	}
}

func TestLaneConcurrentWorker(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "sleep")
	pid := filepath.Join(t.TempDir(), "leaf.pid")
	t.Setenv("FAKE_PID_FILE", pid)
	create := func(key string) store.Job {
		return e.create(t, func(n *store.NewJob) {
			n.IdempotencyKey = key
			n.TargetWorker = "win"
			n.Session = &store.SessionSpec{Project: "serial"}
		})
	}
	a, b := create("a"), create("b")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := e.w.RunOnce(ctx); done <- err }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(pid); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake CLI did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ran, err := e.w.RunOnce(ctx); ran || err != nil {
		t.Fatal(ran, err)
	}
	if e.get(t, a.ID).State != store.StateRunning || e.get(t, b.ID).State != store.StateQueued {
		t.Fatal("unexpected lane order")
	}
}
