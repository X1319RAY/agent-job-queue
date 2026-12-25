package auth

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// writeTokensFile writes a tokens file with one owner token and a badge
// colour, which Issue must keep.
func writeTokensFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tokens.json")
	cfg := `{"version":1,"colors":{"reed":"#abcdef"},"tokens":[{"name":"reed","sha256":"` + HashToken("test-owner") + `","scopes":["jobs:read","tokens:write"]}]}`
	if err := os.WriteFile(path, []byte(cfg), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIssue(t *testing.T) {
	path := writeTokensFile(t)
	ts, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A manual edit made after the server started must survive the next issue.
	b, _ := os.ReadFile(path)
	edited := strings.Replace(string(b), `"tokens":[`, `"tokens":[{"name":"manual","sha256":"`+HashToken("test-manual")+`","scopes":["jobs:read"]},`, 1)
	if err := os.WriteFile(path, []byte(edited), 0o640); err != nil {
		t.Fatal(err)
	}

	tok, info, err := ts.Issue(IssueRequest{Name: "muse", DisplayName: " Muse ", Scopes: []string{"jobs:propose", "jobs:read", "jobs:read"}, Color: "#8E44AD"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "ajq_") {
		t.Fatal("issued token has an unexpected form")
	}
	want := TokenInfo{Name: "muse", DisplayName: "Muse", Scopes: []string{ScopePropose, ScopeRead}, Color: "#8e44ad"}
	if info.Name != want.Name || info.DisplayName != want.DisplayName || strings.Join(info.Scopes, ",") != strings.Join(want.Scopes, ",") || info.Color != want.Color || info.Worker {
		t.Fatalf("info = %+v", info)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), tok) {
		t.Fatal("tokens file contains the token value")
	}
	if !strings.Contains(string(raw), HashToken(tok)) {
		t.Fatal("tokens file lacks the new hash")
	}
	var f struct {
		Colors map[string]string `json:"colors"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || f.Colors["reed"] != "#abcdef" || f.Colors["muse"] != "#8e44ad" {
		t.Fatalf("tokens file lost data: %s", raw)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o640 {
			t.Fatalf("mode = %v, want 0640", fi.Mode().Perm())
		}
	}

	// The new token, the manual one and the old one work without a restart.
	for name, tk := range map[string]string{"muse": tok, "manual": "test-manual", "reed": "test-owner"} {
		if p, ok := ts.Authenticate(tk); !ok || p.Name != name {
			t.Errorf("%s: authenticate = %+v %v", name, p, ok)
		}
	}
	if reloaded, err := LoadFile(path); err != nil || len(reloaded.Tokens()) != 3 {
		t.Fatalf("reload: %v", err)
	}
}

func TestIssueRejectsBadRequests(t *testing.T) {
	path := writeTokensFile(t)
	ts, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	for _, tc := range []struct {
		req  IssueRequest
		want error
	}{
		{IssueRequest{Name: "reed", Scopes: []string{"jobs:read"}}, ErrTokenExists},
		{IssueRequest{Name: "bad name", Scopes: []string{"jobs:read"}}, ErrInvalidToken},
		{IssueRequest{Name: "x"}, ErrInvalidToken},
		{IssueRequest{Name: "x", Scopes: []string{"admin"}}, ErrInvalidToken},
		{IssueRequest{Name: "x", Scopes: []string{"jobs:read"}, Color: "red"}, ErrInvalidToken},
		{IssueRequest{Name: "x", Scopes: []string{"jobs:read"}, DisplayName: "a\nb"}, ErrInvalidToken},
		{IssueRequest{Name: "x", Scopes: []string{"jobs:read"}, DisplayName: strings.Repeat("あ", 33)}, ErrInvalidToken},
	} {
		if _, _, err := ts.Issue(tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%+v: err = %v, want %v", tc.req, err, tc.want)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("a rejected request changed the tokens file")
	}
}

func TestIssueNeedsFile(t *testing.T) {
	ts, err := Parse([]byte(`{"version":1,"tokens":[{"name":"a","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ts.Issue(IssueRequest{Name: "b", Scopes: []string{"jobs:read"}}); err == nil {
		t.Fatal("Issue without a tokens file succeeded")
	}
}

func TestIssueConcurrent(t *testing.T) {
	ts, err := LoadFile(writeTokensFile(t))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ts.Authenticate("test-owner")
			ts.Tokens()
			if _, _, err := ts.Issue(IssueRequest{Name: "c" + string(rune('a'+i)), Scopes: []string{"jobs:read"}}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(ts.Tokens()); n != 9 {
		t.Fatalf("tokens = %d, want 9", n)
	}
}

func TestApprovalIssue(t *testing.T) {
	path := writeTokensFile(t)
	ts, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	req := IssueRequest{Name: "owner", Scopes: []string{ScopeApprove}}
	if _, _, err := ts.Issue(req); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("implicit approval: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"name":"owner","scopes":["jobs:approve"],"approve_unlimited":true}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ts.Issue(req); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidDelegateIssue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	cfg := `{"version":1,"tokens":[{"name":"reed","sha256":"` + HashToken("test-owner") + `","scopes":["jobs:read","tokens:write"]},` +
		`{"name":"muse","sha256":"` + HashToken("test-muse") + `","scopes":["jobs:read","jobs:propose"]},` +
		`{"name":"mcp-dots","profile":"mcp","max_pending":1,"sha256":"` + HashToken("test-mcp") + `","scopes":["jobs:read","jobs:propose"]}]}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ts, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(path)
	const policy = `{"requesters":["mcp-dots"],"permissions":["read_only"],"destinations":{"mcp-dots":[{"target_worker":"win","workdir":"/work"}]},"agents":["codex"],"tiers":["light"],"max_attempts":1}`
	// Delegated approval covers only read_only proposals from MCP participants (ADR-0012).
	for _, bad := range []string{"null", "{}", strings.Replace(policy, `["light"]`, "[]", 1), strings.Replace(policy, `"codex"`, `"unknown"`, 1), strings.Replace(policy, `"max_attempts":1`, `"max_attempts":2,"max_attempts":1`, 1), policy,
		strings.Replace(policy, `["read_only"]`, `["read_only","workspace_write"]`, 1), strings.ReplaceAll(policy, `"mcp-dots"`, `"muse"`), strings.ReplaceAll(policy, `"mcp-dots"`, `"nobody"`)} {
		req := IssueRequest{Name: "delegate", Scopes: []string{ScopeApprove}, ApproveLimits: json.RawMessage(bad)}
		if bad == policy {
			req.Scopes = append(req.Scopes, ScopeModelsWrite)
		}
		if _, _, err := ts.Issue(req); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("invalid policy: %v", err)
		}
	}
	data, _ := os.ReadFile(path)
	if string(old) != string(data) {
		t.Fatal("invalid issue changed file")
	}
	if _, _, err := ts.Issue(IssueRequest{Name: "delegate", Scopes: []string{ScopeApprove}, ApproveLimits: json.RawMessage(policy)}); err != nil {
		t.Fatal(err)
	}
}

func TestIssueRejectsEditedConfig(t *testing.T) {
	path := writeTokensFile(t)
	ts, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	for _, bad := range []string{
		strings.Replace(string(b), `"version":1`, `"version":2`, 1),
		strings.Replace(string(b), `"version":1`, `"version":2,"version":1`, 1),
		strings.Replace(string(b), `"tokens":[`, `"tokens":[{"name":"alias","sha256":"`+strings.ToUpper(HashToken("test-owner"))+`","scopes":["jobs:read"]},`, 1),
	} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ts.Issue(IssueRequest{Name: "new", Scopes: []string{ScopeRead}}); err == nil {
			t.Fatal("accepted invalid file")
		}
		if data, _ := os.ReadFile(path); string(data) != bad {
			t.Fatal("changed invalid file")
		}
	}
}
