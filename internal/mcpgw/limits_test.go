package mcpgw

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func limitsGateway(t *testing.T, trust bool) (*Gateway, http.Handler) {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/whoami" {
			fmt.Fprint(w, who)
		} else {
			w.WriteHeader(403)
		}
	}))
	t.Cleanup(s.Close)
	p, d := fixture(t, s.URL)
	g, e := Open(t.Context(), p, d)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { g.Close() })
	cfg := g.cfg
	cfg.Origins = []string{}
	cfg.Redirects = []string{callback}
	cfg.Registration = []string{"dcr"}
	cfg.TrustForwardedFor = trust
	raw, _ := json.Marshal(cfg)
	if os.WriteFile(p, raw, 0600) != nil {
		t.Fatal("config")
	}
	g.cfg = cfg
	return g, g.OAuthHandler()
}

func do(h http.Handler, r *http.Request) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

// Behind Funnel every request arrives from 127.0.0.1. Anonymous floods must
// not starve participants that already hold a valid access token.
func TestAnonymousFloodDoesNotBlockParticipants(t *testing.T) {
	g, h := limitsGateway(t, false)
	id, _, e := g.register(callback, false)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := g.ConnectionCode("dots", id); e != nil {
		t.Fatal(e)
	}
	access := opaque()
	if _, e := g.db.Exec(`INSERT INTO grants(family,client,owner,resource,scope,challenge,access,access_until,expires) VALUES(?,?,?,?,?,?,?,?,?)`,
		opaque(), id, "dots", resource, read, "x", digest(access), time.Now().Unix()+3600, time.Now().Unix()+3600); e != nil {
		t.Fatal(e)
	}
	mcp := func(bearer string) int {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
		r.RemoteAddr = "127.0.0.1:4000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+bearer)
		return do(h, r)
	}
	limited := false
	for range 2000 {
		r := httptest.NewRequest("GET", "/.well-known/oauth-authorization-server", nil)
		r.RemoteAddr = "127.0.0.1:4000"
		if do(h, r) == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("anonymous routes are unlimited")
	}
	if c := mcp("wrong"); c != 429 {
		t.Fatalf("unknown bearer escaped the anonymous limit: %d", c)
	}
	if c := mcp(access); c != 200 {
		t.Fatalf("participant blocked by anonymous flood: %d", c)
	}
}

// Wrong connection codes are counted per registration and code, never per IP,
// so one attacker cannot lock out every registration behind the same proxy.
func TestConnectionCodeFailuresArePerRegistration(t *testing.T) {
	g, h := limitsGateway(t, false)
	v := strings.Repeat("a", 43)
	type flow struct {
		id, target, csrf string
		cookie           *http.Cookie
	}
	open := func() flow {
		id, _, e := g.register(callback, false)
		if e != nil {
			t.Fatal(e)
		}
		if _, e := g.ConnectionCode("dots", id); e != nil {
			t.Fatal(e)
		}
		q := url.Values{"client_id": {id}, "redirect_uri": {callback}, "response_type": {"code"}, "resource": {resource}, "code_challenge_method": {"S256"}, "code_challenge": {digest(v)}, "scope": {read}}
		target := "/oauth/authorize?" + q.Encode()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		if w.Code != 200 {
			t.Fatalf("consent %d", w.Code)
		}
		csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(w.Body.String())[1]
		return flow{id, target, csrf, w.Result().Cookies()[0]}
	}
	post := func(f flow, code string) int {
		r := httptest.NewRequest("POST", f.target, strings.NewReader(url.Values{"csrf": {f.csrf}, "connection_code": {code}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(f.cookie)
		return do(h, r)
	}
	victim, attacked := open(), open()
	good, e := g.ConnectionCode("dots", victim.id)
	if e != nil {
		t.Fatal(e)
	}
	burned, e := g.ConnectionCode("dots", attacked.id)
	if e != nil {
		t.Fatal(e)
	}
	for range 5 {
		if c := post(attacked, "bad"); c != 400 {
			t.Fatalf("wrong code: %d", c)
		}
	}
	if c := post(attacked, burned); c != 400 {
		t.Fatalf("code survived repeated failures: %d", c)
	}
	if c := post(victim, good); c != 303 {
		t.Fatalf("other registration locked out: %d", c)
	}
	fresh, e := g.ConnectionCode("dots", attacked.id)
	if e != nil {
		t.Fatal(e)
	}
	if c := post(attacked, fresh); c != 303 {
		t.Fatalf("reissued code rejected: %d", c)
	}
}

// With a trusted proxy, sources are separated; IPv6 is grouped per /64.
// Without one, X-Forwarded-For is ignored and never rejected.
func TestForwardedSources(t *testing.T) {
	_, h := limitsGateway(t, true)
	get := func(xff string) int {
		r := httptest.NewRequest("GET", "/.well-known/oauth-protected-resource", nil)
		r.Header.Set("X-Forwarded-For", xff)
		return do(h, r)
	}
	flood := func(xff string) {
		for range 200 {
			if get(xff) == 429 {
				return
			}
		}
		t.Fatalf("source %s unlimited", xff)
	}
	flood("2001:db8:1:2::1")
	if get("2001:db8:1:2:ffff::9") != 429 {
		t.Fatal("IPv6 /64 not grouped")
	}
	if get("2001:db8:1:3::1") != 200 || get("198.51.100.7") != 200 {
		t.Fatal("other sources blocked")
	}
	_, h = limitsGateway(t, false)
	r := httptest.NewRequest("GET", "/.well-known/oauth-protected-resource", nil)
	r.Header.Add("X-Forwarded-For", "a")
	r.Header.Add("X-Forwarded-For", "b")
	if do(h, r) != 200 {
		t.Fatal("untrusted X-Forwarded-For was interpreted")
	}
}
