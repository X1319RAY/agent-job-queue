package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var (
	// ErrTokenExists means a token with the requested name is already registered.
	ErrTokenExists = errors.New("a token with this name already exists")
	// ErrInvalidToken wraps the reason an issue request was refused.
	ErrInvalidToken = errors.New("invalid token request")
)

func (r *IssueRequest) UnmarshalJSON(data []byte) error {
	if err := checkKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return err
	}
	type request IssueRequest
	return decodeStrict(data, (*request)(r))
}

// IssueRequest describes a token to create through the owner API.
type IssueRequest struct {
	ApproveUnlimited *bool           `json:"approve_unlimited,omitempty"`
	ApproveLimits    json.RawMessage `json:"approve_limits,omitempty"`
	Name             string          `json:"name"`
	DisplayName      string          `json:"display_name"`
	Scopes           []string        `json:"scopes"`
	Color            string          `json:"color"`
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidToken, fmt.Sprintf(format, a...))
}

// Issue creates a token, adds only its SHA-256 hash to the tokens file and
// starts accepting it at once, without a restart. The file is read again
// first, so edits made by hand since the server started are kept (and take
// effect now too); unknown keys cause validation to fail. The file is
// replaced atomically; if anything fails, neither it nor memory changes.
// The token value is returned only here and is never stored.
func (ts *TokenStore) Issue(req IssueRequest) (string, TokenInfo, error) {
	name := strings.TrimSpace(req.Name)
	if !nameRE.MatchString(name) {
		return "", TokenInfo{}, invalid("name must be 1-64 letters, digits, '.', '_' or '-', starting with a letter or digit")
	}
	dn := strings.TrimSpace(req.DisplayName)
	if len([]rune(dn)) > 32 || strings.ContainsAny(dn, "\r\n") {
		return "", TokenInfo{}, invalid("display_name must be one line of at most 32 characters")
	}
	set := map[string]bool{}
	for _, sc := range req.Scopes {
		if !knownScopes[sc] {
			return "", TokenInfo{}, invalid("unknown scope %q", sc)
		}
		set[sc] = true
	}
	if len(set) == 0 {
		return "", TokenInfo{}, invalid("choose at least one scope")
	}
	scopes := make([]string, 0, len(set))
	for sc := range set {
		scopes = append(scopes, sc)
	}
	sort.Strings(scopes)
	color := strings.ToLower(strings.TrimSpace(req.Color))
	if color != "" && !colorRE.MatchString(color) {
		return "", TokenInfo{}, invalid("color must be #rrggbb")
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.path == "" {
		return "", TokenInfo{}, errors.New("tokens: no tokens file to write to")
	}
	old, err := os.ReadFile(ts.path)
	if err != nil {
		return "", TokenInfo{}, err
	}
	current, _, err := parse(old)
	if err != nil {
		return "", TokenInfo{}, fmt.Errorf("tokens file was edited and no longer loads: %w", err)
	}
	for _, e := range current {
		if e.principal.Name == name {
			return "", TokenInfo{}, ErrTokenExists
		}
	}

	tok, err := NewToken()
	if err != nil {
		return "", TokenInfo{}, err
	}
	next, err := addToken(old, name, dn, HashToken(tok), scopes, color, req)
	if err != nil {
		return "", TokenInfo{}, err
	}
	entries, colors, err := parse(next)
	if err != nil {
		return "", TokenInfo{}, invalid("%v", err)
	}
	if err := replaceFile(ts.path, next); err != nil {
		return "", TokenInfo{}, err
	}
	ts.entries, ts.colors = entries, colors
	if dn == "" {
		dn = name
	}
	return tok, TokenInfo{Name: name, DisplayName: dn, Scopes: scopes, Worker: set[ScopeWorker], Color: color}, nil
}

// addToken appends a token entry (and its colour) to the tokens file's JSON,
// leaving every other key and entry as it was.
func addToken(file []byte, name, displayName, hash string, scopes []string, color string, req IssueRequest) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(file, &top); err != nil {
		return nil, err
	}
	var tokens []json.RawMessage
	if err := json.Unmarshal(top["tokens"], &tokens); err != nil {
		return nil, err
	}
	e, err := json.Marshal(struct {
		ApproveUnlimited *bool           `json:"approve_unlimited,omitempty"`
		ApproveLimits    json.RawMessage `json:"approve_limits,omitempty"`
		Name             string          `json:"name"`
		DisplayName      string          `json:"display_name,omitempty"`
		SHA256           string          `json:"sha256"`
		Scopes           []string        `json:"scopes"`
	}{req.ApproveUnlimited, req.ApproveLimits, name, displayName, hash, scopes})
	if err != nil {
		return nil, err
	}
	if top["tokens"], err = json.Marshal(append(tokens, e)); err != nil {
		return nil, err
	}
	if color != "" {
		colors := map[string]json.RawMessage{}
		if c, ok := top["colors"]; ok {
			if err := json.Unmarshal(c, &colors); err != nil {
				return nil, err
			}
		}
		colors[name], _ = json.Marshal(color)
		if top["colors"], err = json.Marshal(colors); err != nil {
			return nil, err
		}
	}
	flat, err := json.Marshal(top)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, flat, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// replaceFile writes data next to path and renames it over path, keeping the
// file's permission bits.
func replaceFile(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tokens-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
