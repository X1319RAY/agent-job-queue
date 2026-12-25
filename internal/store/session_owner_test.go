package store

import (
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

func creator(name string) auth.Principal {
	return auth.Principal{Name: name, Scopes: map[string]bool{auth.ScopeCreate: true}}
}

func createAs(t *testing.T, s *Store, p auth.Principal, nj NewJob) Job {
	t.Helper()
	j, _, err := s.CreateFor(t.Context(), nj, p, false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return j
}

func ownerOf(t *testing.T, s *Store, session string) string {
	t.Helper()
	var owner string
	if err := s.db.QueryRow("SELECT owner FROM session_owners WHERE agent_session_id=?", session).Scan(&owner); err != nil {
		t.Fatalf("owner of %s: %v", session, err)
	}
	return owner
}

func resumeJob(key, session string) NewJob {
	n := produceJob(key)
	n.AutoReview = new(false)
	n.Mode, n.AgentSessionID = ModeResume, session
	return n
}

// Continuing a CLI session someone else started waits for approval; the
// starter and the queue owner continue it directly. A new session ID the CLI
// reports on resume keeps the original starter as its owner.
func TestResumeForeignSessionAwaitsApproval(t *testing.T) {
	s, _, _ := newTestStore(t)
	muse, other := creator("muse"), creator("other")
	n := produceJob("start")
	n.AutoReview = new(false)
	createAs(t, s, muse, n)
	completeNext(t, s, "w", nil, "{}", "S")
	if got := ownerOf(t, s, "S"); got != "muse" {
		t.Fatalf("owner = %q", got)
	}
	limited := auth.Principal{Name: "lim", Scopes: map[string]bool{auth.ScopeCreate: true, auth.ScopeApprove: true}, ApproveLimits: &auth.ApproveLimits{}}
	for _, tc := range []struct {
		p    auth.Principal
		key  string
		want string
	}{
		{other, "other", StateAwaitingApproval},
		{limited, "limited", StateAwaitingApproval},
		{muse, "own", StateQueued},
		{reedOwner, "reed", StateQueued},
	} {
		if j := createAs(t, s, tc.p, resumeJob(tc.key, "S")); j.State != tc.want {
			t.Errorf("%s: state = %s, want %s", tc.key, j.State, tc.want)
		}
	}
	if j := createAs(t, s, muse, resumeJob("unknown", "never-seen")); j.State != StateAwaitingApproval {
		t.Errorf("unknown session: state = %s", j.State)
	}
	// Muse's own resume is the only queued job besides reed's; it reports a
	// new session ID, which stays Muse's.
	j := mustClaim(t, s, "w")
	if _, err := s.Complete(t.Context(), j.ID, Lease{"w", j.Attempt}, CompleteInput{Result: []byte("{}"), AgentSessionID: "S2-" + j.IdempotencyKey}); err != nil {
		t.Fatal(err)
	}
	if got := ownerOf(t, s, "S2-"+j.IdempotencyKey); got != "muse" {
		t.Fatalf("new ID owner = %q", got)
	}
}

// A review job's session belongs to the submitter of the job under review,
// so the submitter can continue it without approval.
func TestReviewSessionBelongsToRootSubmitter(t *testing.T) {
	s, _, _ := newTestStore(t)
	muse := creator("muse")
	createAs(t, s, muse, produceJob("root"))
	completeNext(t, s, "w", []string{"claude"}, `{"text":"v1"}`, "prod")
	review := completeNext(t, s, "w", []string{"codex"}, reviewResult("approve"), "rev")
	if review.Kind != KindReview {
		t.Fatalf("kind = %s", review.Kind)
	}
	if got := ownerOf(t, s, "rev"); got != "muse" {
		t.Fatalf("review session owner = %q", got)
	}
	n := resumeJob("again", "rev")
	n.Agent = "codex"
	if j := createAs(t, s, muse, n); j.State != StateQueued {
		t.Fatalf("state = %s", j.State)
	}
}

// Submitting to someone else's lane by session:{project,role} would continue
// their CLI session, so it waits for approval like a foreign resume.
func TestForeignLaneJobAwaitsApproval(t *testing.T) {
	s, _, _ := newTestStore(t)
	muse, other := creator("muse"), creator("other")
	if j := createAs(t, s, muse, laneJob("a")); j.State != StateQueued {
		t.Fatalf("own lane: %s", j.State)
	}
	if j := createAs(t, s, other, laneJob("b")); j.State != StateAwaitingApproval {
		t.Fatalf("foreign lane: %s", j.State)
	}
	if j := createAs(t, s, reedOwner, laneJob("c")); j.State != StateQueued {
		t.Fatalf("owner on foreign lane: %s", j.State)
	}
	j := laneClaim(t, s, true)
	finishTestJob(t, s, j, "lane-sess", "{}")
	if got := ownerOf(t, s, "lane-sess"); got != "muse" {
		t.Fatalf("lane session owner = %q", got)
	}
	// Resuming the lane's session by ID routes into the lane and gets the
	// same check.
	if j := createAs(t, s, other, resumeJob("d", "lane-sess")); j.State != StateAwaitingApproval || j.LaneID == "" {
		t.Fatalf("foreign lane resume: %s %q", j.State, j.LaneID)
	}
}
