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

// writeTokensFile writes a tokens file with one owner token and an unknown
// top-level key, which Issue must keep.
func writeTokensFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tokens.json")
	cfg := `{"note":"kept","tokens":[{"name":"reed","sha256":"` + HashToken("test-owner") + `","scopes":["jobs:read","tokens:write"]}]}`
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
		Note   string            `json:"note"`
		Colors map[string]string `json:"colors"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || f.Note != "kept" || f.Colors["muse"] != "#8e44ad" {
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
	ts, err := Parse([]byte(`{"tokens":[{"name":"a","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]}]}`))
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
