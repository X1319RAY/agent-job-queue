package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func get(t *testing.T, url string) *http.Response {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// The UI page is static and holds no data, so it is served without a token;
// the data comes from the token-protected API.
func TestUIServedWithoutToken(t *testing.T) {
	srv := newTestServer(t)
	resp := get(t, srv.URL+"/ui/")
	if resp.StatusCode != 200 {
		t.Fatalf("GET /ui/ = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `src="app.js"`) {
		t.Errorf("index.html does not load app.js")
	}

	js := get(t, srv.URL+"/ui/app.js")
	if js.StatusCode != 200 {
		t.Fatalf("GET /ui/app.js = %d, want 200", js.StatusCode)
	}
	if ct := js.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("app.js Content-Type = %q", ct)
	}
}

func TestUITranslationsServed(t *testing.T) {
	srv := newTestServer(t)
	if code := get(t, srv.URL+"/ui/i18n.js").StatusCode; code != 200 {
		t.Errorf("GET /ui/i18n.js = %d, want 200", code)
	}
}

func TestUISecurityHeaders(t *testing.T) {
	srv := newTestServer(t)
	resp := get(t, srv.URL+"/ui/")
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP %q allows inline or eval", csp)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", got)
	}
}

func TestRootRedirectsToUI(t *testing.T) {
	srv := newTestServer(t)
	resp := get(t, srv.URL+"/")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/ui/" {
		t.Fatalf("GET / = %d Location=%q, want 302 /ui/", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code := get(t, srv.URL+"/ui/missing.js").StatusCode; code != 404 {
		t.Errorf("GET /ui/missing.js = %d, want 404", code)
	}
}

// The API itself stays protected.
func TestUIDoesNotOpenAPI(t *testing.T) {
	srv := newTestServer(t)
	if code := get(t, srv.URL+"/jobs").StatusCode; code != 401 {
		t.Errorf("GET /jobs without token = %d, want 401", code)
	}
}

// The UI asks who it is so it can show only the actions the token may take.
func TestWhoAmIReturnsNameAndScopes(t *testing.T) {
	srv := newTestServer(t)
	code, body := call(t, srv, tokReed, "GET", "/whoami", nil)
	if code != 200 {
		t.Fatalf("GET /whoami = %d, want 200", code)
	}
	if body["name"] != "reed" {
		t.Errorf("name = %v, want reed", body["name"])
	}
	got := fmt.Sprint(body["scopes"])
	if want := "[jobs:approve jobs:cancel jobs:create jobs:read]"; got != want {
		t.Errorf("scopes = %s, want %s (sorted)", got, want)
	}

	if _, ok := body["colors"]; !ok {
		t.Errorf("whoami has no colors: %v", body)
	}

	if code, _ := call(t, srv, "", "GET", "/whoami", nil); code != 401 {
		t.Errorf("GET /whoami without token = %d, want 401", code)
	}
}

// The tab icon is served from the embedded files, so browsers do not log a 404.
func TestUIServesFavicon(t *testing.T) {
	srv := newTestServer(t)
	resp := get(t, srv.URL+"/ui/favicon.svg")
	if resp.StatusCode != 200 {
		t.Fatalf("GET /ui/favicon.svg = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Errorf("Content-Type = %q, want image/svg+xml", ct)
	}
	body, _ := io.ReadAll(get(t, srv.URL+"/ui/").Body)
	if !strings.Contains(string(body), `href="favicon.svg"`) {
		t.Errorf("index.html does not link favicon.svg")
	}
}
