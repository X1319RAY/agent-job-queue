package mcpgw

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (g *Gateway) issuer() string   { return strings.TrimSuffix(g.cfg.PublicURL, "/") }
func (g *Gateway) resource() string { return g.issuer() + "/mcp" }

// resourceMatches reports whether an RFC 8707 resource names this server.
// Clients differ on the trailing slash (the MCP spec prefers none), so both
// forms are accepted; grants are always stored under resource().
func (g *Gateway) resourceMatches(v string) bool {
	return v == g.resource() || v == g.resource()+"/"
}

type pool struct {
	rate   bucket
	active int
}

// Admission is split so that anonymous traffic cannot starve participants:
// requests that have not proven a participant share the anonymous pool, and
// /mcp requests with a valid access token use their own pools per participant.
type oauth struct {
	g            *Gateway
	mcp          http.Handler
	mu           sync.Mutex
	anonymous    pool
	routes       map[string]int
	sources      map[string]*pool // only with trust_forwarded_for
	authed       pool
	participants map[string]*pool
	codeMu       sync.Mutex
	failures     map[string]int // registration and stored code hash -> wrong codes
}

type identityKey struct{}
type identity struct {
	bearer, name, subject string
	scopes                []string
}

func (g *Gateway) OAuthHandler() http.Handler {
	h := &oauth{g: g, sources: map[string]*pool{}, routes: map[string]int{}, participants: map[string]*pool{}, failures: map[string]int{}}
	// Reuse the identity checked at admission instead of authenticating twice.
	h.mcp = g.Handler(func(ctx context.Context, bearer string) (string, string, []string) {
		if v, ok := ctx.Value(identityKey{}).(identity); ok && v.bearer == bearer {
			return v.name, v.subject, v.scopes
		}
		return g.authenticate(ctx, bearer)
	})
	return http.TimeoutHandler(h, 15*time.Second, "timeout")
}

// bearerToken returns the single well-formed bearer credential, if any.
func bearerToken(r *http.Request) (string, bool) {
	scheme, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	ok := len(r.Header.Values("Authorization")) == 1 && strings.EqualFold(scheme, "Bearer") && bearer != "" && !strings.ContainsAny(bearer, " \t,")
	return bearer, ok
}

// enter admits a request or returns a nil release function.
func (h *oauth) enter(r *http.Request) (*http.Request, func()) {
	if r.URL.Path == "/mcp" {
		if bearer, ok := bearerToken(r); ok {
			if name, subject, scopes := h.g.authenticate(r.Context(), bearer); name != "" && subject != "" {
				release := h.admitParticipant(name)
				return r.WithContext(context.WithValue(r.Context(), identityKey{}, identity{bearer, name, subject, scopes})), release
			}
		}
	}
	return r, h.admitAnonymous(r)
}

// Participants are fixed by configuration, so this map stays small.
// calls_per_minute still applies to tool calls inside the handler.
func (h *oauth) admitParticipant(name string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.participants[name]
	if p == nil {
		p = &pool{}
		h.participants[name] = p
	}
	if h.authed.active >= 64 || p.active >= 8 || !p.rate.take(time.Now(), 120, time.Minute) {
		return nil
	}
	h.authed.active++
	p.active++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.authed.active--
		p.active--
	}
}

// sourceKey returns the client address to count, or "" when sources cannot be
// told apart. ok is false for a malformed forwarded address.
func (h *oauth) sourceKey(r *http.Request) (key string, ok bool) {
	if !h.g.cfg.TrustForwardedFor {
		// UNVERIFIED: whether Tailscale Funnel overwrites X-Forwarded-For
		// (docs/open-questions.md). The gateway listens on loopback only, so
		// without a trusted proxy every request comes from the proxy itself and
		// per-source limits would collapse into one limit shared by everyone.
		return "", true
	}
	v := r.Header.Values("X-Forwarded-For")
	if len(v) != 1 {
		return "", false
	}
	ip, e := netip.ParseAddr(v[0])
	if e != nil || ip.Zone() != "" {
		return "", false
	}
	ip = ip.Unmap()
	if ip.Is6() {
		// One subscriber usually holds a whole /64.
		p, _ := ip.Prefix(64)
		return p.String(), true
	}
	return ip.String(), true
}

func (h *oauth) admitAnonymous(r *http.Request) func() {
	key, ok := h.sourceKey(r)
	if !ok {
		return nil
	}
	route := r.URL.Path
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.anonymous.active >= 64 || h.routes[route] >= 32 {
		return nil
	}
	var s *pool
	if key != "" {
		s = h.sources[key]
		if s == nil {
			if len(h.sources) >= 4096 {
				for k, v := range h.sources {
					if v.active == 0 && now.Sub(v.rate.last) > 16*time.Minute {
						delete(h.sources, k)
					}
				}
				if len(h.sources) >= 4096 {
					return nil
				}
			}
			s = &pool{}
			h.sources[key] = s
		}
		// Check the source first so one source cannot drain the shared bucket.
		if s.active >= 8 || !s.rate.take(now, 90, time.Minute) {
			return nil
		}
	}
	if !h.anonymous.rate.take(now, 1200, time.Minute) {
		return nil
	}
	h.anonymous.active++
	h.routes[route]++
	if s != nil {
		s.active++
	}
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.anonymous.active--
		h.routes[route]--
		if h.routes[route] == 0 {
			delete(h.routes, route)
		}
		if s != nil {
			s.active--
		}
	}
}

func reply(w http.ResponseWriter, status int, data object) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

// logWriter records the status and a fixed error code for the access log.
// Only constants are ever stored in code, never request values.
type logWriter struct {
	http.ResponseWriter
	status int
	code   string
}

func (l *logWriter) WriteHeader(s int) {
	if l.status == 0 {
		l.status = s
	}
	l.ResponseWriter.WriteHeader(s)
}

func (l *logWriter) Write(b []byte) (int, error) {
	if l.status == 0 {
		l.status = 200
	}
	return l.ResponseWriter.Write(b)
}

// deny records a fixed error code for the access log.
func deny(w http.ResponseWriter, code string) {
	if l, ok := w.(*logWriter); ok {
		l.code = code
	}
}

var loggedRoutes = []string{"/oauth/authorize", "/oauth/token", "/oauth/register", "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"}

func (h *oauth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/mcp" {
		h.serve(w, r) // the endpoint logs its own route
		return
	}
	// Unknown paths and methods are logged as "other" so callers cannot write into the log.
	route, method := "other", "other"
	if slices.Contains(loggedRoutes, r.URL.Path) {
		route = r.URL.Path
	}
	if r.Method == "GET" || r.Method == "POST" {
		method = r.Method
	}
	l := &logWriter{ResponseWriter: w}
	h.serve(l, r)
	if l.status == 0 {
		l.status = 200
	}
	msg := "route=" + route + " method=" + method + " status=" + strconv.Itoa(l.status)
	if l.code != "" {
		msg += " error=" + l.code
	}
	log.Print(msg)
}

func (h *oauth) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	r, leave := h.enter(r)
	if leave == nil {
		deny(w, "rate_limited")
		w.WriteHeader(429)
		return
	}
	defer leave()
	if len(r.URL.RequestURI()) > 8192 {
		deny(w, "uri_too_long")
		w.WriteHeader(414)
		return
	}
	if r.URL.Path == "/mcp" {
		h.mcp.ServeHTTP(w, r)
		return
	}
	g := h.g
	base := g.issuer()
	dcr := slices.Contains(g.cfg.Registration, "dcr")
	scopes := []string{read, propose}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	switch r.Method + " " + r.URL.Path {
	case "GET /.well-known/oauth-protected-resource", "GET /.well-known/oauth-protected-resource/mcp":
		reply(w, 200, object{"resource": g.resource(), "authorization_servers": []string{base}, "scopes_supported": scopes})
	case "GET /.well-known/oauth-authorization-server":
		methods := []string{}
		if slices.Contains(g.cfg.Registration, "preregistered") {
			methods = append(methods, "client_secret_basic", "client_secret_post")
		}
		data := object{"issuer": base, "authorization_endpoint": base + "/oauth/authorize", "token_endpoint": base + "/oauth/token", "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"}, "code_challenge_methods_supported": []string{"S256"}, "scopes_supported": scopes,
			// RFC 9207: every authorization response carries iss. Errors are
			// shown on the consent page and never redirected.
			"authorization_response_iss_parameter_supported": true}
		if dcr {
			data["registration_endpoint"] = base + "/oauth/register"
			methods = append(methods, "none")
		}
		data["token_endpoint_auth_methods_supported"] = methods
		reply(w, 200, data)
	case "POST /oauth/register":
		if !dcr {
			deny(w, "dcr_disabled")
			w.WriteHeader(404)
			return
		}
		var req struct {
			URIs      []string `json:"redirect_uris"`
			Method    string   `json:"token_endpoint_auth_method"`
			Name      string   `json:"client_name"`
			Grants    []string `json:"grant_types"`
			Responses []string `json:"response_types"`
			Scope     string   `json:"scope"`
		}
		b, e := io.ReadAll(r.Body)
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if e != nil || mt != "application/json" || !decode(b, &req) || len(req.URIs) != 1 || !subset(req.Grants, []string{"authorization_code", "refresh_token"}) || !subset(req.Responses, []string{"code"}) {
			// The requested scope is not checked here: it is decided at
			// authorization. A requested token_endpoint_auth_method is not
			// checked either: DCR clients are always public and the response
			// says "none" (RFC 7591 §3.2.1 lets the server replace values).
			deny(w, "invalid_client_metadata")
			reply(w, 400, object{"error": "invalid_client_metadata"})
			return
		}
		id, _, e := g.register(req.URIs[0], false)
		if e != nil {
			deny(w, "invalid_redirect_uri")
			reply(w, 400, object{"error": "invalid_redirect_uri"})
			return
		}
		reply(w, 201, object{"client_id": id, "redirect_uris": req.URIs, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
	case "GET /oauth/authorize", "POST /oauth/authorize", "POST /oauth/token":
		q, e := url.ParseQuery(r.URL.RawQuery)
		if e != nil || !unique(q) {
			deny(w, "invalid_query")
			w.WriteHeader(400)
			return
		}
		if r.Method == "POST" {
			mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if mt != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !unique(r.PostForm) {
				deny(w, "invalid_request")
				reply(w, 400, object{"error": "invalid_request"})
				return
			}
		}
		if r.URL.Path == "/oauth/token" {
			if len(q) > 0 {
				deny(w, "invalid_request")
				w.WriteHeader(400)
				return
			}
			data, code := g.exchange(r)
			if data == nil {
				deny(w, code)
				reply(w, 400, object{"error": "invalid_grant"})
				return
			}
			reply(w, 200, data)
			return
		}
		h.authorize(w, r, q)
	default:
		w.WriteHeader(404)
	}
}

func unique(q url.Values) bool {
	for _, v := range q {
		if len(v) != 1 {
			return false
		}
	}
	return true
}

// narrow returns the allowed scopes that were requested, in allowed's order.
func narrow(requested string, allowed []string) string {
	fields := strings.Fields(requested)
	var out []string
	for _, s := range allowed {
		if slices.Contains(fields, s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// redirectTo appends parameters to a callback, keeping any query it already
// has (RFC 6749 §3.1.2).
func redirectTo(uri string, v url.Values) string {
	if strings.Contains(uri, "?") {
		return uri + "&" + v.Encode()
	}
	return uri + "?" + v.Encode()
}

func subset(requested, allowed []string) bool {
	for _, s := range requested {
		if !slices.Contains(allowed, s) {
			return false
		}
	}
	return true
}

var consent = template.Must(template.New("consent").Parse(`<!doctype html><html lang="ja"><meta charset="utf-8"><title>ajq 接続の確認</title>
<h1>{{.Name}} の接続を許可</h1>
<p>クライアント ID {{.ID}}</p><p>転送先 {{.URI}}</p><p>権限 {{.Scope}}</p>
<form method="post"><input type="hidden" name="csrf" value="{{.CSRF}}">
<label>接続コード <input name="connection_code" type="password" autocomplete="off" required></label>
<button>許可する</button></form></html>`))
var challengeRE = regexp.MustCompile("^[A-Za-z0-9_-]{43}$")
var verifierRE = regexp.MustCompile("^[A-Za-z0-9._~-]{43,128}$")

func (h *oauth) authorize(w http.ResponseWriter, r *http.Request, q url.Values) {
	g := h.g
	id := q.Get("client_id")
	c, ok := g.registration(r.Context(), g.db, id)
	scope := q.Get("scope")
	// RFC 8707 resource is optional: some clients (Claude.ai included) may not
	// send it. When sent it must name this server; grants are always bound to it.
	reject := ""
	switch {
	case !ok:
		reject = "unknown_client"
	case q.Get("redirect_uri") != c.uri:
		reject = "redirect_uri_mismatch"
	case q.Has("resource") && !g.resourceMatches(q.Get("resource")):
		reject = "invalid_resource"
	case q.Get("response_type") != "code":
		reject = "unsupported_response_type"
	case q.Get("code_challenge_method") != "S256" || !challengeRE.MatchString(q.Get("code_challenge")):
		reject = "invalid_pkce"
	case q.Has("connection_code"):
		reject = "invalid_request"
	}
	if reject != "" {
		deny(w, reject)
		http.Error(w, "Invalid authorization request", 400)
		return
	}
	// Clients differ in what they ask for (nothing, scopes_supported, or extra
	// scopes such as openid or offline_access). Grant the requested scopes the
	// participant holds and drop the rest (RFC 6749 §3.3); the consent page and
	// token response show the result. Nothing grantable is an error.
	if a := g.clients[c.owner]; a != nil {
		if !q.Has("scope") {
			scope = strings.Join(a.Scopes, " ")
		} else if len(scope) <= 1024 {
			scope = narrow(scope, a.Scopes)
		}
	}
	if len(scope) > 256 || len(strings.Fields(scope)) == 0 || !g.enabled(c.owner, scope) || len(g.clients[c.owner].DisplayName) > 1024 {
		deny(w, "invalid_scope")
		http.Error(w, "Invalid scope", 400)
		return
	}
	now := time.Now()
	const cookie = "__Host-ajq"
	binding := q.Encode() + "|" + c.owner + "|" + scope
	if r.Method == "GET" {
		nonce := opaque()
		http.SetCookie(w, &http.Cookie{Name: cookie, Value: nonce, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: 600})
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		consent.Execute(w, object{"Name": g.clients[c.owner].DisplayName, "ID": id, "URI": c.uri, "Scope": scope, "CSRF": digest(nonce + binding)})
		return
	}
	ck, e := r.Cookie(cookie)
	if e != nil || !challengeRE.MatchString(ck.Value) || subtle.ConstantTimeCompare([]byte(digest(ck.Value+binding)), []byte(r.PostForm.Get("csrf"))) != 1 {
		deny(w, "csrf")
		w.WriteHeader(403)
		return
	}
	tx, e := g.db.BeginTx(r.Context(), nil)
	if e != nil {
		deny(w, "db")
		w.WriteHeader(503)
		return
	}
	defer tx.Rollback()
	res, e := tx.Exec("UPDATE oauth_clients SET connect=NULL WHERE id=? AND owner=? AND connect=? AND connect_until>?", id, c.owner, digest(r.PostForm.Get("connection_code")), now.Unix())
	if e != nil {
		w.WriteHeader(503)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		tx.Rollback() // the database allows one connection
		h.wrongCode(r.Context(), id)
		deny(w, "invalid_connection_code")
		http.Error(w, "Invalid connection code", 400)
		return
	}
	code := opaque()
	res, e = tx.Exec(`INSERT INTO grants(family,client,owner,resource,scope,challenge,code,expires)
 SELECT ?,?,?,?,?,?,?,? WHERE (SELECT count(*) FROM grants)<4096`, opaque(), id, c.owner, g.resource(), scope, q.Get("code_challenge"), digest(code), now.Unix()+60)
	if e != nil {
		w.WriteHeader(503)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 || tx.Commit() != nil {
		w.WriteHeader(503)
		return
	}
	h.codeMu.Lock()
	delete(h.failures, id+"|"+digest(r.PostForm.Get("connection_code")))
	h.codeMu.Unlock()
	out := url.Values{"code": {code}, "iss": {g.issuer()}}
	if q.Has("state") {
		out.Set("state", q.Get("state"))
	}
	w.Header().Set("Location", redirectTo(c.uri, out))
	w.WriteHeader(303)
}

// wrongCode counts failures per registration and issued code, never per
// source, so one client cannot lock out others behind the same proxy. Five
// failures burn the code; issuing a new one starts a fresh count.
func (h *oauth) wrongCode(ctx context.Context, id string) {
	h.codeMu.Lock()
	defer h.codeMu.Unlock()
	var stored string
	if h.g.db.QueryRowContext(ctx, "SELECT connect FROM oauth_clients WHERE id=? AND connect IS NOT NULL", id).Scan(&stored) != nil {
		return
	}
	key := id + "|" + stored
	h.failures[key]++
	if h.failures[key] < 5 {
		return
	}
	delete(h.failures, key)
	h.g.db.ExecContext(ctx, "UPDATE oauth_clients SET connect=NULL WHERE id=? AND connect=?", id, stored)
}

// Each family has one current refresh token. Retain spent hashes until the
// family's absolute expiry so replay of any ancestor revokes the current pair.
// On failure it returns nil and a fixed error code for the access log.
func (g *Gateway) exchange(r *http.Request) (object, string) {
	f := r.PostForm
	id := f.Get("client_id")
	user, password, basic := r.BasicAuth()
	if basic {
		if id != "" && id != user {
			return nil, "client_id_mismatch"
		}
		id = user
	}
	// client_secret_post: the secret may arrive in the form instead of the
	// Authorization header, but never both.
	post := f.Has("client_secret")
	if post {
		if basic || len(r.Header.Values("Authorization")) != 0 {
			return nil, "multiple_client_auth"
		}
		password = f.Get("client_secret")
	}
	// RFC 8707 resource is optional; when sent it must name this server.
	if f.Has("resource") && !g.resourceMatches(f.Get("resource")) {
		return nil, "invalid_resource"
	}
	tx, e := g.db.BeginTx(r.Context(), nil)
	if e != nil {
		return nil, "db"
	}
	defer tx.Rollback()
	c, ok := g.registration(r.Context(), tx, id)
	if !ok {
		return nil, "unknown_client"
	}
	if c.secret != "" {
		if !basic && !post || len(r.Header.Values("Authorization")) > 1 || subtle.ConstantTimeCompare([]byte(c.secret), []byte(digest(password))) != 1 {
			return nil, "client_auth_failed"
		}
	} else if post || len(r.Header.Values("Authorization")) != 0 {
		return nil, "client_auth_unexpected"
	}
	var family, scope string
	now := time.Now().Unix()
	var expires int64
	switch f.Get("grant_type") {
	case "authorization_code":
		v := f.Get("code_verifier")
		if f.Get("redirect_uri") != c.uri {
			return nil, "redirect_uri_mismatch"
		}
		if !verifierRE.MatchString(v) {
			return nil, "invalid_pkce"
		}
		e = tx.QueryRow(`SELECT family,scope FROM grants WHERE client=? AND owner=? AND code=? AND challenge=? AND resource=? AND expires>?`, id, c.owner, digest(f.Get("code")), digest(v), g.resource(), now).Scan(&family, &scope)
		if e != nil {
			return nil, "invalid_code_or_verifier"
		}
		// A client may repeat its original request; it must narrow to the grant.
		if f.Has("scope") && (len(f.Get("scope")) > 1024 || narrow(f.Get("scope"), strings.Fields(scope)) != scope) {
			return nil, "invalid_scope"
		}
		expires = now + 30*86400
	case "refresh_token":
		hash := digest(f.Get("refresh_token"))
		res, e := tx.Exec(`DELETE FROM grants WHERE client=? AND family=(SELECT family FROM spent WHERE hash=?)`, id, hash)
		if e != nil {
			return nil, "db"
		}
		if n, _ := res.RowsAffected(); n != 0 {
			tx.Commit()
			return nil, "refresh_replay"
		}
		e = tx.QueryRow(`SELECT family,scope,expires FROM grants WHERE client=? AND owner=? AND refresh=? AND resource=? AND expires>?`, id, c.owner, hash, g.resource(), now).Scan(&family, &scope, &expires)
		if e != nil {
			return nil, "invalid_refresh_token"
		}
		if f.Has("scope") {
			// Never wider than the grant; scopes outside it are dropped.
			requested := narrow(f.Get("scope"), strings.Fields(scope))
			if len(f.Get("scope")) > 1024 || requested == "" {
				return nil, "invalid_scope"
			}
			scope = requested
		}
		res, e = tx.Exec("INSERT INTO spent SELECT ?,? WHERE (SELECT count(*) FROM spent)<65536", hash, family)
		if e != nil {
			return nil, "db"
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, "db"
		}
	default:
		return nil, "unsupported_grant_type"
	}
	if !g.enabled(c.owner, scope) {
		return nil, "participant_disabled"
	}
	access, refresh := opaque(), opaque()
	until := min(now+3600, expires)
	_, e = tx.Exec("UPDATE grants SET code=NULL,access=?,access_until=?,refresh=?,expires=?,scope=? WHERE family=?", digest(access), until, digest(refresh), expires, scope, family)
	if e != nil || tx.Commit() != nil {
		return nil, "db"
	}
	return object{"access_token": access, "token_type": "Bearer", "expires_in": until - now, "refresh_token": refresh, "scope": scope}, ""
}
