package api

import (
	"net/http"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func visibility(p auth.Principal) store.ListFilter {
	if p.MCP {
		return store.ListFilter{Owner: p.Name}
	}
	return store.ListFilter{HideMCP: p.Name == "muse"}
}

func (s *server) visibleJob(r *http.Request, p auth.Principal, id string) (store.Job, error) {
	f := visibility(p)
	f.ID = id
	jobs, err := s.st.List(r.Context(), f)
	if err != nil {
		return store.Job{}, err
	}
	if len(jobs) == 0 {
		return store.Job{}, store.ErrNotFound
	}
	return jobs[0], nil
}

func (s *server) writeJob(w http.ResponseWriter, r *http.Request, p auth.Principal, status int, j store.Job) {
	if !p.MCP {
		writeJSON(w, status, j)
		return
	}
	v, err := s.restrictedJob(r, j)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, status, v)
}

func (s *server) restrictedJob(r *http.Request, j store.Job) (map[string]any, error) {
	v := map[string]any{
		"id": j.ID, "title": j.Title, "state": j.State, "review_status": j.ReviewStatus,
		"kind": j.Kind, "agent": j.Agent, "permission": j.Permission, "tier": j.Tier,
		"root_id": j.RootID, "parent_id": j.ParentID,
		"created_at": j.CreatedAt, "started_at": j.StartedAt, "finished_at": j.FinishedAt,
	}
	switch j.ErrorClass {
	case "":
	case "timeout", "cancelled", "rejected", store.ErrClassRateLimited, store.ErrClassSessionNotFound, store.ErrClassSessionBusy, store.ErrClassLeaseExpired:
		v["error_class"] = j.ErrorClass
	default:
		v["error_class"] = "failed"
	}
	at, basis, err := s.st.ApprovalSummary(r.Context(), j.ID)
	if err != nil {
		return nil, err
	}
	if at != nil {
		v["approved_at"] = at
		v["approval_basis"] = basis
	}
	return v, nil
}
