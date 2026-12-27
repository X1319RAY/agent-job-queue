package api

import (
	"net/http"
	"strconv"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// listEscalations: GET /escalations?state=open|resolved&forwarded=true|false&after=ID&limit=N.
// Only the orchestrator and the owner may read escalations.
func (s *server) listEscalations(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !p.Escalations() {
		writeErr(w, http.StatusForbidden, "forbidden", "escalations are for the orchestrator and the owner")
		return
	}
	q := r.URL.Query()
	f := store.EscalationFilter{State: q.Get("state")}
	if f.State != "" && f.State != store.EscalationOpen && f.State != store.EscalationResolved {
		writeErr(w, http.StatusBadRequest, "validation", "state must be open or resolved")
		return
	}
	if v := q.Get("forwarded"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil || v != strconv.FormatBool(b) {
			writeErr(w, http.StatusBadRequest, "validation", "forwarded must be true or false")
			return
		}
		f.Forwarded = &b
	}
	if v := q.Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "validation", "after must be a non-negative integer")
			return
		}
		f.After = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			writeErr(w, http.StatusBadRequest, "validation", "limit must be 1 to 1000")
			return
		}
		f.Limit = n
	}
	es, err := s.st.ListEscalations(r.Context(), f)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"escalations": es})
}

type resolveRequest struct {
	Outcome string `json:"outcome,omitempty"`
	Action  string `json:"action"`
	Note    string `json:"note,omitempty"`
}

// resolveEscalation: POST /escalations/{id}/resolve {"action":"close"|"forward","note":"..."}.
func (s *server) resolveEscalation(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !p.Escalations() {
		writeErr(w, http.StatusForbidden, "forbidden", "escalations are for the orchestrator and the owner")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "unknown escalation")
		return
	}
	var req resolveRequest
	if !decode(w, r, &req) {
		return
	}
	e, err := s.st.ResolveFor(r.Context(), id, p, req.Action, req.Note, req.Outcome)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	s.log.Info("escalation resolved", "id", e.ID, "job", e.JobID, "action", e.Action, "by", p.Name)
	writeJSON(w, http.StatusOK, e)
}
