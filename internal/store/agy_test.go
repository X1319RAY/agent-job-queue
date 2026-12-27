package store

import (
	"strings"
	"testing"
	"time"
)

func TestAgyLane(t *testing.T) {
	s, _, _ := newTestStore(t)
	if err := s.SetModels(t.Context(), Models{"agy": {"light": "helium"}}); err != nil {
		t.Fatal(err)
	}
	n := laneJob("agy")
	n.Agent = "agy"
	if mustCreate(t, s, n).LaneID == "" {
		t.Fatal("missing lane")
	}
}

func TestAgyMigrationWithLane(t *testing.T) {
	s, clk, _ := newTestStore(t)
	j := mustCreate(t, s, laneJob("before"))
	if _, err := s.Cancel(t.Context(), j.ID, j.CreatedBy); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP INDEX jobs_project_state;
 DROP TABLE project_state;
 ALTER TABLE jobs DROP COLUMN project;
 DROP TABLE escalations;
 PRAGMA user_version=6`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(t.Context(), j.ID)
	if err != nil || got.LaneID != j.LaneID || got.Project != "demo" {
		t.Fatal(got, err)
	}
	check := func(want int) {
		clk.Advance(3 * time.Minute)
		if err := s.CheckIdle(t.Context(), 3*time.Minute, 5); err != nil {
			t.Fatal(err)
		}
		es, err := s.ListEscalations(t.Context(), EscalationFilter{})
		if err != nil || len(es) != want || want == 1 && !strings.Contains(string(es[0].Detail), `"cancelled":1`) {
			t.Fatal(es, err)
		}
	}
	check(0)
	next := mustCreate(t, s, laneJob("after"))
	if _, err := s.Cancel(t.Context(), next.ID, next.CreatedBy); err != nil {
		t.Fatal(err)
	}
	check(1)
	var enabled int
	if err := s.db.QueryRow("PRAGMA foreign_keys").Scan(&enabled); err != nil || enabled != 1 {
		t.Fatal(enabled, err)
	}
}

func TestAgyReviewRouting(t *testing.T) {
	for _, tc := range []struct{ producer, override, want string }{
		{"claude", "agy", "agy"},
		{"agy", "", "claude"},
	} {
		s, _, _ := newTestStore(t)
		n := produceJob("review")
		n.Agent, n.ReviewAgent = tc.producer, tc.override
		root := mustCreate(t, s, n)
		completeNext(t, s, "win", []string{tc.producer}, `{"text":"done"}`, "conv")
		review := mustClaim(t, s, "win", tc.want)
		if review.RootID != root.ID || review.Kind != KindReview || review.Permission != PermReadOnly || len(review.OutputSchema) == 0 {
			t.Fatal(review)
		}
	}
}
