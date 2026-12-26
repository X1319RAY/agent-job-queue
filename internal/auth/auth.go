// Package auth implements per-principal bearer tokens with scopes.
// Only SHA-256 hashes of tokens are stored in the tokens file.
package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

const (
	ScopeModelsWrite = "models:write"
	ScopeRead        = "jobs:read"    // GET /jobs, /jobs/{id}, /agents
	ScopeCreate      = "jobs:create"  // POST /jobs (queued, or awaiting_approval on request)
	ScopePropose     = "jobs:propose" // POST /jobs, always awaiting_approval
	ScopeApprove     = "jobs:approve" // POST /jobs/{id}/approve
	ScopeCancel      = "jobs:cancel"  // POST /jobs/{id}/cancel
	ScopeWorker      = "worker"       // claim, heartbeat, complete, fail
	ScopeTokensWrite = "tokens:write" // issue tokens and edit display names (the owner only)
)

var knownScopes = map[string]bool{
	ScopeModelsWrite: true, ScopeRead: true, ScopeCreate: true, ScopePropose: true,
	ScopeApprove: true, ScopeCancel: true, ScopeWorker: true, ScopeTokensWrite: true,
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

type Destination struct {
	TargetWorker string `json:"target_worker"`
	Workdir      string `json:"workdir"`
}

type ApproveLimits struct {
	Destinations  map[string][]Destination `json:"destinations"`
	Agents        []string                 `json:"agents"`
	Tiers         []string                 `json:"tiers"`
	MaxAttempts   int                      `json:"max_attempts"`
	Requesters    []string                 `json:"requesters"`
	Permissions   []string                 `json:"permissions"`
	RequireReason bool                     `json:"require_reason"`
}

// RoleOrchestrator marks the token that reads and resolves escalations
// (ADR-0015). It needs jobs:read and cannot be an mcp token.
const RoleOrchestrator = "orchestrator"

type Principal struct {
	// Orchestrator is set by "role": "orchestrator" in the tokens file.
	Orchestrator  bool
	Delegates     map[string]*ApproveLimits
	MCP           bool
	MaxPending    int
	ApproveLimits *ApproveLimits
	Name          string
	Scopes        map[string]bool
}

func (p Principal) Has(scope string) bool { return p.Scopes[scope] }

// Escalations reports whether p may read and resolve escalations: the
// orchestrator, or the owner (who can already approve any job).
func (p Principal) Escalations() bool { return p.Orchestrator || p.LaneAdmin() }

// LaneAdmin reports whether p may manage lanes and CLI sessions it did not
// create: the owner (tokens:write) or an unlimited approver, who can already
// approve any job.
func (p Principal) LaneAdmin() bool {
	return p.Has(ScopeTokensWrite) || p.Has(ScopeApprove) && p.ApproveLimits == nil
}

type entry struct {
	principal   Principal
	displayName string
	hash        []byte
}

// Worker is a token with the worker scope. DisplayName is the short name
// people know the machine by (e.g. "PC"); it defaults to Name.
type Worker struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// TokenInfo is what may be shown about a token: never its value or hash.
type TokenInfo struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Scopes      []string `json:"scopes"`
	Worker      bool     `json:"worker"`
	Color       string   `json:"color,omitempty"`
}

// Tokens lists registered token metadata, sorted by name.
func (ts *TokenStore) Tokens() []TokenInfo {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := []TokenInfo{}
	for _, e := range ts.entries {
		name := e.principal.Name
		dn := e.displayName
		if dn == "" {
			dn = name
		}
		scopes := make([]string, 0, len(e.principal.Scopes))
		for scope := range e.principal.Scopes {
			scopes = append(scopes, scope)
		}
		sort.Strings(scopes)
		out = append(out, TokenInfo{Name: name, DisplayName: dn, Scopes: scopes, Worker: e.principal.Has(ScopeWorker), Color: ts.colors[name]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// TokenStore is safe for concurrent use: Issue swaps in new entries while
// requests are being authenticated.
type TokenStore struct {
	mu      sync.RWMutex
	path    string // the tokens file, when loaded with LoadFile
	entries []entry
	colors  map[string]string
}

type fileFormat struct {
	Version int `json:"version"`
	Tokens  []struct {
		ApproveUnlimited *bool           `json:"approve_unlimited"`
		Profile          json.RawMessage `json:"profile"`
		MaxPending       int             `json:"max_pending"`
		ApproveLimits    json.RawMessage `json:"approve_limits"`
		Role             json.RawMessage `json:"role"`
		Name             string          `json:"name"`
		DisplayName      string          `json:"display_name"`
		SHA256           string          `json:"sha256"`
		Scopes           []string        `json:"scopes"`
	} `json:"tokens"`
	// Colors sets badge colours by name (a requester or worker token, or an
	// agent such as claude). The UI picks a colour for any name not here.
	Colors map[string]string `json:"colors"`
}

var colorRE = regexp.MustCompile(`^#[0-9a-f]{6}$`)

func LoadFile(path string) (*TokenStore, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	ts, err := Parse(b)
	if err != nil {
		return nil, err
	}
	ts.path = path
	return ts, nil
}

func Parse(b []byte) (*TokenStore, error) {
	entries, colors, err := parse(b)
	if err != nil {
		return nil, err
	}
	return &TokenStore{entries: entries, colors: colors}, nil
}

func decodeStrict(b []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("unexpected trailing data")
	}
	return nil
}

func parse(b []byte) ([]entry, map[string]string, error) {
	if err := CheckJSONKeys(b); err != nil {
		return nil, nil, fmt.Errorf("tokens file: %w", err)
	}
	var f fileFormat
	if err := decodeStrict(b, &f); err != nil {
		return nil, nil, fmt.Errorf("tokens file: %w", err)
	}
	if f.Version != 1 {
		return nil, nil, fmt.Errorf("tokens file: version 1 required")
	}
	if len(f.Tokens) == 0 {
		return nil, nil, fmt.Errorf("tokens file: no tokens defined")
	}
	var entries []entry
	hashes := map[string]bool{}
	seen := map[string]bool{}
	for _, t := range f.Tokens {
		if !nameRE.MatchString(t.Name) {
			return nil, nil, fmt.Errorf("tokens file: invalid name %q", t.Name)
		}
		if seen[t.Name] {
			return nil, nil, fmt.Errorf("tokens file: duplicate name %q", t.Name)
		}
		seen[t.Name] = true
		h, err := hex.DecodeString(t.SHA256)
		if err != nil || len(h) != sha256.Size {
			return nil, nil, fmt.Errorf("tokens file: %s: sha256 must be 64 hex characters", t.Name)
		}
		if hashes[string(h)] {
			return nil, nil, fmt.Errorf("tokens file: duplicate sha256")
		}
		hashes[string(h)] = true
		if len(t.Scopes) == 0 {
			return nil, nil, fmt.Errorf("tokens file: %s: scopes must not be empty", t.Name)
		}
		p := Principal{Name: t.Name, Scopes: map[string]bool{}}
		if t.Profile != nil {
			var profile string
			if json.Unmarshal(t.Profile, &profile) != nil || profile != "mcp" || t.Name == "system" || t.Name == "muse" || t.MaxPending < 1 {
				return nil, nil, fmt.Errorf("tokens file: invalid profile or max_pending")
			}
			p.MCP = true
			p.MaxPending = t.MaxPending
		} else if t.MaxPending != 0 {
			return nil, nil, fmt.Errorf("max_pending requires mcp")
		}
		if t.ApproveLimits != nil {
			if err := decodeStrict(t.ApproveLimits, &p.ApproveLimits); err != nil {
				return nil, nil, fmt.Errorf("tokens file: %s: approve_limits: %w", t.Name, err)
			}
			if p.ApproveLimits == nil || !p.ApproveLimits.valid() {
				return nil, nil, fmt.Errorf("tokens file: %s: invalid approve_limits", t.Name)
			}
		}
		for _, s := range t.Scopes {
			if p.ApproveLimits != nil && s != ScopeRead && s != ScopeApprove {
				return nil, nil, fmt.Errorf("tokens file: %s: approve_limits incompatible with %q", t.Name, s)
			}
			if !knownScopes[s] {
				return nil, nil, fmt.Errorf("tokens file: %s: unknown scope %q", t.Name, s)
			}
			p.Scopes[s] = true
		}
		if t.ApproveUnlimited != nil {
			if !*t.ApproveUnlimited || !p.Has(ScopeApprove) || p.ApproveLimits != nil {
				return nil, nil, fmt.Errorf("tokens file: %s: approve_unlimited must be true and requires jobs:approve without limits", t.Name)
			}
		} else if p.Has(ScopeApprove) && p.ApproveLimits == nil {
			return nil, nil, fmt.Errorf("tokens file: %s: jobs:approve requires approve_limits or approve_unlimited:true", t.Name)
		}
		if p.MCP && (len(p.Scopes) != 2 || !p.Has(ScopeRead) || !p.Has(ScopePropose) || p.ApproveLimits != nil) {
			return nil, nil, fmt.Errorf("invalid mcp scopes")
		}
		if t.Role != nil {
			var role string
			if json.Unmarshal(t.Role, &role) != nil || role != RoleOrchestrator || p.MCP || !p.Has(ScopeRead) {
				return nil, nil, fmt.Errorf("tokens file: %s: role must be %q on a non-mcp token with jobs:read", t.Name, RoleOrchestrator)
			}
			p.Orchestrator = true
		}
		if len([]rune(t.DisplayName)) > 32 || strings.ContainsAny(t.DisplayName, "\r\n") {
			return nil, nil, fmt.Errorf("tokens file: %s: display_name must be one line of at most 32 characters", t.Name)
		}
		entries = append(entries, entry{principal: p, displayName: strings.TrimSpace(t.DisplayName), hash: h})
	}
	mcp := map[string]bool{}
	for _, e := range entries {
		mcp[e.principal.Name] = e.principal.MCP
	}
	for _, e := range entries {
		if l := e.principal.ApproveLimits; l != nil {
			for _, r := range l.Requesters {
				// Delegated approval covers only MCP participants (ADR-0012).
				if !mcp[r] {
					return nil, nil, fmt.Errorf("tokens file: %s: approve_limits requester %q must be an mcp token", e.principal.Name, r)
				}
			}
		}
	}
	for i := range entries {
		p := &entries[i].principal
		for _, e := range entries {
			a := e.principal
			if a.Has(ScopeApprove) && a.ApproveLimits != nil && slices.Contains(a.ApproveLimits.Requesters, p.Name) {
				if p.Delegates == nil {
					p.Delegates = map[string]*ApproveLimits{}
				}
				p.Delegates[a.Name] = a.ApproveLimits
			}
		}
	}
	colors := map[string]string{}
	for name, c := range f.Colors {
		c = strings.ToLower(strings.TrimSpace(c))
		if strings.TrimSpace(name) == "" || !colorRE.MatchString(c) {
			return nil, nil, fmt.Errorf("tokens file: colors: %q: %q must be #rrggbb", name, c)
		}
		colors[strings.TrimSpace(name)] = c
	}
	return entries, colors, nil
}

// HasOrchestrator reports whether any token has the orchestrator role.
func (ts *TokenStore) HasOrchestrator() bool {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	for _, e := range ts.entries {
		if e.principal.Orchestrator {
			return true
		}
	}
	return false
}

// Authenticate compares the token's hash against every entry in constant time.
func (ts *TokenStore) Authenticate(token string) (Principal, bool) {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if token == "" {
		return Principal{}, false
	}
	sum := sha256.Sum256([]byte(token))
	var found Principal
	ok := false
	for _, e := range ts.entries {
		if subtle.ConstantTimeCompare(sum[:], e.hash) == 1 {
			found, ok = e.principal, true
		}
	}
	return found, ok
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewToken returns a random token with 256 bits of entropy.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "ajq_" + base64.RawURLEncoding.EncodeToString(b), nil
}

// WriteNewToken creates a new token, writes it to path (mode 0600, never
// overwriting an existing file) and returns only its SHA-256 hash, so the
// token value need not be shown to anyone, including an AI doing the setup.
func WriteNewToken(path string) (string, error) {
	tok, err := NewToken()
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(tok + "\n"); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return HashToken(tok), nil
}

// Workers lists the tokens with the worker scope, sorted by name.
func (ts *TokenStore) Workers() []Worker {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := []Worker{}
	for _, e := range ts.entries {
		if e.principal.Has(ScopeWorker) {
			dn := e.displayName
			if dn == "" {
				dn = e.principal.Name
			}
			out = append(out, Worker{Name: e.principal.Name, DisplayName: dn})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// IsWorker reports whether name is a token with the worker scope.
func (ts *TokenStore) IsWorker(name string) bool {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	for _, e := range ts.entries {
		if e.principal.Name == name && e.principal.Has(ScopeWorker) {
			return true
		}
	}
	return false
}

// Route decides which worker runs a new job. A named target must be a
// registered worker. Without one, the job goes to the only registered worker
// (so a single-machine setup needs no extra settings); with two or more, the
// caller must choose, and the error lists the choices. Workers are counted
// from the tokens file, not from who is connected, so the answer does not
// change while a machine sleeps.
func (ts *TokenStore) Route(target string) (string, error) {
	if target != "" {
		if !ts.IsWorker(target) {
			return "", fmt.Errorf("target_worker %q is not a registered worker (a token with the worker scope)", target)
		}
		return target, nil
	}
	ws := ts.Workers()
	switch len(ws) {
	case 0:
		return "", fmt.Errorf("no worker is registered (add a token with the worker scope)")
	case 1:
		return ws[0].Name, nil
	}
	names := make([]string, len(ws))
	for i, w := range ws {
		names[i] = w.Name
		if w.DisplayName != w.Name {
			names[i] = w.DisplayName + " (" + w.Name + ")"
		}
	}
	return "", fmt.Errorf("target_worker is required when several workers are registered: %s", strings.Join(names, ", "))
}

// Colors returns the badge colours set in the tokens file (name -> #rrggbb).
func (ts *TokenStore) Colors() map[string]string {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make(map[string]string, len(ts.colors))
	for k, v := range ts.colors {
		out[k] = v
	}
	return out
}

// CheckJSONKeys rejects null and duplicate keys in configuration and tool inputs.
func CheckJSONKeys(b []byte) error {
	return checkKeys(json.NewDecoder(bytes.NewReader(b)))
}

// encoding/json otherwise merges repeated objects, including case variants.
func checkKeys(d *json.Decoder) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return fmt.Errorf("null is not allowed")
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if tok == json.Delim('{') {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid key")
			}
			name = strings.ToUpper(strings.ToLower(name)) // include Unicode aliases of ASCII keys
			if seen[name] {
				return fmt.Errorf("duplicate JSON key")
			}
			seen[name] = true
		}
		if err := checkKeys(d); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func (l *ApproveLimits) valid() bool {
	if len(l.Requesters) == 0 || len(l.Requesters) != len(l.Destinations) || l.MaxAttempts < 1 || l.MaxAttempts > 20 {
		return false
	}
	seen := map[string]bool{}
	for _, r := range l.Requesters {
		if !nameRE.MatchString(r) || seen[r] || len(l.Destinations[r]) == 0 {
			return false
		}
		seen[r] = true
		for _, d := range l.Destinations[r] {
			if !nameRE.MatchString(d.TargetWorker) || strings.TrimSpace(d.Workdir) == "" {
				return false
			}
		}
	}
	allowed := func(values []string, options ...string) bool {
		if len(values) == 0 {
			return false
		}
		for _, v := range values {
			if !slices.Contains(options, v) {
				return false
			}
		}
		return true
	}
	// Delegated approval covers only read_only proposals (ADR-0012). Widening
	// this needs a new ADR, not a config edit.
	return allowed(l.Permissions, "read_only") && allowed(l.Tiers, "light", "standard", "deep") && allowed(l.Agents, "claude", "codex", "agy")
}
