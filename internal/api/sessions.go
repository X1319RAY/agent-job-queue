package api

import (
	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
	"net/http"
	"path"
)

func (s *server) sessionRoutes(m *http.ServeMux) {
	for _, path := range []string{"GET /sessions", "GET /sessions/{id}", "GET /sessions/{id}/events"} {
		m.HandleFunc(path, s.authed(s.readSessions, auth.ScopeRead))
	}
	for _, path := range []string{"POST /sessions", "PUT /sessions/{id}", "POST /sessions/{id}/rotate", "POST /sessions/{id}/unblock", "POST /sessions/{id}/close"} {
		m.HandleFunc(path, s.authed(s.writeSession, auth.ScopeCreate, auth.ScopePropose))
	}
}
func (s *server) readSessions(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	id := r.PathValue("id")
	online := map[string]bool{}
	for _, v := range s.seen.view(s.tokens.Workers()) {
		online[v.Name] = v.Online
	}
	switch r.Pattern {
	case "GET /sessions":
		q := r.URL.Query()
		ls, e := s.st.Lanes(r.Context(), q.Get("project"), q.Get("state"))
		if e != nil {
			s.storeErr(w, e)
			return
		}
		for i := range ls {
			ls[i].Online = online[ls[i].Worker]
		}
		writeJSON(w, 200, map[string]any{"sessions": ls})
	case "GET /sessions/{id}/events":
		events, e := s.st.LaneEvents(r.Context(), id)
		if e != nil {
			s.storeErr(w, e)
			return
		}
		writeJSON(w, 200, map[string]any{"events": events})
	default:
		l, e := s.st.Lane(r.Context(), id)
		if e != nil {
			s.storeErr(w, e)
			return
		}
		l.Online = online[l.Worker]
		writeJSON(w, 200, l)
	}
}
func (s *server) writeSession(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id := r.PathValue("id")
	if id == "" {
		var n store.NewLane
		if !decode(w, r, &n) {
			return
		}
		l, created, e := s.st.CreateLane(r.Context(), n, p.Name)
		if e != nil {
			s.storeErr(w, e)
			return
		}
		code := 200
		if created {
			code = 201
		}
		writeLane(w, code, p, l)
		return
	}
	op := "update"
	if r.Method == "POST" {
		op = path.Base(r.Pattern)
	}
	var in store.LaneChange
	if (op != "close" || r.ContentLength != 0) && !decode(w, r, &in) {
		return
	}
	l, e := s.st.ChangeLane(r.Context(), id, op, p.Name, in)
	if e != nil {
		s.storeErr(w, e)
		return
	}
	writeLane(w, 200, p, l)
}

// Submission rights alone do not grant access to prior job results.
func writeLane(w http.ResponseWriter, code int, p auth.Principal, l store.Lane) {
	if !p.Has(auth.ScopeRead) {
		writeJSON(w, code, map[string]string{"id": l.ID, "state": l.State})
		return
	}
	writeJSON(w, code, l)
}
