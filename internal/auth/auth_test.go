package auth

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestAuthenticate(t *testing.T) {
	tok := "ajq_dummy-token-for-tests"
	cfg := `{"tokens":[{"name":"worker-1","sha256":"` + HashToken(tok) + `","scopes":["worker"]}]}`
	ts, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := ts.Authenticate(tok)
	if !ok || p.Name != "worker-1" || !p.Has(ScopeWorker) || p.Has(ScopeApprove) {
		t.Fatalf("principal = %+v ok=%v", p, ok)
	}
	if _, ok := ts.Authenticate("wrong"); ok {
		t.Fatalf("wrong token accepted")
	}
	if _, ok := ts.Authenticate(""); ok {
		t.Fatalf("empty token accepted")
	}
}

func TestParseRejectsBadConfig(t *testing.T) {
	h := HashToken("x")
	cases := map[string]string{
		"unknown scope":  `{"tokens":[{"name":"a","sha256":"` + h + `","scopes":["root"]}]}`,
		"bad hash":       `{"tokens":[{"name":"a","sha256":"abc","scopes":["worker"]}]}`,
		"duplicate name": `{"tokens":[{"name":"a","sha256":"` + h + `","scopes":["worker"]},{"name":"a","sha256":"` + HashToken("y") + `","scopes":["worker"]}]}`,
		"no scopes":      `{"tokens":[{"name":"a","sha256":"` + h + `","scopes":[]}]}`,
		"empty":          `{"tokens":[]}`,
	}
	for name, cfg := range cases {
		if _, err := Parse([]byte(cfg)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestNewToken(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewToken()
	if a == b || !strings.HasPrefix(a, "ajq_") || len(a) < 40 {
		t.Fatalf("tokens %q %q", a, b)
	}
}

func TestExampleTokensFileParses(t *testing.T) {
	if _, err := LoadFile("../../examples/tokens.example.json"); err != nil {
		t.Fatal(err)
	}
}

func TestWriteNewToken(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/w.token"
	hash, err := WriteNewToken(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	tok := strings.TrimSpace(string(b))
	if !strings.HasPrefix(tok, "ajq_") || HashToken(tok) != hash {
		t.Fatalf("file holds %q, hash %s", tok, hash)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(p)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", st.Mode().Perm())
		}
	}
	// Never overwrite an existing token file.
	if _, err := WriteNewToken(p); err == nil {
		t.Fatalf("existing token file was overwritten")
	}
}

// Workers are the tokens with the worker scope; display_name is optional.
func TestWorkers(t *testing.T) {
	cfg := `{"tokens":[
		{"name":"reed","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]},
		{"name":"win-worker","display_name":"MV","sha256":"` + HashToken("b") + `","scopes":["worker"]},
		{"name":"ubuntu-worker","sha256":"` + HashToken("c") + `","scopes":["worker"]}]}`
	ts, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	got := ts.Workers()
	want := []Worker{{Name: "ubuntu-worker", DisplayName: "ubuntu-worker"}, {Name: "win-worker", DisplayName: "MV"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Workers() = %+v, want %+v (sorted, name as fallback)", got, want)
	}
	if !ts.IsWorker("win-worker") || ts.IsWorker("reed") || ts.IsWorker("nobody") {
		t.Fatalf("IsWorker is wrong")
	}
	bad := `{"tokens":[{"name":"w","display_name":"two\nlines","sha256":"` + HashToken("b") + `","scopes":["worker"]}]}`
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatalf("multi-line display_name accepted")
	}
}
