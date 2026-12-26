package mcpgw

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/X1319RAY/agent-job-queue/internal/client"
)

type Gateway struct {
	configPath string
	cfg        Config
	db         *sql.DB
	clients    map[string]*participant
	healthy    atomic.Bool
	checkMu    sync.Mutex
	cancel     context.CancelFunc
	done       chan struct{}
}

type participant struct {
	Client
	upstream          *client.Client
	callsMu, createMu sync.Mutex
	calls, hour       bucket
}

func token(path string) (string, error) {
	if strings.HasPrefix(path, "~/") {
		home, e := os.UserHomeDir()
		if e != nil {
			return "", e
		}
		path = filepath.Join(home, path[2:])
	}
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4096 {
		return "", errors.New("invalid upstream token file")
	}
	b := make([]byte, info.Size())
	_, e = f.ReadAt(b, 0)
	v := strings.TrimSpace(string(b))
	if e != nil || v == "" || strings.ContainsAny(v, " \t\r\n") {
		return "", errors.New("invalid upstream token")
	}
	return v, nil
}

// sqliteURI builds a file: URI for path. The path is made absolute and
// percent-encoded so that '?', '#' and '%' in file names are not read as the
// query, fragment or an escape, and the service and CLI open the same file.
func sqliteURI(path string, q url.Values) (string, error) {
	abs, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // Windows drive letter: file:///C:/...
	}
	return "file://" + (&url.URL{Path: p}).EscapedPath() + "?" + q.Encode(), nil
}

// noteRedirects logs callbacks that are not a known provider form. It never
// rejects them: adding a provider is a configuration change.
func noteRedirects(cfg Config) {
	note := func(where string, list []string) {
		for i, v := range list {
			if !verifiedRedirect(v) {
				log.Printf("gateway: %s allowed_redirect_uris[%d] is not a verified provider form; confirm it matches the provider's console exactly", where, i)
			}
		}
	}
	note("global", cfg.Redirects)
	for _, a := range cfg.Clients {
		note("participant "+a.Name, a.Redirects)
	}
}

// Open verifies every participant before accepting calls. Close stops periodic checks.
func Open(ctx context.Context, path, dbPath string) (*Gateway, error) {
	return openGateway(ctx, path, dbPath, false)
}

// OpenLocal skips network checks and token access for offline administration.
func OpenLocal(ctx context.Context, path, dbPath string) (*Gateway, error) {
	return openGateway(ctx, path, dbPath, true)
}

func openGateway(ctx context.Context, path, dbPath string, local bool) (*Gateway, error) {
	cfg, e := Load(path)
	if e != nil {
		return nil, e
	}
	if !local {
		noteRedirects(cfg)
	}
	g := &Gateway{configPath: path, cfg: cfg, clients: map[string]*participant{}, done: make(chan struct{})}
	for _, a := range cfg.Clients {
		if a.Disabled {
			continue
		}
		if local {
			g.clients[a.Name] = &participant{Client: a}
			continue
		}
		v, e := token(a.TokenFile)
		if e != nil {
			return nil, e
		}
		up := client.New(cfg.AJQURL, v)
		up.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		g.clients[a.Name] = &participant{Client: a, upstream: up}
	}
	if !local {
		e = g.Check(ctx)
	}
	if e != nil {
		return nil, e
	}
	// CLI and server share this file. Reserve the writer before reading a grant
	// so a concurrent commit cannot invalidate a deferred transaction's snapshot.
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Set("_txlock", "immediate")
	dsn, e := sqliteURI(dbPath, q)
	if e != nil {
		return nil, e
	}
	g.db, e = sql.Open("sqlite", dsn)
	if e != nil {
		return nil, e
	}
	g.db.SetMaxOpenConns(1)
	if _, e = g.db.ExecContext(ctx, schema+oauthSchema); e != nil {
		g.db.Close()
		return nil, e
	}
	if local {
		return g, nil
	}
	ctx, g.cancel = context.WithCancel(ctx)
	go func() {
		defer close(g.done)
		tick := time.NewTicker(10 * time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				g.healthy.Store(false)
				return
			case <-tick.C:
				g.cleanupOAuth(time.Now())
				g.db.ExecContext(ctx, "DELETE FROM proposals WHERE job_id IS NULL AND reserved<=?", time.Now().Add(-24*time.Hour).UnixNano())
				g.Check(ctx)
			}
		}
	}()
	return g, nil
}

func (g *Gateway) Close() error {
	if g.cancel != nil {
		g.cancel()
		<-g.done
	}
	return g.db.Close()
}

func (g *Gateway) Check(ctx context.Context) error {
	g.checkMu.Lock()
	defer g.checkMu.Unlock()
	for _, a := range g.clients {
		if !a.verify(ctx) {
			g.healthy.Store(false)
			return errors.New("upstream restriction check failed")
		}
	}
	g.healthy.Store(true)
	return nil
}

func (a *participant) verify(ctx context.Context) bool {
	var who struct {
		Name        string
		Scopes      []string
		Pending     int `json:"max_pending"`
		Restriction struct {
			Profile string
			Version int
		}
	}
	status, e := a.upstream.Do(ctx, "GET", "/whoami", nil, &who)
	slices.Sort(who.Scopes)
	if e != nil || status != 200 || who.Name != "mcp-"+a.Name || !slices.Equal(who.Scopes, []string{"jobs:propose", "jobs:read"}) || who.Restriction.Profile != "mcp" || who.Restriction.Version != 1 || who.Pending != a.Limits.Pending {
		return false
	}
	for _, path := range []string{"/sessions", "/events", "/tokens"} {
		status, e = a.upstream.Do(ctx, "GET", path, nil, nil)
		var he *client.HTTPError
		if status != 403 || !errors.As(e, &he) {
			return false
		}
	}
	return true
}

type Result struct {
	Structured any                 `json:"structuredContent"`
	Content    []map[string]string `json:"content"`
	IsError    bool                `json:"isError"`
}

func result(data any, text string) Result {
	return Result{Structured: data, Content: []map[string]string{{"type": "text", "text": text}}}
}

const unavailable = "upstream_unavailable"

func failure(code string) Result {
	message := map[string]string{
		"validation":             "入力項目と値を確認してください。",
		"workspace_not_allowed":  "利用可能な作業場所を指定してください。",
		"agent_not_allowed":      "作業場所で利用できる担当を指定してください。",
		"permission_not_allowed": "許可された権限を指定してください。",
		"prompt_too_large":       "依頼文を短くしてください。",
		"conflict":               "異なる依頼には別の client_request_id を指定してください。",
		"not_found":              "ジョブが見つかりません。",
		"too_many_pending":       "承認待ちの上限に達しました。",
		"rate_limited":           "時間をおいて再試行してください。",
		unavailable:              "上流サービスを利用できません。",
		"internal":               "処理に失敗しました。",
	}[code]
	r := result(object{"error": code, "message": message}, message)
	r.IsError = true
	return r
}

// Call takes the authenticated participant name from the transport, never from arguments.
func (g *Gateway) Call(ctx context.Context, name, tool string, args []byte) Result {
	a := g.clients[name]
	scope := read
	if tool == "ajq_create_job" {
		scope = propose
	}
	if a == nil || !slices.Contains(a.Scopes, scope) {
		return failure("permission_not_allowed")
	}
	if !g.healthy.Load() {
		return failure(unavailable)
	}
	a.callsMu.Lock()
	ok := a.calls.take(time.Now(), a.Limits.Calls, time.Minute)
	a.callsMu.Unlock()
	if !ok {
		return limited(time.Minute, a.Limits.Calls)
	}
	if len(args) > 64<<10 {
		return failure("validation")
	}
	switch tool {
	case "ajq_create_job":
		j, code := g.cfg.proposal(a.Client, args)
		if code != "" {
			return failure(code)
		}
		return g.create(ctx, a, j)
	case "ajq_list_workspaces":
		if !decode(args, &struct{}{}) {
			return failure("validation")
		}
		var items []map[string]any
		for _, k := range a.Workspaces {
			w := g.cfg.Workspaces[k]
			cap := "read_only"
			if w.MaxPermission == "workspace_write" && a.MaxPermission == w.MaxPermission {
				cap = w.MaxPermission
			}
			items = append(items, map[string]any{"name": k, "description": w.Description, "agents": w.Agents, "default_agent": w.DefaultAgent, "max_permission": cap})
		}
		return result(map[string]any{"workspaces": items}, "作業場所の一覧です。")
	case "ajq_get_job":
		var in struct {
			ID string `json:"job_id"`
		}
		if !decode(args, &in) || uuid.Validate(in.ID) != nil {
			return failure("validation")
		}
		return g.get(ctx, a, in.ID, false)
	case "ajq_list_jobs":
		var in struct {
			State string
			Limit *int
		}
		if !decode(args, &in) || in.Limit != nil && (*in.Limit < 1 || *in.Limit > 20) {
			return failure("validation")
		}
		limit := 10
		if in.Limit != nil {
			limit = *in.Limit
		}
		var out struct{ Jobs []job }
		status, e := a.upstream.Do(ctx, "GET", "/jobs?limit="+strconv.Itoa(limit)+"&state="+url.QueryEscape(in.State), nil, &out)
		if e != nil || status != 200 || out.Jobs == nil {
			return failure(unavailable)
		}
		jobs := make([]any, 0, len(out.Jobs))
		for _, j := range out.Jobs {
			v, err := g.view(ctx, a, j)
			if err != nil {
				return failure(unavailable)
			}
			jobs = append(jobs, v)
		}
		return result(map[string]any{"jobs": jobs}, "ジョブの一覧です。")
	}
	return failure("validation")
}

type job struct {
	ID, State, Agent, Permission string
	Review                       string     `json:"review_status"`
	Created                      time.Time  `json:"created_at"`
	Started                      *time.Time `json:"started_at"`
	Finished                     *time.Time `json:"finished_at"`
	Approved                     *time.Time `json:"approved_at"`
	Basis                        string     `json:"approval_basis"`
	Code                         string     `json:"error_class"`
}

func (g *Gateway) get(ctx context.Context, a *participant, id string, replay bool) Result {
	var j job
	status, e := a.upstream.Do(ctx, "GET", "/jobs/"+url.PathEscape(id), nil, &j)
	if status == 404 {
		return failure("not_found")
	}
	if e != nil || status != 200 || j.ID != id {
		return failure(unavailable)
	}
	return g.response(ctx, a, j, replay)
}

func (g *Gateway) response(ctx context.Context, a *participant, j job, create bool) Result {
	v, e := g.view(ctx, a, j)
	if e != nil {
		return failure(unavailable)
	}
	text := "ジョブの状態は " + j.State + " です。"
	if create {
		pending := j.State == "awaiting_approval"
		if pending {
			text = "承認待ちです。承認されるまで実行されません。ajq_get_job で状態を確認してください。"
		}
		v["approval_required"] = pending
		v["message"] = text
	}
	return result(v, text)
}

func (g *Gateway) view(ctx context.Context, a *participant, j job) (map[string]any, error) {
	if uuid.Validate(j.ID) != nil || !agentRE.MatchString(j.Agent) || j.Permission == "" || !permission(j.Permission) ||
		!slices.Contains([]string{"awaiting_approval", "queued", "running", "succeeded", "dead", "cancelled"}, j.State) ||
		!slices.Contains([]string{"", "pending", "changes_requested", "approved", "escalated"}, j.Review) {
		return nil, errors.New("invalid job")
	}
	v := map[string]any{"job_id": j.ID, "state": j.State, "review_status": j.Review, "agent": j.Agent, "permission": j.Permission, "created_at": j.Created, "started_at": j.Started, "finished_at": j.Finished, "published": false}
	var workspace string
	err := g.db.QueryRowContext(ctx, "SELECT workspace FROM proposals WHERE client=? AND job_id=?", a.Name, j.ID).Scan(&workspace)
	if err == nil {
		v["workspace"] = workspace
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	if j.Approved != nil && (j.Basis == "manual" || j.Basis == "auto") {
		v["approval"] = map[string]any{"at": j.Approved, "basis_kind": j.Basis}
	}
	switch j.Code {
	case "":
	case "timeout", "cancelled", "rejected", "rate_limited", "session_not_found", "session_busy", "lease_expired", "failed":
		v["error"] = map[string]string{"code": j.Code}
	default:
		v["error"] = map[string]string{"code": "failed"}
	}
	return v, g.publication(ctx, a.Name, j.ID, v)
}

func (g *Gateway) Address() string { return g.cfg.Listen }
