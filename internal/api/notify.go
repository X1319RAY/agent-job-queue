package api

import (
	"context"
	"net/http"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/notify"
)

// notifyRoutes: the owner (tokens:write) reads and changes the webhook
// setting. The URL is never returned or logged (ADR-0018).
func (s *server) notifyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /notify", s.authed(s.getNotify, auth.ScopeTokensWrite))
	mux.HandleFunc("PUT /notify", s.authed(s.putNotify, auth.ScopeTokensWrite))
	mux.HandleFunc("POST /notify/test", s.authed(s.testNotify, auth.ScopeTokensWrite))
}

func (s *server) noNotify(w http.ResponseWriter) bool {
	if s.notify == nil {
		writeErr(w, http.StatusNotFound, "not_found", "notifications are not enabled on this server")
		return true
	}
	return false
}

func (s *server) getNotify(w http.ResponseWriter, _ *http.Request, _ auth.Principal) {
	if s.noNotify(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.notify.View())
}

func (s *server) putNotify(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.noNotify(w) {
		return
	}
	var c notify.Config
	if !decode(w, r, &c) {
		return
	}
	wasOff := s.notify.Get().URL == ""
	if err := s.notify.Set(c); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	// Turning notifications on does not replay what is already pending.
	if wasOff && c.URL != "" {
		if err := s.st.MarkAllNoticesSent(r.Context()); err != nil {
			s.storeErr(w, err)
			return
		}
	}
	s.log.Info("notification setting changed", "kind", c.Kind, "configured", c.URL != "", "by", p.Name)
	writeJSON(w, http.StatusOK, s.notify.View())
}

func (s *server) testNotify(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	if s.noNotify(w) {
		return
	}
	c := s.notify.Get()
	if c.URL == "" {
		writeErr(w, http.StatusConflict, "invalid_state", "notifications are off")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := notify.Send(ctx, &http.Client{Timeout: 10 * time.Second}, c, "[ajq] テスト通知です。"); err != nil {
		writeErr(w, http.StatusBadGateway, "webhook_failed", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
