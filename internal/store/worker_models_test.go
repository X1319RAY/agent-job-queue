package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func isValidation(err error) bool { return errors.Is(err, ErrValidation) }

func TestWorkerTierResolution(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ worker, tier, model, want string }{
		{"dw", "", "", "w-sonnet"},     // worker setting wins
		{"dw", "light", "", "haiku"},   // worker lacks light: global default
		{"dw", "deep", "", ""},         // neither: CLI default
		{"dw", "", "custom", "custom"}, // explicit model wins
		{"other", "", "", "sonnet"},    // worker without settings: global
	} {
		s, _, _ := newTestStore(t)
		nj := produceJob("m")
		nj.Tier, nj.Model = tc.tier, tc.model
		mustCreate(t, s, nj)
		if err := s.SetModels(ctx, Models{"claude": {"standard": "sonnet", "light": "haiku"}}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetWorkerTiers(ctx, "dw", Models{"claude": {"standard": "w-sonnet"}}); err != nil {
			t.Fatal(err)
		}
		j := mustClaim(t, s, tc.worker, "claude")
		if j.ResolvedModel != tc.want {
			t.Fatalf("%+v: got %q", tc, j.ResolvedModel)
		}
	}
}

func TestWorkerTiersRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newTestStore(t)
	if err := s.SetWorkerTiers(ctx, "dw", Models{"agy": {"deep": "gemini-x"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkerTiers(ctx, "lap", Models{"codex": {"light": "gpt-a"}}); err != nil {
		t.Fatal(err)
	}
	all, err := s.AllWorkerTiers(ctx)
	if err != nil || all["dw"]["agy"]["deep"] != "gemini-x" || all["lap"]["codex"]["light"] != "gpt-a" {
		t.Fatalf("%v %v", all, err)
	}
	if err := s.SetWorkerTiers(ctx, "dw", Models{}); err != nil { // clear: fall back to global
		t.Fatal(err)
	}
	m, err := s.WorkerTiers(ctx, "dw")
	if err != nil || len(m) != 0 {
		t.Fatalf("%v %v", m, err)
	}
	if m, _ := s.WorkerTiers(ctx, "lap"); m["codex"]["light"] != "gpt-a" {
		t.Fatalf("other worker changed: %v", m)
	}
	for _, bad := range []Models{{"gpt": {"light": "x"}}, {"claude": {"huge": "x"}}, {"claude": {"light": "bad name"}}, nil} {
		if err := s.SetWorkerTiers(ctx, "dw", bad); !isValidation(err) {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if err := s.SetWorkerTiers(ctx, "", Models{}); !isValidation(err) {
		t.Fatalf("empty worker: %v", err)
	}
}

func TestWorkerModelLists(t *testing.T) {
	ctx := context.Background()
	s, clk, _ := newTestStore(t)
	fetched := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	report := map[string]AgentModels{
		"codex":  {Source: "cache", FetchedAt: &fetched, Models: []ModelInfo{{ID: "gpt-6.3-astra", DisplayName: "GPT-6.3 Astra"}}},
		"claude": {Source: "static", Models: []ModelInfo{{ID: "sonnet"}}},
	}
	if err := s.SetWorkerModels(ctx, "dw", report); err != nil {
		t.Fatal(err)
	}
	got, err := s.WorkerModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := got["dw"]["codex"]
	if c.Source != "cache" || c.FetchedAt == nil || !c.FetchedAt.Equal(fetched) || len(c.Models) != 1 ||
		c.Models[0].DisplayName != "GPT-6.3 Astra" || !c.ReportedAt.Equal(clk.Now()) {
		t.Fatalf("%+v", c)
	}
	// A later report is the complete list: agents it leaves out are dropped.
	if err := s.SetWorkerModels(ctx, "dw", map[string]AgentModels{"agy": {Source: "builtin", Error: "agy models: exit 1"}}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.WorkerModels(ctx)
	if len(got["dw"]) != 1 || got["dw"]["agy"].Error != "agy models: exit 1" || got["dw"]["agy"].Models == nil {
		t.Fatalf("%+v", got["dw"])
	}
	for _, bad := range []map[string]AgentModels{
		{"gpt": {Source: "static"}},
		{"claude": {Source: "magic"}},
		{"claude": {Source: "static", Models: []ModelInfo{{ID: "bad id"}}}},
		{"claude": {Source: "static", Models: []ModelInfo{{ID: "ok", DisplayName: "a\nb"}}}},
	} {
		if err := s.SetWorkerModels(ctx, "dw", bad); !isValidation(err) {
			t.Fatalf("%v: %v", bad, err)
		}
	}
}

func TestAgentsIncludeWorkerReports(t *testing.T) {
	ctx := context.Background()
	s, clk, _ := newTestStore(t)

	job := produceJob("limited")
	job.Agent = "codex"
	j := mustCreate(t, s, job)
	c := mustClaim(t, s, "dw", "codex")
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "dw", Attempt: c.Attempt}, FailInput{
		ErrorClass: ErrClassRateLimited, ErrorMessage: "rate limit", RetryAfter: 30 * time.Minute,
	}); err != nil {
		t.Fatal(err)
	}
	pausedAt := clk.Now()
	if err := s.SetWorkerModels(ctx, "dw", map[string]AgentModels{
		"claude": {Source: "static"}, "codex": {Source: "static"}, "agy": {Source: "builtin"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkerModels(ctx, "dw", map[string]AgentModels{"claude": {Source: "static"}}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	if err := s.SetWorkerModels(ctx, "lap", map[string]AgentModels{
		"claude": {Source: "static"}, "codex": {Source: "static"},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.Agents(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("agents = %+v, err = %v", got, err)
	}
	if a := got[0]; a.Agent != "claude" || a.PausedUntil != nil || a.Reason != "" ||
		a.ConsecutiveLimits != 0 || !a.UpdatedAt.Equal(clk.Now()) {
		t.Errorf("available agent = %+v", a)
	}
	if a := got[1]; a.Agent != "codex" || a.PausedUntil == nil ||
		!a.PausedUntil.Equal(pausedAt.Add(30*time.Minute)) || a.Reason != "rate limit" ||
		a.ConsecutiveLimits != 1 || !a.UpdatedAt.Equal(pausedAt) {
		t.Errorf("paused agent = %+v", a)
	}
}
