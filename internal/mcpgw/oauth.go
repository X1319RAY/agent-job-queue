package mcpgw

import (
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

func (g *Gateway) issuer() string   { return strings.TrimSuffix(g.cfg.PublicURL, "/") }
func (g *Gateway) resource() string { return g.issuer() + "/mcp" }

type source struct {
	rate             bucket
	active, failures int
	until            time.Time
	mu               sync.Mutex
}
type oauth struct {
	g       *Gateway
	mcp     http.Handler
	mu      sync.Mutex
	sources map[string]*source
	routes  map[string]int
	active  int
	rate    bucket
}

func (g *Gateway) OAuthHandler() http.Handler {
	h := &oauth{g: g, mcp: g.Handler(g.authenticate), sources: map[string]*source{}, routes: map[string]int{}}
	return http.TimeoutHandler(h, 15*time.Second, "timeout")
}

func (h *oauth) enter(r *http.Request) (*source, func()) {
	addr, e := netip.ParseAddrPort(r.RemoteAddr)
	ip := addr.Addr()
	if h.g.cfg.TrustForwardedFor {
		if len(r.Header.Values("X-Forwarded-For")) != 1 {
			return nil, nil
		}
		ip, e = netip.ParseAddr(r.Header.Get("X-Forwarded-For"))
	}
	if e != nil || ip.Zone() != "" {
		return nil, nil
	}
	key := ip.Unmap().String()
	route := r.URL.Path
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active >= 64 || h.routes[route] >= 32 || !h.rate.take(now, 1200, time.Minute) {
		return nil, nil
	}
	s := h.sources[key]
	if s == nil {
		if len(h.sources) >= 4096 {
			for k, v := range h.sources {
				if v.active == 0 && now.Sub(v.rate.last) > 16*time.Minute {
					delete(h.sources, k)
				}
			}
			if len(h.sources) >= 4096 {
				return nil, nil
			}
		}
		s = &source{}
		h.sources[key] = s
	}
	if s.active >= 8 || !s.rate.take(now, 90, time.Minute) {
		return nil, nil
	}
	h.active++
	s.active++
	h.routes[route]++
	return s, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.active--
		s.active--
		h.routes[route]--
		if h.routes[route] == 0 {
			delete(h.routes, route)
		}
	}
}

func reply(w http.ResponseWriter, status int, data object) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func (h *oauth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	s, leave := h.enter(r)
	if s == nil {
		w.WriteHeader(429)
		return
	}
	defer leave()
	if len(r.URL.RequestURI()) > 8192 {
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
			methods = append(methods, "client_secret_basic")
		}
		data := object{"issuer": base, "authorization_endpoint": base + "/oauth/authorize", "token_endpoint": base + "/oauth/token", "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"}, "code_challenge_methods_supported": []string{"S256"}, "scopes_supported": scopes}
		if dcr {
			data["registration_endpoint"] = base + "/oauth/register"
			methods = append(methods, "none")
		}
		data["token_endpoint_auth_methods_supported"] = methods
		reply(w, 200, data)
	case "POST /oauth/register":
		if !dcr {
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
		if e != nil || mt != "application/json" || !decode(b, &req) || len(req.URIs) != 1 || req.Method != "none" || !subset(req.Grants, []string{"authorization_code", "refresh_token"}) || !subset(req.Responses, []string{"code"}) || !subset(strings.Fields(req.Scope), scopes) {
			reply(w, 400, object{"error": "invalid_client_metadata"})
			return
		}
		id, _, e := g.register(req.URIs[0], false)
		if e != nil {
			reply(w, 400, object{"error": "invalid_redirect_uri"})
			return
		}
		reply(w, 201, object{"client_id": id, "redirect_uris": req.URIs, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
	case "GET /oauth/authorize", "POST /oauth/authorize", "POST /oauth/token":
		q, e := url.ParseQuery(r.URL.RawQuery)
		if e != nil || !unique(q) {
			w.WriteHeader(400)
			return
		}
		if r.Method == "POST" {
			mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if mt != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !unique(r.PostForm) {
				reply(w, 400, object{"error": "invalid_request"})
				return
			}
		}
		if r.URL.Path == "/oauth/token" {
			if len(q) > 0 {
				w.WriteHeader(400)
				return
			}
			data := g.exchange(r)
			if data == nil {
				reply(w, 400, object{"error": "invalid_grant"})
				return
			}
			reply(w, 200, data)
			return
		}
		g.authorize(w, r, q, s)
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

func (g *Gateway) authorize(w http.ResponseWriter, r *http.Request, q url.Values, s *source) {
	id := q.Get("client_id")
	c, ok := g.registration(r.Context(), g.db, id)
	scope := q.Get("scope")
	if !ok || q.Get("redirect_uri") != c.uri || q.Get("resource") != g.resource() ||
		q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" ||
		!challengeRE.MatchString(q.Get("code_challenge")) || q.Has("connection_code") {
		http.Error(w, "Invalid authorization request", 400)
		return
	}
	if a := g.clients[c.owner]; a != nil && !q.Has("scope") {
		scope = strings.Join(a.Scopes, " ")
	}
	if len(scope) > 256 || len(strings.Fields(scope)) == 0 || !g.enabled(c.owner, scope) || len(g.clients[c.owner].DisplayName) > 1024 {
		http.Error(w, "Invalid scope", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Before(s.until) && s.failures >= 5 {
		w.WriteHeader(429)
		return
	}
	if !now.Before(s.until) {
		s.failures = 0
	}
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
		w.WriteHeader(403)
		return
	}
	tx, e := g.db.BeginTx(r.Context(), nil)
	if e != nil {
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
		s.failures++
		s.until = now.Add(15 * time.Minute)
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
	s.failures = 0
	out := url.Values{"code": {code}}
	if q.Has("state") {
		out.Set("state", q.Get("state"))
	}
	w.Header().Set("Location", c.uri+"?"+out.Encode())
	w.WriteHeader(303)
}

// Each family has one current refresh token. Retain spent hashes until the
// family's absolute expiry so replay of any ancestor revokes the current pair.
func (g *Gateway) exchange(r *http.Request) object {
	f := r.PostForm
	id := f.Get("client_id")
	user, password, basic := r.BasicAuth()
	if basic {
		if id != "" && id != user {
			return nil
		}
		id = user
	}
	if f.Has("client_secret") || f.Get("resource") != g.resource() {
		return nil
	}
	tx, e := g.db.BeginTx(r.Context(), nil)
	if e != nil {
		return nil
	}
	defer tx.Rollback()
	c, ok := g.registration(r.Context(), tx, id)
	if !ok {
		return nil
	}
	if c.secret != "" {
		if !basic || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(c.secret), []byte(digest(password))) != 1 {
			return nil
		}
	} else if len(r.Header.Values("Authorization")) != 0 {
		return nil
	}
	var family, scope string
	now := time.Now().Unix()
	var expires int64
	switch f.Get("grant_type") {
	case "authorization_code":
		v := f.Get("code_verifier")
		if f.Get("redirect_uri") != c.uri || !verifierRE.MatchString(v) {
			return nil
		}
		e = tx.QueryRow(`SELECT family,scope FROM grants WHERE client=? AND owner=? AND code=? AND challenge=? AND resource=? AND expires>?`, id, c.owner, digest(f.Get("code")), digest(v), g.resource(), now).Scan(&family, &scope)
		if e != nil || f.Has("scope") && scope != f.Get("scope") {
			return nil
		}
		expires = now + 30*86400
	case "refresh_token":
		hash := digest(f.Get("refresh_token"))
		res, e := tx.Exec(`DELETE FROM grants WHERE client=? AND family=(SELECT family FROM spent WHERE hash=?)`, id, hash)
		if e != nil {
			return nil
		}
		if n, _ := res.RowsAffected(); n != 0 {
			tx.Commit()
			return nil
		}
		e = tx.QueryRow(`SELECT family,scope,expires FROM grants WHERE client=? AND owner=? AND refresh=? AND resource=? AND expires>?`, id, c.owner, hash, g.resource(), now).Scan(&family, &scope, &expires)
		if e != nil {
			return nil
		}
		if f.Has("scope") {
			requested := strings.Fields(f.Get("scope"))
			if len(f.Get("scope")) > 256 || len(requested) == 0 || !subset(requested, strings.Fields(scope)) {
				return nil
			}
			scope = strings.Join(requested, " ")
		}
		res, e = tx.Exec("INSERT INTO spent SELECT ?,? WHERE (SELECT count(*) FROM spent)<65536", hash, family)
		if e != nil {
			return nil
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil
		}
	default:
		return nil
	}
	if !g.enabled(c.owner, scope) {
		return nil
	}
	access, refresh := opaque(), opaque()
	until := min(now+3600, expires)
	_, e = tx.Exec("UPDATE grants SET code=NULL,access=?,access_until=?,refresh=?,expires=?,scope=? WHERE family=?", digest(access), until, digest(refresh), expires, scope, family)
	if e != nil || tx.Commit() != nil {
		return nil
	}
	return object{"access_token": access, "token_type": "Bearer", "expires_in": until - now, "refresh_token": refresh, "scope": scope}
}
