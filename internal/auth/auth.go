// Package auth implements per-principal bearer tokens with scopes.
// Only SHA-256 hashes of tokens are stored in the tokens file.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/X1319RAY/agent-job-queue/internal/workpath"
)

const (
	ScopeRead    = "jobs:read"    // GET /jobs, /jobs/{id}, /agents
	ScopeCreate  = "jobs:create"  // POST /jobs (queued, or awaiting_approval on request)
	ScopePropose = "jobs:propose" // POST /jobs, always awaiting_approval
	ScopeApprove = "jobs:approve" // POST /jobs/{id}/approve
	ScopeCancel  = "jobs:cancel"  // POST /jobs/{id}/cancel
	ScopeWorker  = "worker"       // claim, heartbeat, complete, fail
	ScopeAdmin   = "admin"        // PUT /workers/{name}: edit worker settings in the tokens file
)

var knownScopes = map[string]bool{
	ScopeRead: true, ScopeCreate: true, ScopePropose: true,
	ScopeApprove: true, ScopeCancel: true, ScopeWorker: true, ScopeAdmin: true,
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

type Principal struct {
	Name   string
	Scopes map[string]bool
}

func (p Principal) Has(scope string) bool { return p.Scopes[scope] }

type entry struct {
	principal   Principal
	scopes      []string // as written in the file, to save them back unchanged
	displayName string
	workdirs    []string // folders this worker may run in; empty means not declared
	hash        []byte
}

// Worker is a token with the worker scope. DisplayName is the short name
// people know the machine by (e.g. "MV"); it defaults to Name.
type Worker struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Workdirs    []string `json:"workdirs"` // where jobs are routed to this worker; empty: not declared
}

// TokenStore is safe for concurrent use. Worker settings can change at run
// time (SetWorker); tokens and scopes cannot.
type TokenStore struct {
	mu      sync.RWMutex
	entries []entry
	path    string // the file to save to; "" when parsed from bytes
}

type fileFormat struct {
	Tokens []struct {
		Name        string   `json:"name"`
		DisplayName string   `json:"display_name"`
		Workdirs    []string `json:"workdirs"`
		SHA256      string   `json:"sha256"`
		Scopes      []string `json:"scopes"`
	} `json:"tokens"`
}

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
	var f fileFormat
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("tokens file: %w", err)
	}
	if len(f.Tokens) == 0 {
		return nil, fmt.Errorf("tokens file: no tokens defined")
	}
	ts := &TokenStore{}
	seen := map[string]bool{}
	for _, t := range f.Tokens {
		if !nameRE.MatchString(t.Name) {
			return nil, fmt.Errorf("tokens file: invalid name %q", t.Name)
		}
		if seen[t.Name] {
			return nil, fmt.Errorf("tokens file: duplicate name %q", t.Name)
		}
		seen[t.Name] = true
		h, err := hex.DecodeString(t.SHA256)
		if err != nil || len(h) != sha256.Size {
			return nil, fmt.Errorf("tokens file: %s: sha256 must be 64 hex characters", t.Name)
		}
		if len(t.Scopes) == 0 {
			return nil, fmt.Errorf("tokens file: %s: scopes must not be empty", t.Name)
		}
		p := Principal{Name: t.Name, Scopes: map[string]bool{}}
		for _, s := range t.Scopes {
			if !knownScopes[s] {
				return nil, fmt.Errorf("tokens file: %s: unknown scope %q", t.Name, s)
			}
			p.Scopes[s] = true
		}
		if err := checkDisplayName(t.DisplayName); err != nil {
			return nil, fmt.Errorf("tokens file: %s: %w", t.Name, err)
		}
		if len(t.Workdirs) > 0 && !p.Has(ScopeWorker) {
			return nil, fmt.Errorf("tokens file: %s: workdirs is only for tokens with the worker scope", t.Name)
		}
		for _, wd := range t.Workdirs {
			if !workpath.IsAbs(wd) {
				return nil, fmt.Errorf("tokens file: %s: workdirs entries must be absolute paths: %q", t.Name, wd)
			}
		}
		ts.entries = append(ts.entries, entry{principal: p, scopes: t.Scopes, displayName: strings.TrimSpace(t.DisplayName),
			workdirs: t.Workdirs, hash: h})
	}
	return ts, nil
}

// Authenticate compares the token's hash against every entry in constant time.
func (ts *TokenStore) Authenticate(token string) (Principal, bool) {
	if token == "" {
		return Principal{}, false
	}
	sum := sha256.Sum256([]byte(token))
	ts.mu.RLock()
	defer ts.mu.RUnlock()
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
			out = append(out, Worker{Name: e.principal.Name, DisplayName: dn, Workdirs: append([]string{}, e.workdirs...)})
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

// Route decides which worker runs a job in workdir. A named target must be a
// worker and, if it declares workdirs, must hold workdir. Without a target,
// the one worker whose workdirs hold workdir is chosen; several candidates
// are an error, so two machines with the same folders never race for a job.
// If no worker holds workdir but some declare no workdirs (older tokens
// files), the job is left open ("") as before.
func (ts *TokenStore) Route(target, workdir string) (string, error) {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if target != "" {
		for _, e := range ts.entries {
			if e.principal.Name != target || !e.principal.Has(ScopeWorker) {
				continue
			}
			if len(e.workdirs) > 0 && !workpath.Within(workdir, e.workdirs) {
				return "", fmt.Errorf("target_worker %q does not have workdir %q in its workdirs", target, workdir)
			}
			return target, nil
		}
		return "", fmt.Errorf("target_worker %q is not a registered worker (a token with the worker scope)", target)
	}
	var hits []string
	undeclared := false
	for _, e := range ts.entries {
		if !e.principal.Has(ScopeWorker) {
			continue
		}
		if len(e.workdirs) == 0 {
			undeclared = true
		} else if workpath.Within(workdir, e.workdirs) {
			hits = append(hits, e.principal.Name)
		}
	}
	sort.Strings(hits)
	switch {
	case len(hits) == 1:
		return hits[0], nil
	case len(hits) > 1:
		return "", fmt.Errorf("workdir %q is in the workdirs of several workers (%s); set target_worker", workdir, strings.Join(hits, ", "))
	case undeclared:
		return "", nil
	default:
		return "", fmt.Errorf("no worker has workdir %q in its workdirs", workdir)
	}
}

func checkDisplayName(dn string) error {
	if len([]rune(dn)) > 32 || strings.ContainsAny(dn, "\r\n") {
		return fmt.Errorf("display_name must be one line of at most 32 characters")
	}
	return nil
}

// ErrNotWorker is returned by SetWorker for a name that is not a worker token.
var ErrNotWorker = errors.New("not a worker")

// ErrInvalid wraps SetWorker's errors about the values given.
var ErrInvalid = errors.New("invalid worker settings")

// maxWorkdirs bounds one worker's workdirs list.
const maxWorkdirs = 64

// SetWorker replaces a worker's display name and workdirs. Entries are
// trimmed, empty ones dropped and duplicates removed; each must be an
// absolute path. The tokens file (if the store was loaded from one) is
// rewritten first, so memory and file never disagree. Token hashes and
// scopes cannot be changed here.
func (ts *TokenStore) SetWorker(name, displayName string, workdirs []string) (Worker, error) {
	displayName = strings.TrimSpace(displayName)
	if err := checkDisplayName(displayName); err != nil {
		return Worker{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	clean := []string{}
	seen := map[string]bool{}
	for _, wd := range workdirs {
		wd = strings.TrimSpace(wd)
		if wd == "" || seen[wd] {
			continue
		}
		if !workpath.IsAbs(wd) {
			return Worker{}, fmt.Errorf("%w: workdirs entries must be absolute paths: %q", ErrInvalid, wd)
		}
		seen[wd] = true
		clean = append(clean, wd)
	}
	if len(clean) > maxWorkdirs {
		return Worker{}, fmt.Errorf("%w: at most %d workdirs", ErrInvalid, maxWorkdirs)
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()
	i := slices.IndexFunc(ts.entries, func(e entry) bool { return e.principal.Name == name })
	if i < 0 || !ts.entries[i].principal.Has(ScopeWorker) {
		return Worker{}, fmt.Errorf("%w: %q", ErrNotWorker, name)
	}
	next := slices.Clone(ts.entries)
	next[i].displayName, next[i].workdirs = displayName, clean
	if ts.path != "" {
		if err := saveFile(ts.path, next); err != nil {
			return Worker{}, err
		}
	}
	ts.entries = next
	dn := displayName
	if dn == "" {
		dn = name
	}
	return Worker{Name: name, DisplayName: dn, Workdirs: append([]string{}, clean...)}, nil
}

// saveFile writes the tokens file through a temporary file and a rename, so a
// crash leaves either the old or the new file, never half of one.
func saveFile(path string, entries []entry) error {
	type token struct {
		Name        string   `json:"name"`
		DisplayName string   `json:"display_name,omitempty"`
		Workdirs    []string `json:"workdirs,omitempty"`
		SHA256      string   `json:"sha256"`
		Scopes      []string `json:"scopes"`
	}
	var f struct {
		Tokens []token `json:"tokens"`
	}
	for _, e := range entries {
		f.Tokens = append(f.Tokens, token{Name: e.principal.Name, DisplayName: e.displayName, Workdirs: e.workdirs,
			SHA256: hex.EncodeToString(e.hash), Scopes: e.scopes})
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tokens-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
