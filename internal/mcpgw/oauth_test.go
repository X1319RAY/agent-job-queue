package mcpgw

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const callback = "https://claude.ai/api/mcp/auth_callback"
const resource = "https://example.test/mcp"

func TestOAuth(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/whoami" {
			fmt.Fprint(w, who)
		} else if r.URL.Path == "/jobs" {
			fmt.Fprint(w, `{"jobs":[]}`)
		} else {
			w.WriteHeader(403)
		}
	}))
	defer s.Close()
	p, d := fixture(t, s.URL)
	g, e := Open(t.Context(), p, d)
	if e != nil {
		t.Fatal(e)
	}
	defer g.Close()
	w := httptest.NewRecorder()
	g.OAuthHandler().ServeHTTP(w, httptest.NewRequest("POST", "/oauth/register", nil))
	if w.Code != 404 {
		t.Fatal("DCR enabled by default")
	}
	exerciseOAuth(t, g, p)
}

func exerciseOAuth(t *testing.T, g *Gateway, path string) {
	t.Helper()
	cfg := g.cfg
	cfg.Origins = []string{}
	cfg.Redirects = []string{callback}
	cfg.Registration = []string{"dcr", "preregistered"}
	raw, err := json.Marshal(cfg)
	if err != nil || os.WriteFile(path, raw, 0600) != nil {
		t.Fatal("fixture config")
	}
	g.cfg = cfg
	h := g.OAuthHandler()
	send := func(method, target, body string, c *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if target == "/oauth/register" {
			r.Header.Set("Content-Type", "application/json")
		}
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if status != 0 && w.Code != status {
			t.Fatalf("status %d want %d", w.Code, status)
		}
		return w
	}
	for _, suffix := range []string{"oauth-protected-resource", "oauth-protected-resource/mcp", "oauth-authorization-server"} {
		w := send("GET", "/.well-known/"+suffix, "", nil, 200)
		var meta struct {
			Resource, Issuer string
			Servers          []string `json:"authorization_servers"`
			Methods          []string `json:"code_challenge_methods_supported"`
			Register         string   `json:"registration_endpoint"`
		}
		if json.Unmarshal(w.Body.Bytes(), &meta) != nil {
			t.Fatal("metadata")
		}
		if suffix == "oauth-authorization-server" {
			if meta.Issuer != cfg.PublicURL || meta.Register != cfg.PublicURL+"/oauth/register" || strings.Join(meta.Methods, ",") != "S256" {
				t.Fatal("authorization server metadata")
			}
		} else if meta.Resource != resource || strings.Join(meta.Servers, ",") != cfg.PublicURL {
			t.Fatal("resource metadata")
		}
	}
	register := func(uri string, status int) string {
		w := send("POST", "/oauth/register", `{"redirect_uris":["`+uri+`"],"token_endpoint_auth_method":"none"}`, nil, status)
		var data map[string]any
		json.Unmarshal(w.Body.Bytes(), &data)
		return fmt.Sprint(data["client_id"])
	}
	register(callback+"/", 400)
	id := register(callback, 201)
	other := register(callback, 201)
	if _, e := g.ConnectionCode("dots", other); e != nil {
		t.Fatal(e)
	}
	issue := func() string {
		v, e := g.ConnectionCode("dots", id)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	v := strings.Repeat("a", 43)
	q := url.Values{"client_id": {id}, "redirect_uri": {callback}, "response_type": {"code"}, "resource": {resource}, "code_challenge_method": {"S256"}, "code_challenge": {digest(v)}, "scope": {read}, "state": {"xyz"}}
	target := func() string { return "/oauth/authorize?" + q.Encode() }
	send("GET", target(), "", nil, 400)
	connect := issue()
	for _, key := range []string{"code_challenge", "resource", "redirect_uri", "code_challenge_method", "scope"} {
		old := q.Get(key)
		q.Del(key)
		if key != "scope" && key != "resource" { // both are optional
			send("GET", target(), "", nil, 400)
		}
		q.Set(key, "bad")
		send("GET", target(), "", nil, 400)
		q.Set(key, old)
	}
	page := send("GET", target(), "", nil, 200)
	if !strings.Contains(page.Body.String(), "Dots") || page.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("consent")
	}
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())[1]
	cookie := page.Result().Cookies()[0]
	post := func(code string, status int) *httptest.ResponseRecorder {
		return send("POST", target(), url.Values{"csrf": {csrf}, "connection_code": {code}}.Encode(), cookie, status)
	}
	send("POST", target(), "connection_code="+connect, nil, 403)
	q.Set("state", "changed")
	post(connect, 403)
	q.Set("state", "xyz")
	var wg sync.WaitGroup
	wins := make(chan string, 4)
	for range 4 {
		wg.Go(func() {
			w := post(connect, 0)
			if w.Code == 303 {
				u, _ := w.Result().Location()
				wins <- u.Query().Get("code")
			}
		})
	}
	wg.Wait()
	if len(wins) != 1 {
		t.Fatal("concurrent consumption")
	}
	form := url.Values{"client_id": {id}, "redirect_uri": {callback}, "grant_type": {"authorization_code"}, "resource": {resource}, "code_verifier": {v}, "code": {<-wins}}
	exchange := func(status int) map[string]string {
		w := send("POST", "/oauth/token", form.Encode(), nil, status)
		var data map[string]any
		json.Unmarshal(w.Body.Bytes(), &data)
		return map[string]string{"access": fmt.Sprint(data["access_token"]), "refresh": fmt.Sprint(data["refresh_token"])}
	}
	for k, bad := range map[string]string{"client_id": other, "resource": "bad", "redirect_uri": callback + "/", "code_verifier": "bad", "scope": propose} {
		old := form.Get(k)
		form.Set(k, bad)
		exchange(400)
		if old == "" {
			form.Del(k)
		} else {
			form.Set(k, old)
		}
	}
	first := exchange(200)
	exchange(400)
	form = url.Values{"client_id": {id}, "grant_type": {"refresh_token"}, "resource": {resource}, "refresh_token": {first["refresh"]}}
	form.Set("scope", propose)
	exchange(400)
	form.Del("scope")
	second := exchange(200)
	form.Set("refresh_token", second["refresh"])
	next := exchange(200)
	if name, _, _ := g.authenticate(t.Context(), next["access"]); name != "dots" {
		t.Fatal("rotated access")
	}
	form.Set("refresh_token", first["refresh"])
	exchange(400)
	form.Set("refresh_token", next["refresh"])
	exchange(400)
	if name, _, _ := g.authenticate(t.Context(), next["access"]); name != "" {
		t.Fatal("replay")
	}
	for _, mode := range []string{"disabled", "revoke", "expiry"} {
		u, _ := post(issue(), 303).Result().Location()
		form = url.Values{"client_id": {id}, "redirect_uri": {callback}, "grant_type": {"authorization_code"}, "resource": {resource}, "code_verifier": {v}, "code": {u.Query().Get("code")}}
		pair := exchange(200)
		session := ""
		rpc := func(body string, status int) {
			r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+pair["access"])
			r.Header.Set("Content-Type", "application/json")
			if session != "" {
				r.Header.Set("Mcp-Session-Id", session)
				r.Header.Set("MCP-Protocol-Version", protocol)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != status || status == 401 && w.Header().Get("WWW-Authenticate") == "" {
				t.Fatalf("%s: %d", mode, w.Code)
			}
			if session != "" && status == 200 && !strings.Contains(w.Body.String(), `"isError":false`) {
				t.Fatal("tool failed")
			}
			if session == "" {
				session = w.Header().Get("Mcp-Session-Id")
				if session == "" {
					t.Fatal("session")
				}
			}
		}
		rpc(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`, 200)
		const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ajq_list_jobs","arguments":{}}}`
		rpc(call, 200)
		original, _ := os.ReadFile(path)
		switch mode {
		case "disabled":
			e := os.WriteFile(path, []byte(strings.Replace(string(original), `"disabled":false`, `"disabled":true`, 1)), 0600)
			if e != nil {
				t.Fatal(e)
			}
		case "revoke":
			if e := g.Revoke("dots"); e != nil {
				t.Fatal(e)
			}
		case "expiry":
			if _, e := g.db.Exec("UPDATE grants SET access_until=0"); e != nil {
				t.Fatal(e)
			}
		}
		rpc(call, 401)
		if mode == "disabled" {
			os.WriteFile(path, original, 0600)
		}
	}
	u, _ := post(issue(), 303).Result().Location()
	form.Set("code", u.Query().Get("code"))
	if err := g.Revoke("dots"); err != nil {
		t.Fatal(err)
	}
	exchange(400)
	id, secret, err := g.RegisterClient(callback)
	if err != nil {
		t.Fatal(err)
	}
	connect = issue()
	q.Set("client_id", id)
	page = send("GET", target(), "", nil, 200)
	cookie = page.Result().Cookies()[0]
	csrf = regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())[1]
	u, _ = post(connect, 303).Result().Location()
	form.Set("client_id", id)
	form.Set("code", u.Query().Get("code"))
	exchange(400)
	for _, pass := range []string{"wrong", secret} {
		r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.SetBasicAuth(id, pass)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if pass == secret && w.Code != 200 || pass != secret && w.Code != 400 {
			t.Fatal("client authentication")
		}
	}
	// Claude.ai compatibility: client_secret_post, and no resource parameter.
	var logs strings.Builder
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	tokenPost := func(secret string, withBasic bool, status int) {
		t.Helper()
		u, _ := post(issue(), 303).Result().Location()
		f := url.Values{"client_id": {id}, "redirect_uri": {callback}, "grant_type": {"authorization_code"}, "code_verifier": {v}, "code": {u.Query().Get("code")}}
		if secret != "" {
			f.Set("client_secret", secret)
		}
		r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(f.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if withBasic {
			r.SetBasicAuth(id, secret)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("client_secret_post: %d want %d", w.Code, status)
		}
	}
	tokenPost("wrong", false, 400)
	tokenPost(secret, true, 400) // two authentication methods at once
	tokenPost("", false, 400)    // no client authentication
	tokenPost(secret, false, 200)
	if w := send("GET", "/.well-known/oauth-authorization-server", "", nil, 200); !strings.Contains(w.Body.String(), `"client_secret_post"`) {
		t.Fatal("metadata lacks client_secret_post")
	}
	// DCR without token_endpoint_auth_method or with an unknown scope.
	send("POST", "/oauth/register", `{"redirect_uris":["`+callback+`"],"scope":"mcp"}`, nil, 201)
	// A requested confidential method is replaced with none (RFC 7591 §3.2.1).
	send("POST", "/oauth/register", `{"redirect_uris":["`+callback+`"],"token_endpoint_auth_method":"client_secret_post"}`, nil, 201)
	send("POST", "/oauth/register", `{"redirect_uris":["`+callback+`"],"grant_types":["client_credentials"]}`, nil, 400)
	// Every OAuth route is logged with route and status only.
	for _, want := range []string{"route=/oauth/token method=POST status=400 error=client_auth_failed", "route=/oauth/token method=POST status=200", "route=/oauth/authorize method=POST status=303", "route=/oauth/register method=POST status=201", "route=/oauth/register method=POST status=400 error=invalid_client_metadata", "route=/.well-known/oauth-authorization-server"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), v) || strings.Contains(logs.String(), "code=") {
		t.Fatal("log leaks a secret")
	}
	log.SetOutput(os.Stderr)
	// Leave an unreviewed DCR record for the expiry sweep.
	register(callback, 201)
	expired := issue()
	if _, e := g.db.Exec("UPDATE oauth_clients SET connect_until=0"); e != nil {
		t.Fatal(e)
	}
	post(expired, 400)
	// Five wrong codes burn the issued code; a reissued code works again.
	burned := issue()
	for range 5 {
		post("bad", 400)
	}
	post(burned, 400)
	post(issue(), 303)
	if e := g.cleanupOAuth(time.Now().Add(32 * 24 * time.Hour)); e != nil {
		t.Fatal(e)
	}
	var n int
	if e := g.db.QueryRow("SELECT (SELECT count(*) FROM grants)+(SELECT count(*) FROM oauth_clients WHERE owner='')").Scan(&n); e != nil || n != 0 {
		t.Fatal("cleanup")
	}
	// Without a trusted proxy only the shared anonymous limit applies.
	for i := 0; send("GET", "/.well-known/oauth-protected-resource", "", nil, 0).Code != 429; i++ {
		if i > 1300 {
			t.Fatal("anonymous routes are unlimited")
		}
	}
}
