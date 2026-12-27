package store

import (
	"context"
	"testing"
)

func TestKillSwitchEscalatesAndNotifiesOwner(t *testing.T) {
	for _, scenario := range []string{"idle", "standalone"} {
		t.Run(scenario, func(t *testing.T) {
			s, _ := newBudgetStore(t, Budget{})
			ctx := context.Background()
			if scenario == "standalone" {
				mustCreate(t, s, produceJob("run"))
				mustClaim(t, s, "w")
			}

			var previousID int64
			for cycle := range 2 {
				for range 2 { // Retrying engagement should produce only one notice.
					if _, err := s.SetKillSwitch(ctx, true, "muse"); err != nil {
						t.Fatal(err)
					}
				}
				es, err := s.ListEscalations(ctx, EscalationFilter{After: previousID})
				if err != nil || len(es) != 1 {
					t.Fatalf("escalations = %+v, %v; want one new escalation", es, err)
				}
				e := es[0]
				if e.JobID != "" || e.Reason != "kill_switch" || e.State != EscalationOpen ||
					string(e.Detail) != `{"changed_by":"muse"}` {
					t.Fatalf("unexpected escalation: %+v (detail %s)", e, e.Detail)
				}
				if cycle == 1 {
					if _, err := s.ResolveEscalation(ctx, e.ID, "owner", EscalationClose, ""); err != nil {
						t.Fatal(err)
					}
				}
				previousID = e.ID

				ns, err := s.PendingNotices(ctx, false)
				if err != nil || len(ns) != 1 || ns[0].Reason != "kill_switch" || ns[0].JobID != "" {
					t.Fatalf("pending notices with orchestrator = %+v, %v; want one kill switch notice", ns, err)
				}
				if err := s.MarkNoticesSent(ctx, ns[0].Ref); err != nil {
					t.Fatal(err)
				}
				if cycle == 0 {
					if _, err := s.ResolveEscalation(ctx, e.ID, "muse", EscalationForward, ""); err != nil {
						t.Fatal(err)
					}
				}
				if ns, err := s.PendingNotices(ctx, false); err != nil || len(ns) != 0 {
					t.Fatalf("pending notices after delivery = %+v, %v; want none", ns, err)
				}
				if _, err := s.SetKillSwitch(ctx, false, "owner"); err != nil {
					t.Fatal(err)
				}
			}
			if es, err := s.ListEscalations(ctx, EscalationFilter{After: previousID}); err != nil || len(es) != 0 {
				t.Fatalf("escalations after release = %+v, %v; want none", es, err)
			}
		})
	}
}
