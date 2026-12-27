// Package api exposes the job store over HTTP (net/http only).
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/notify"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

const maxBody = 8 << 20 // 8 MiB

type server struct {
	notify *notify.Settings // nil: the /notify routes answer 404
	st     *store.Store
	tokens *auth.TokenStore
	log    *slog.Logger
	seen   *presence
}

// New returns the HTTP handler. logger may be nil.
func New(st *store.Store, tokens *auth.TokenStore, logger *slog.Logger) http.Handler {
	return NewWithNotify(st, tokens, logger, nil)
}

// NewWithNotify is New with the webhook setting the owner can change (nil: off).
func NewWithNotify(st *store.Store, tokens *auth.TokenStore, logger *slog.Logger, n *notify.Settings) http.Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &server{st: st, tokens: tokens, log: logger, seen: newPresence(), notify: n}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET /ui/", uiHandler())
	mux.Handle("GET /{$}", http.RedirectHandler("/ui/", http.StatusFound))
	mux.HandleFunc("POST /jobs", s.authed(s.createJob, auth.ScopeCreate, auth.ScopePropose))
	mux.HandleFunc("GET /events", s.authed(s.listEvents, auth.ScopeRead))
	mux.HandleFunc("GET /jobs", s.authed(s.listJobs, auth.ScopeRead))
	mux.HandleFunc("GET /jobs/{id}", s.authed(s.getJob, auth.ScopeRead))
	mux.HandleFunc("GET /jobs/{id}/events", s.authed(s.getEvents, auth.ScopeRead))
	mux.HandleFunc("POST /jobs/claim", s.authed(s.claim, auth.ScopeWorker))
	mux.HandleFunc("POST /jobs/{id}/heartbeat", s.authed(s.heartbeat, auth.ScopeWorker))
	mux.HandleFunc("POST /jobs/{id}/complete", s.authed(s.complete, auth.ScopeWorker))
	mux.HandleFunc("POST /jobs/{id}/fail", s.authed(s.fail, auth.ScopeWorker))
	mux.HandleFunc("POST /jobs/{id}/approve", s.authed(s.approve, auth.ScopeApprove))
	mux.HandleFunc("POST /jobs/{id}/cancel", s.authed(s.cancel, auth.ScopeCancel))
	mux.HandleFunc("GET /agents", s.authed(s.agents, auth.ScopeRead))
	mux.HandleFunc("GET /whoami", s.authed(s.whoami, auth.ScopeRead))
	mux.HandleFunc("GET /workers", s.authed(s.workers, auth.ScopeRead))
	mux.HandleFunc("GET /tokens", s.authed(s.listTokens, auth.ScopeRead))
	mux.HandleFunc("POST /tokens", s.authed(s.issueToken, auth.ScopeTokensWrite))
	mux.HandleFunc("PUT /tokens/{name}/display-name", s.authed(s.editDisplayName, auth.ScopeTokensWrite))
	mux.HandleFunc("GET /models", s.authed(s.models, auth.ScopeRead))
	mux.HandleFunc("PUT /models", s.authed(s.models, auth.ScopeModelsWrite))
	mux.HandleFunc("PUT /workers/self/models", s.authed(s.reportModels, auth.ScopeWorker))
	mux.HandleFunc("PUT /workers/{name}/tiers", s.authed(s.workerTiers, auth.ScopeModelsWrite))
	mux.HandleFunc("GET /escalations", s.authed(s.listEscalations, auth.ScopeRead))
	mux.HandleFunc("POST /escalations/{id}/resolve", s.authed(s.resolveEscalation, auth.ScopeRead))
	mux.HandleFunc("GET /killswitch", s.authed(s.getKillSwitch, auth.ScopeRead))
	mux.HandleFunc("POST /killswitch", s.authed(s.setKillSwitch, auth.ScopeRead))
	s.notifyRoutes(mux)
	s.sessionRoutes(mux)
	return mux
}

type handler func(w http.ResponseWriter, r *http.Request, p auth.Principal)

// authed requires a valid bearer token holding at least one of scopes.
func (s *server) authed(h handler, scopes ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		p, valid := s.tokens.Authenticate(strings.TrimSpace(tok))
		if !ok || !valid {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
		if p.MCP {
			switch r.Pattern {
			case "GET /jobs", "GET /jobs/{id}", "GET /whoami", "POST /jobs":
			default:
				writeErr(w, 403, "forbidden", "restricted profile")
				return
			}
		}
		for _, sc := range scopes {
			if p.Has(sc) {
				r.Body = http.MaxBytesReader(w, r.Body, maxBody)
				h(w, r, p)
				return
			}
		}
		writeErr(w, http.StatusForbidden, "forbidden", "token lacks the required scope")
	}
}

func (s *server) models(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	if r.Method == http.MethodPut {
		var m store.Models
		if !decode(w, r, &m) {
			return
		}
		if err := s.st.SetModels(r.Context(), m); err != nil {
			s.storeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, m)
		return
	}
	m, err := s.st.Models(r.Context())
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

type modelsReport struct {
	Agents map[string]store.AgentModels `json:"agents"`
}

// reportModels stores the model lists a worker found at startup, under the
// authenticated worker's own name. They are candidates for the GUI only.
func (s *server) reportModels(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req modelsReport
	if !decode(w, r, &req) {
		return
	}
	if err := s.st.SetWorkerModels(r.Context(), p.Name, req.Agents); err != nil {
		s.storeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// workerTiers replaces one worker's own tier table ({} returns it to the
// global table). Models outside the worker's reported list are accepted.
func (s *server) workerTiers(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	name := r.PathValue("name")
	if !s.tokens.IsWorker(name) {
		writeErr(w, http.StatusNotFound, "not_found", "unknown worker")
		return
	}
	var m store.Models
	if !decode(w, r, &m) {
		return
	}
	if err := s.st.SetWorkerTiers(r.Context(), name, m); err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

type createRequest struct {
	Tier *string `json:"tier"`
	store.NewJob
	RequireApproval bool `json:"require_approval,omitempty"`
}

func (s *server) createJob(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req createRequest
	if p.MCP {
		// Shadow prohibited fields to reject even explicit null or empty values.
		body := struct {
			*createRequest
			Project      json.RawMessage `json:"project"`
			Session      json.RawMessage `json:"session"`
			AgentSession json.RawMessage `json:"agent_session_id"`
			Model        json.RawMessage `json:"model"`
			Review       json.RawMessage `json:"review_agent"`
			Schema       json.RawMessage `json:"output_schema"`
		}{createRequest: &req}
		if !decode(w, r, &body) {
			return
		}
		if body.Project != nil || body.Session != nil || body.AgentSession != nil || body.Model != nil || body.Review != nil || body.Schema != nil {
			writeErr(w, 400, "validation", "unsupported proposal field")
			return
		}
	} else if !decode(w, r, &req) {
		return
	}
	if req.Tier != nil {
		if *req.Tier == "" {
			writeErr(w, http.StatusBadRequest, "validation", "tier cannot be empty")
			return
		}
		req.NewJob.Tier = *req.Tier
	}
	// A propose-only principal (e.g. Muse) can never enqueue directly.
	requireApproval := req.RequireApproval || !p.Has(auth.ScopeCreate)
	j, created, err := s.st.CreateFor(r.Context(), req.NewJob, p, requireApproval)
	// Routing errors can include registered workers and their display names.
	if p.MCP && errors.Is(err, store.ErrValidation) {
		writeErr(w, 400, "validation", "invalid proposal")
		return
	}
	if err != nil {
		s.storeErr(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	s.writeJob(w, r, p, code, j)
}

func (s *server) listJobs(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	f := visibility(p)
	f.CreatedBy = q.Get("created_by")
	f.LaneID = q.Get("lane_id")
	f.Project = q.Get("project")
	f.State = q.Get("state")
	f.RootID = q.Get("root_id")
	f.Limit = limit
	f.IncludeReviews = q.Get("include_reviews") == "true"
	jobs, err := s.st.List(r.Context(), f)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	if p.MCP {
		out := make([]any, 0, len(jobs))
		for _, j := range jobs {
			v, err := s.restrictedJob(r, j)
			if err != nil {
				s.storeErr(w, err)
				return
			}
			out = append(out, v)
		}
		writeJSON(w, 200, map[string]any{"jobs": out})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (s *server) getJob(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	j, err := s.visibleJob(r, p, r.PathValue("id"))
	if err != nil {
		s.storeErr(w, err)
		return
	}
	if p.MCP {
		s.writeJob(w, r, p, http.StatusOK, j)
		return
	}
	usage, err := s.st.BudgetUsage(r.Context(), j.ID)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	type budgetUsageResponse struct {
		store.BudgetUsage
		RuntimeMS int64 `json:"runtime_ms"`
	}
	writeJSON(w, http.StatusOK, struct {
		store.Job
		BudgetUsage budgetUsageResponse `json:"budget_usage"`
	}{
		Job:         j,
		BudgetUsage: budgetUsageResponse{BudgetUsage: usage, RuntimeMS: usage.Runtime.Milliseconds()},
	})
}

func (s *server) getEvents(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id := r.PathValue("id")
	if _, err := s.visibleJob(r, p, id); err != nil {
		s.storeErr(w, err)
		return
	}
	evs, err := s.st.Events(r.Context(), id)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (s *server) listEvents(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	q := r.URL.Query()
	var after int64
	var limit int
	var types []string
	if value := q.Get("after"); value != "" {
		var err error
		after, err = strconv.ParseInt(value, 10, 64)
		if err != nil || after < 0 {
			writeErr(w, http.StatusBadRequest, "validation", "after must be a non-negative event id")
			return
		}
	}
	if value := q.Get("limit"); value != "" {
		var err error
		limit, err = strconv.Atoi(value)
		if err != nil || limit <= 0 {
			writeErr(w, http.StatusBadRequest, "validation", "limit must be a positive integer")
			return
		}
	}
	if value := q.Get("type"); value != "" {
		types = strings.Split(value, ",")
	}
	evs, err := s.st.ListVisibleEvents(r.Context(), after, types, limit, p.Name == "muse")
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

type claimRequest struct {
	Features []string `json:"features,omitempty"`
	Agents   []string `json:"agents"`
	// Workdirs, when given, limits the claim to jobs whose workdir lies inside
	// one of these roots (the worker's allowed_workdirs).
	Workdirs []string `json:"workdirs,omitempty"`
	// Permissions, when given, limits the claim to jobs with one of these
	// permissions (a worker whose write slots are full sends ["read_only"]).
	Permissions []string `json:"permissions,omitempty"`
	// AllowedWorkdirs is the worker's allowed_workdirs as configured, shown
	// to people in GET /workers. It does not affect the claim.
	AllowedWorkdirs []string `json:"allowed_workdirs,omitempty"`
}

func (s *server) claim(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req claimRequest
	if !decode(w, r, &req) {
		return
	}
	reported := req.AllowedWorkdirs
	if reported == nil {
		reported = req.Workdirs // workers from before allowed_workdirs was sent
	}
	s.seen.polled(p.Name, req.Agents, reported)
	// The lease owner is the authenticated principal, so one worker cannot
	// report on another worker's lease.
	j, err := s.st.ClaimFor(r.Context(), p.Name, store.ClaimFilter{Agents: req.Agents, Roots: req.Workdirs,
		Permissions: req.Permissions, Features: req.Features})
	if err != nil {
		s.storeErr(w, err)
		return
	}
	if j == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.log.Info("claimed", "job", j.ID, "kind", j.Kind, "agent", j.Agent, "attempt", j.Attempt, "worker", p.Name)
	writeJSON(w, http.StatusOK, j)
}

type heartbeatRequest struct {
	Attempt        int    `json:"attempt"`
	Started        bool   `json:"started,omitempty"`
	AgentSessionID string `json:"agent_session_id,omitempty"`
}

func (s *server) heartbeat(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req heartbeatRequest
	if !decode(w, r, &req) {
		return
	}
	s.seen.alive(p.Name)
	j, err := s.st.Heartbeat(r.Context(), r.PathValue("id"), store.Lease{Owner: p.Name, Attempt: req.Attempt},
		store.HeartbeatInput{Started: req.Started, AgentSessionID: req.AgentSessionID})
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

type completeRequest struct {
	Attempt        int             `json:"attempt"`
	Result         json.RawMessage `json:"result"`
	AgentSessionID string          `json:"agent_session_id,omitempty"`
}

func (s *server) complete(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req completeRequest
	if !decode(w, r, &req) {
		return
	}
	j, err := s.st.Complete(r.Context(), r.PathValue("id"), store.Lease{Owner: p.Name, Attempt: req.Attempt},
		store.CompleteInput{Result: req.Result, AgentSessionID: req.AgentSessionID})
	if err != nil {
		s.storeErr(w, err)
		return
	}
	s.log.Info("completed", "job", j.ID, "attempt", req.Attempt, "worker", p.Name)
	writeJSON(w, http.StatusOK, j)
}

type failRequest struct {
	Attempt           int             `json:"attempt"`
	ErrorClass        string          `json:"error_class"`
	ErrorMessage      string          `json:"error_message,omitempty"`
	RetryAfterSeconds int             `json:"retry_after_seconds,omitempty"`
	Result            json.RawMessage `json:"result,omitempty"`
	AgentSessionID    string          `json:"agent_session_id,omitempty"`
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req failRequest
	if !decode(w, r, &req) {
		return
	}
	j, err := s.st.Fail(r.Context(), r.PathValue("id"), store.Lease{Owner: p.Name, Attempt: req.Attempt},
		store.FailInput{ErrorClass: req.ErrorClass, ErrorMessage: req.ErrorMessage,
			RetryAfter: time.Duration(req.RetryAfterSeconds) * time.Second, Result: req.Result,
			AgentSessionID: req.AgentSessionID})
	if err != nil {
		s.storeErr(w, err)
		return
	}
	s.log.Info("failed", "job", j.ID, "attempt", req.Attempt, "class", req.ErrorClass, "state", j.State, "worker", p.Name)
	writeJSON(w, http.StatusOK, j)
}

func (s *server) approve(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	detail := &store.Approval{Basis: "manual"}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&detail); err != io.EOF && (err != nil || detail == nil || dec.Decode(new(any)) != io.EOF) {
		writeErr(w, 400, "bad_request", "invalid approval body")
		return
	}
	j, err := s.st.Approve(r.Context(), r.PathValue("id"), p, *detail)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *server) cancel(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	j, err := s.st.Cancel(r.Context(), r.PathValue("id"), p.Name)
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

// whoami tells the browser UI which actions to offer. The server still checks
// the scope of every request, so this only hides buttons that would fail.
// colors are the badge colours set in the tokens file.
func (s *server) whoami(w http.ResponseWriter, _ *http.Request, p auth.Principal) {
	scopes := make([]string, 0, len(p.Scopes))
	for sc, ok := range p.Scopes {
		if ok {
			scopes = append(scopes, sc)
		}
	}
	sort.Strings(scopes)
	if p.MCP {
		writeJSON(w, 200, map[string]any{"name": p.Name, "scopes": scopes, "max_pending": p.MaxPending, "restriction": map[string]any{"profile": "mcp", "version": 1}})
		return
	}
	out := map[string]any{"name": p.Name, "scopes": scopes, "colors": s.tokens.Colors()}
	if p.Orchestrator {
		out["role"] = auth.RoleOrchestrator
	}
	writeJSON(w, http.StatusOK, out)
}

// workers lists the workers a job can be aimed at (target_worker), with the
// names people know the machines by, whether each is connected, and the
// agents it last asked for.
func (s *server) workers(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	views := s.seen.view(s.tokens.Workers())
	lists, err := s.st.WorkerModels(r.Context())
	if err != nil {
		s.storeErr(w, err)
		return
	}
	tiers, err := s.st.AllWorkerTiers(r.Context())
	if err != nil {
		s.storeErr(w, err)
		return
	}
	for i := range views {
		views[i].Models = lists[views[i].Name]
		views[i].Tiers = tiers[views[i].Name]
		if views[i].Tiers == nil {
			views[i].Tiers = store.Models{}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workers": views})
}

// listTokens shows who holds which token and what it may do, for the browser
// UI. Only names, scopes and colours are sent: never a token value or hash.
func (s *server) listTokens(w http.ResponseWriter, _ *http.Request, _ auth.Principal) {
	writeJSON(w, http.StatusOK, map[string]any{"tokens": s.tokens.Tokens()})
}

// issueToken creates a token for the owner to hand to a new client. The
// value is in this response only (never cached or logged); the tokens file
// gets its hash, and the server accepts it at once.
func (s *server) issueToken(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req auth.IssueRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		writeErr(w, 400, "bad_request", "invalid token request")
		return
	}
	tok, info, err := s.tokens.Issue(req)
	switch {
	case errors.Is(err, auth.ErrInvalidToken):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	case errors.Is(err, auth.ErrTokenExists):
		writeErr(w, http.StatusConflict, "exists", err.Error())
		return
	case err != nil:
		s.log.Error("issue token", "name", req.Name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "could not save the tokens file")
		return
	}
	s.log.Info("token issued", "name", info.Name, "scopes", strings.Join(info.Scopes, ","), "by", p.Name)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "info": info})
}

func (s *server) editDisplayName(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var req struct {
		DisplayName *string `json:"display_name"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.DisplayName == nil {
		writeErr(w, http.StatusBadRequest, "validation", "display_name is required")
		return
	}
	name := r.PathValue("name")
	err := s.tokens.SetDisplayName(name, *req.DisplayName)
	switch {
	case errors.Is(err, auth.ErrInvalidToken):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, auth.ErrTokenNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case err != nil:
		s.log.Error("edit token display name", "name", name)
		writeErr(w, http.StatusInternalServerError, "internal", "could not save the tokens file")
	default:
		s.log.Info("token display name updated", "name", name, "by", p.Name)
		writeJSON(w, http.StatusOK, map[string]string{"name": name})
	}
}

func (s *server) agents(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	a, err := s.st.Agents(r.Context())
	if err != nil {
		s.storeErr(w, err)
		return
	}
	// Existing pause reasons have no job provenance and may contain MCP output.
	if visibility(p).HideMCP {
		for i := range a {
			a[i].Reason = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": a})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func (s *server) storeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrLaneMismatch):
		writeErr(w, 400, "lane_mismatch", err.Error())
	case errors.Is(err, store.ErrLaneConflict):
		writeErr(w, 409, "lane_conflict", err.Error())
	case errors.Is(err, store.ErrLaneClosed):
		writeErr(w, 409, "lane_closed", err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, store.ErrForbidden):
		writeErr(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, store.ErrValidation):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, store.ErrLeaseMismatch):
		writeErr(w, http.StatusConflict, "lease_mismatch", err.Error())
	case errors.Is(err, store.ErrConflict):
		writeErr(w, 409, "conflict", err.Error())
	case errors.Is(err, store.ErrPending):
		writeErr(w, 429, "max_pending", err.Error())
	case errors.Is(err, store.ErrInvalidState):
		writeErr(w, http.StatusConflict, "invalid_state", err.Error())
	default:
		s.log.Error("internal error", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, kind, msg string) {
	writeJSON(w, code, map[string]string{"error": kind, "message": msg})
}
