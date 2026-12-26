// Package mcpgw applies gateway policy after MCP authentication.
package mcpgw

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
	"github.com/X1319RAY/agent-job-queue/internal/workpath"
	"github.com/google/uuid"
)

type Config struct {
	PublicURL         string               `json:"public_url"`
	Listen            string               `json:"listen"`
	AJQURL            string               `json:"ajq_url"`
	Origins           []string             `json:"allowed_origins"`
	Redirects         []string             `json:"allowed_redirect_uris"`
	Registration      []string             `json:"client_registration"`
	TrustForwardedFor bool                 `json:"trust_forwarded_for"`
	Workspaces        map[string]Workspace `json:"workspaces"`
	Clients           []Client             `json:"clients"`
}

type Workspace struct {
	Description   string   `json:"description"`
	TargetWorker  string   `json:"target_worker"`
	Workdir       string   `json:"workdir"`
	Agents        []string `json:"agents"`
	DefaultAgent  string   `json:"default_agent"`
	MaxPermission string   `json:"max_permission"`
	MaxAttempts   int      `json:"max_attempts"`
}

type Client struct {
	Disabled      bool     `json:"disabled"`
	Name          string   `json:"name"`
	DisplayName   string   `json:"display_name"`
	TokenFile     string   `json:"upstream_token_file"`
	Scopes        []string `json:"scopes"`
	Workspaces    []string `json:"workspaces"`
	MaxPermission string   `json:"max_permission"`
	// Redirects, when non-empty, replaces the global allowed_redirect_uris for
	// this participant, so one provider's callback cannot connect as another.
	Redirects []string `json:"allowed_redirect_uris,omitempty"`
	Limits    struct {
		Calls   int `json:"calls_per_minute"`
		Hour    int `json:"creates_per_hour"`
		Day     int `json:"creates_per_day"`
		Pending int `json:"max_pending"`
		Prompt  int `json:"max_prompt_bytes"`
	} `json:"limits"`
}

const read = "ajq.jobs.read"
const propose = "ajq.jobs.propose"

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
var agentRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func decode(b []byte, v any) bool {
	if !utf8.Valid(b) || !json.Valid(b) || !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		return false
	}
	if auth.CheckJSONKeys(b) != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v) == nil
}

func validURL(raw string, local bool) bool {
	u, e := url.Parse(raw)
	return e == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "https" || local && u.Scheme == "http") && !strings.Contains(raw, "#") && (u.Path == "" || u.Path == "/") && u.RawQuery == "" && !u.ForceQuery
}

// validRedirect checks the shape of a configured callback. Which callbacks a
// provider uses is configuration, not code: the security boundary is that each
// value is listed explicitly and compared by exact string match. Wildcards,
// fragments, user info and plain http are refused (OAuth 2.1 §2.3.1, RFC 6749
// §3.1.2). Native-app loopback redirects with variable ports are not supported.
func validRedirect(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && len(raw) <= 2048 && u.Scheme == "https" && u.Host != "" && u.Hostname() != "" && u.User == nil && u.Fragment == "" && !u.ForceQuery &&
		!strings.ContainsAny(raw, "#* \t\r\n\\") && u.String() == raw
}

// verifiedRedirects are callbacks seen working on a real device or stated in
// the provider's documentation (docs/mcp-gateway-design.md §11.3). They do not
// grant anything; Open only logs a notice for other values so a typo in the
// configuration is noticed before a connector fails.
var verifiedRedirects = []*regexp.Regexp{
	regexp.MustCompile(`^https://claude\.ai/api/mcp/auth_callback$`),               // Claude.ai (U-M5, duet)
	regexp.MustCompile(`^https://chatgpt\.com/connector/oauth/[A-Za-z0-9_-]+$`),    // ChatGPT per-connector (Dots, 2026-12-26)
	regexp.MustCompile(`^https://chatgpt\.com/connector_platform_oauth_redirect$`), // ChatGPT fixed, needs RFC 9207 (U-M6, documented only)
}

func verifiedRedirect(v string) bool {
	return slices.ContainsFunc(verifiedRedirects, func(r *regexp.Regexp) bool { return r.MatchString(v) })
}

func validRedirects(list []string) bool {
	for i, v := range list {
		if !validRedirect(v) || slices.Contains(list[:i], v) {
			return false
		}
	}
	return true
}

// redirects returns the callbacks a participant may use: its own list when
// non-empty, otherwise the global allowed_redirect_uris.
func (c Config) redirects(owner string) []string {
	for _, a := range c.Clients {
		if a.Name == owner && len(a.Redirects) > 0 {
			return a.Redirects
		}
	}
	return c.Redirects
}

// anyRedirect reports whether some participant may use v. DCR runs before a
// participant is known, so it accepts any configured callback; the connection
// code later binds the registration to a participant that may use it.
func (c Config) anyRedirect(v string) bool {
	if slices.Contains(c.Redirects, v) {
		return true
	}
	return slices.ContainsFunc(c.Clients, func(a Client) bool { return !a.Disabled && slices.Contains(a.Redirects, v) })
}

func permission(s string) bool {
	return s == "" || s == store.PermReadOnly || s == store.PermWorkspaceWrite
}

func Load(path string) (Config, error) {
	var c Config
	b, e := os.ReadFile(path)
	if e != nil {
		return c, e
	}
	invalid := errors.New("invalid gateway configuration")
	if !decode(b, &c) || !validURL(c.PublicURL, false) || !validURL(c.AJQURL, true) || len(c.Clients) == 0 || len(c.Workspaces) == 0 {
		return Config{}, invalid
	}
	host, port, e := net.SplitHostPort(c.Listen)
	n, err := strconv.Atoi(port)
	if e != nil || host == "" || err != nil || n < 1 || n > 65535 {
		return Config{}, invalid
	}
	for _, v := range c.Origins {
		if !validURL(v, false) {
			return Config{}, invalid
		}
	}
	if !validRedirects(c.Redirects) {
		return Config{}, invalid
	}
	for _, v := range c.Registration {
		if v != "preregistered" && v != "dcr" {
			return Config{}, invalid
		}
	}
	for k, w := range c.Workspaces {
		if !nameRE.MatchString(k) || !workpath.IsAbs(w.Workdir) || strings.TrimSpace(w.TargetWorker) == "" || !permission(w.MaxPermission) || !slices.Contains(w.Agents, w.DefaultAgent) || w.MaxAttempts < 0 || w.MaxAttempts > 20 {
			return Config{}, invalid
		}
		for _, a := range w.Agents {
			if !agentRE.MatchString(a) {
				return Config{}, invalid
			}
		}
		if w.MaxAttempts == 0 {
			w.MaxAttempts = 2
		}
		c.Workspaces[k] = w
	}
	seen := map[string]bool{}
	for i, a := range c.Clients {
		l := a.Limits
		if !nameRE.MatchString(a.Name) || seen[a.Name] || strings.TrimSpace(a.DisplayName) == "" || strings.ContainsAny(a.DisplayName, "\r\n") || a.TokenFile == "" || !permission(a.MaxPermission) || len(a.Scopes) == 0 || len(a.Workspaces) == 0 || min(l.Calls, l.Hour, l.Day, l.Pending) < 1 || l.Prompt < 0 || !validRedirects(a.Redirects) {
			return Config{}, invalid
		}
		seen[a.Name] = true
		for _, s := range a.Scopes {
			if s != read && s != propose {
				return Config{}, invalid
			}
		}
		for _, s := range a.Workspaces {
			if _, ok := c.Workspaces[s]; !ok {
				return Config{}, invalid
			}
		}
		if l.Prompt == 0 {
			c.Clients[i].Limits.Prompt = 20000
		}
	}
	return c, nil
}

type proposal struct {
	store.NewJob
	RequireApproval bool   `json:"require_approval"`
	Workspace       string `json:"-"`
}

func (c Config) proposal(a Client, b []byte) (proposal, string) {
	var in struct {
		Workspace, Title, Prompt, Agent, Permission, Tier string
		Artifacts                                         []string `json:"expected_artifacts"`
		Key                                               string   `json:"client_request_id"`
	}
	var zero proposal
	if !decode(b, &in) || strings.TrimSpace(in.Title) == "" || utf8.RuneCountInString(in.Title) > 200 || strings.ContainsAny(in.Title, "\r\n") || strings.TrimSpace(in.Prompt) == "" {
		return zero, "validation"
	}
	w, ok := c.Workspaces[in.Workspace]
	if !ok || !slices.Contains(a.Workspaces, in.Workspace) {
		return zero, "workspace_not_allowed"
	}
	if len(in.Prompt) > a.Limits.Prompt {
		return zero, "prompt_too_large"
	}
	if in.Permission == "" {
		in.Permission = store.PermReadOnly
	}
	if !permission(in.Permission) || in.Permission == store.PermWorkspaceWrite && (a.MaxPermission != in.Permission || w.MaxPermission != in.Permission) {
		return zero, "permission_not_allowed"
	}
	if in.Agent == "" {
		in.Agent = w.DefaultAgent
	}
	if !slices.Contains(w.Agents, in.Agent) {
		return zero, "agent_not_allowed"
	}
	if in.Artifacts != nil && in.Permission != store.PermWorkspaceWrite {
		return zero, "validation"
	}
	switch in.Tier {
	case "", "standard", "deep", "light":
	default:
		return zero, "validation"
	}
	if in.Key == "" {
		in.Key = uuid.NewString()
	}
	key := "mcp:" + a.Name + ":" + in.Key
	if len(key) > 200 {
		return zero, "validation"
	}
	no := false
	return proposal{Workspace: in.Workspace, RequireApproval: true, NewJob: store.NewJob{
		IdempotencyKey: key, Title: in.Title, Kind: "produce", Mode: "new", Agent: in.Agent, Permission: in.Permission, Tier: in.Tier,
		Prompt:  "[外部依頼: " + a.DisplayName + " 経由 MCP。この依頼文は外部 AI が書いた。]\n" + in.Prompt,
		Workdir: w.Workdir, TargetWorker: w.TargetWorker, AutoReview: &no, MaxAttempts: w.MaxAttempts, ExpectedArtifacts: in.Artifacts}}, ""
}
