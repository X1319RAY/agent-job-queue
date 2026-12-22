package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

var ErrTokenNotFound = errors.New("token name not found")

// SetDisplayName updates only the label of the registered identity.
// Labels may coincide because routing and authentication use the name.
func (ts *TokenStore) SetDisplayName(name, label string) error {
	if !nameRE.MatchString(name) {
		return invalid("invalid name")
	}
	if !utf8.ValidString(label) || strings.ContainsFunc(label, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || unicode.Is(unicode.Bidi_Control, r)
	}) {
		return invalid("display_name must be one line without control characters")
	}
	label = strings.TrimSpace(label)
	if utf8.RuneCountInString(label) > 32 {
		return invalid("display_name must be at most 32 characters")
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.path == "" {
		return errors.New("tokens: no tokens file to write to")
	}
	old, err := os.ReadFile(ts.path)
	if err != nil {
		return err
	}
	if _, _, err := parse(old); err != nil {
		return fmt.Errorf("tokens file no longer loads: %w", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(old, &top); err != nil {
		return err
	}
	var tokens []json.RawMessage
	if err := json.Unmarshal(top["tokens"], &tokens); err != nil {
		return err
	}
	found := false
	for i, raw := range tokens {
		var id struct{ Name string }
		if err := json.Unmarshal(raw, &id); err != nil {
			return err
		}
		if id.Name != name {
			continue
		}
		var token map[string]json.RawMessage
		if err := json.Unmarshal(raw, &token); err != nil {
			return err
		}
		// JSON field matching in Parse is case-insensitive.
		for key := range token {
			if strings.EqualFold(key, "display_name") {
				delete(token, key)
			}
		}
		if label != "" {
			token["display_name"], _ = json.Marshal(label)
		}
		tokens[i], err = json.Marshal(token)
		if err != nil {
			return err
		}
		found = true
		break
	}
	if !found {
		return ErrTokenNotFound
	}
	top["tokens"], err = json.Marshal(tokens)
	if err != nil {
		return err
	}
	next, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	next = append(next, '\n')
	entries, colors, err := parse(next)
	if err != nil {
		return err
	}
	if err := replaceFile(ts.path, next); err != nil {
		return err
	}
	ts.entries, ts.colors = entries, colors
	return nil
}
