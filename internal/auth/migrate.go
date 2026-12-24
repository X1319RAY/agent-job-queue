package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// MigrateFile upgrades an unversioned copy. Never infer unlimited approval
// from an existing scope, or replace a delegate's policy.
func MigrateFile(in, out, owner string) error {
	b, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	if err := checkKeys(json.NewDecoder(bytes.NewReader(b))); err != nil {
		return err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return err
	}
	for k := range top {
		if strings.EqualFold(k, "version") {
			return fmt.Errorf("expected an unversioned file")
		}
	}
	var tokens []map[string]json.RawMessage
	if err := json.Unmarshal(top["tokens"], &tokens); err != nil {
		return err
	}
	found := false
	for _, t := range tokens {
		var name string
		var scopes []string
		if err := json.Unmarshal(t["name"], &name); err != nil {
			return err
		}
		if owner == "" || name != owner {
			continue
		}
		if err := json.Unmarshal(t["scopes"], &scopes); err != nil {
			return err
		}
		if !slices.Contains(scopes, ScopeApprove) || t["approve_limits"] != nil || t["approve_unlimited"] != nil {
			return fmt.Errorf("expected an owner with jobs:approve and no existing policy")
		}
		t["approve_unlimited"] = json.RawMessage("true")
		found = true
	}
	if owner != "" && !found {
		return fmt.Errorf("unknown owner")
	}
	top["version"] = json.RawMessage("1")
	top["tokens"], err = json.Marshal(tokens)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	if _, err = Parse(data); err != nil {
		return err
	}
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(out)
	}
	return err
}
