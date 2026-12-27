package api

import (
	"net/http"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

// getKillSwitch: GET /killswitch.
func (s *server) getKillSwitch(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	k, err := s.st.KillSwitch(r.Context())
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, k)
}

type killSwitchRequest struct {
	Engaged *bool `json:"engaged"`
}

// setKillSwitch: POST /killswitch {"engaged": true|false}. The orchestrator
// and the owner may engage it (stopping is always safe); only the owner
// releases it. The owner is the token with tokens:write.
func (s *server) setKillSwitch(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req killSwitchRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Engaged == nil {
		writeErr(w, http.StatusBadRequest, "validation", "engaged must be true or false")
		return
	}
	owner := p.Has(auth.ScopeTokensWrite)
	if *req.Engaged && !p.Orchestrator && !owner || !*req.Engaged && !owner {
		writeErr(w, http.StatusForbidden, "forbidden", "the orchestrator and the owner engage the kill switch; only the owner releases it")
		return
	}
	k, err := s.st.SetKillSwitch(r.Context(), *req.Engaged, p.Name)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	s.log.Warn("kill switch changed", "engaged", k.Engaged, "by", p.Name)
	writeJSON(w, http.StatusOK, k)
}
