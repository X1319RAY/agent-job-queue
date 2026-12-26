package mcpgw

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const chatgptCallback = "https://chatgpt.com/connector/oauth/abc123"

// Two participants on different providers: dots lists its own redirect, duet
// falls back to the global list.
const providerConfig = `{"public_url":"https://example.test","listen":"127.0.0.1:8091","ajq_url":"http://localhost",
"allowed_redirect_uris":["https://claude.ai/api/mcp/auth_callback"],"client_registration":["preregistered","dcr"],
"workspaces":{"x":{"target_worker":"win","workdir":"C:/work","agents":["codex"],"default_agent":"codex"}},
"clients":[
{"name":"dots","display_name":"Dots","upstream_token_file":"t","scopes":["ajq.jobs.read"],"workspaces":["x"],
 "allowed_redirect_uris":["https://chatgpt.com/connector/oauth/abc123","https://chatgpt.com/connector_platform_oauth_redirect"],
 "limits":{"calls_per_minute":1,"creates_per_hour":1,"creates_per_day":1,"max_pending":1}},
{"name":"duet","display_name":"Duet","upstream_token_file":"t","scopes":["ajq.jobs.read","ajq.jobs.propose"],"workspaces":["x"],
 "limits":{"calls_per_minute":1,"creates_per_hour":1,"creates_per_day":1,"max_pending":1}}]}`

func providerGateway(t *testing.T) *Gateway {
	t.Helper()
	d := t.TempDir()
	p := filepath.Join(d, "config")
	if err := os.WriteFile(p, []byte(providerConfig), 0600); err != nil {
		t.Fatal(err)
	}
	g, err := OpenLocal(t.Context(), p, filepath.Join(d, "mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return g
}

func TestParticipantRedirects(t *testing.T) {
	g := providerGateway(t)
	// dots lists two redirects, so one must be chosen.
	if _, _, err := g.Provision("dots", ""); err == nil {
		t.Fatal("ambiguous participant redirect accepted")
	}
	if _, _, err := g.Provision("dots", callback); err == nil {
		t.Fatal("another participant's redirect accepted")
	}
	if _, _, err := g.Provision("dots", chatgptCallback); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Provision("duet", ""); err != nil { // global list has one entry
		t.Fatal(err)
	}
	if _, _, err := g.Provision("duet", chatgptCallback); err == nil {
		t.Fatal("participant-only redirect leaked to the global list")
	}
	h := g.OAuthHandler()
	register := func(uri string) string {
		r := httptest.NewRequest("POST", "/oauth/register", strings.NewReader(`{"redirect_uris":["`+uri+`"]}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 201 {
			t.Fatalf("register %s: %d", uri, w.Code)
		}
		var data map[string]string
		json.Unmarshal(w.Body.Bytes(), &data)
		return data["client_id"]
	}
	// DCR is anonymous, so it accepts any configured redirect; the binding to
	// a participant decides which ones that participant may use.
	claudeID, chatgptID := register(callback), register(chatgptCallback)
	if _, err := g.ConnectionCode("dots", claudeID); err == nil {
		t.Fatal("dots bound to the Claude callback")
	}
	if _, err := g.ConnectionCode("duet", chatgptID); err == nil {
		t.Fatal("duet bound to the ChatGPT callback")
	}
	if _, err := g.ConnectionCode("dots", chatgptID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ConnectionCode("duet", claudeID); err != nil {
		t.Fatal(err)
	}
}

// RFC 9207 iss, scope narrowing and DCR auth method substitution are
// provider-neutral behaviours every client must cope with.
func TestProviderNeutralOAuth(t *testing.T) {
	g := providerGateway(t)
	h := g.OAuthHandler()
	send := func(method, target, ctype, body string, c *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", ctype)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	meta := send("GET", "/.well-known/oauth-authorization-server", "", "", nil)
	if !strings.Contains(meta.Body.String(), `"authorization_response_iss_parameter_supported":true`) {
		t.Fatal("metadata lacks RFC 9207 support")
	}
	w := send("POST", "/oauth/register", "application/json", `{"redirect_uris":["`+chatgptCallback+`"],"token_endpoint_auth_method":"client_secret_basic"}`, nil)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"token_endpoint_auth_method":"none"`) || strings.Contains(w.Body.String(), "client_secret\"") {
		t.Fatalf("DCR auth method not substituted: %d %s", w.Code, w.Body.String())
	}
	var reg map[string]any
	json.Unmarshal(w.Body.Bytes(), &reg)
	id := reg["client_id"].(string)
	code, err := g.ConnectionCode("dots", id)
	if err != nil {
		t.Fatal(err)
	}
	v := strings.Repeat("b", 43)
	// dots holds only ajq.jobs.read: propose and scopes ajq does not define are dropped.
	q := url.Values{"client_id": {id}, "redirect_uri": {chatgptCallback}, "response_type": {"code"}, "code_challenge_method": {"S256"}, "code_challenge": {digest(v)}, "scope": {"openid ajq.jobs.read ajq.jobs.propose offline_access"}, "state": {"s"}}
	page := send("GET", "/oauth/authorize?"+q.Encode(), "", "", nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "権限 ajq.jobs.read<") {
		t.Fatalf("scope not narrowed: %d %s", page.Code, page.Body.String())
	}
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())[1]
	cookie := page.Result().Cookies()[0]
	w = send("POST", "/oauth/authorize?"+q.Encode(), "application/x-www-form-urlencoded", url.Values{"csrf": {csrf}, "connection_code": {code}}.Encode(), cookie)
	loc, _ := w.Result().Location()
	if w.Code != 303 || loc.Query().Get("iss") != "https://example.test" || loc.Query().Get("state") != "s" {
		t.Fatalf("authorization response: %d %v", w.Code, loc)
	}
	form := url.Values{"client_id": {id}, "redirect_uri": {chatgptCallback}, "grant_type": {"authorization_code"}, "code_verifier": {v}, "code": {loc.Query().Get("code")}, "scope": {q.Get("scope")}}
	w = send("POST", "/oauth/token", "application/x-www-form-urlencoded", form.Encode(), nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"scope":"ajq.jobs.read"`) {
		t.Fatalf("token: %d %s", w.Code, w.Body.String())
	}
	// Nothing ajq can grant is still an error.
	q.Set("scope", "openid ajq.jobs.propose")
	if w := send("GET", "/oauth/authorize?"+q.Encode(), "", "", nil); w.Code != 400 {
		t.Fatalf("empty grant accepted: %d", w.Code)
	}
}

func TestRedirectWithQuery(t *testing.T) {
	for _, tc := range [][2]string{
		{"https://a.example/cb", "https://a.example/cb?code=c"},
		{"https://a.example/cb?x=1", "https://a.example/cb?x=1&code=c"},
	} {
		if got := redirectTo(tc[0], url.Values{"code": {"c"}}); got != tc[1] {
			t.Errorf("%s: %s", tc[0], got)
		}
	}
}

// RFC 8707 resource: the canonical form and its trailing-slash variant name
// this server; anything else, including the bare origin, is refused.
func TestResourceForms(t *testing.T) {
	g := providerGateway(t)
	id, _, err := g.Provision("duet", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.ConnectionCode("duet", id); err != nil {
		t.Fatal(err)
	}
	h := g.OAuthHandler()
	for resource, want := range map[string]int{
		"https://example.test/mcp":     200,
		"https://example.test/mcp/":    200,
		"https://example.test":         400,
		"https://example.test/mcp//":   400,
		"https://example.test/mcp?x=1": 400,
		"https://other.test/mcp":       400,
	} {
		q := url.Values{"client_id": {id}, "redirect_uri": {callback}, "response_type": {"code"}, "code_challenge_method": {"S256"}, "code_challenge": {digest(strings.Repeat("b", 43))}, "resource": {resource}}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/oauth/authorize?"+q.Encode(), nil))
		if w.Code != want {
			t.Errorf("authorize resource=%s: %d, want %d", resource, w.Code, want)
		}
		if got := g.resourceMatches(resource); got != (want == 200) {
			t.Errorf("token resource=%s: %v", resource, got)
		}
	}
}
