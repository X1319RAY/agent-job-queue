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

func routeTokens(t *testing.T, workers string) *TokenStore {
	t.Helper()
	ts, err := Parse([]byte(`{"tokens":[{"name":"reed","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]},` + workers + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func workerJSON(name, hashOf, workdirs string) string {
	return `{"name":"` + name + `","sha256":"` + HashToken(hashOf) + `","scopes":["worker"],"workdirs":` + workdirs + `}`
}

// A job without target_worker goes to the one worker whose workdirs hold its
// workdir; two candidates, or none, is an error rather than a race.
func TestRoute(t *testing.T) {
	ts := routeTokens(t, workerJSON("mv", "b", `["C:\\ajq\\work"]`)+","+
		workerJSON("dw", "c", `["/home/me/work"]`)+","+
		workerJSON("mv2", "d", `["D:\\other"]`))
	cases := []struct {
		target, workdir, want string
		ok                    bool
	}{
		{"", `c:\AJQ\work\repo`, "mv", true},
		{"", "/home/me/work", "dw", true},
		{"", "/srv/elsewhere", "", false},
		{"mv", `C:\ajq\work`, "mv", true},
		{"dw", `C:\ajq\work`, "", false}, // aimed at a machine that cannot see the folder
		{"nobody", `C:\ajq\work`, "", false},
		{"reed", `C:\ajq\work`, "", false},
	}
	for _, c := range cases {
		got, err := ts.Route(c.target, c.workdir)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("Route(%q, %q) = %q, %v; want %q ok=%v", c.target, c.workdir, got, err, c.want, c.ok)
		}
	}

	same := routeTokens(t, workerJSON("pc1", "b", `["C:\\ajq\\work"]`)+","+workerJSON("pc2", "c", `["C:\\ajq"]`))
	if got, err := same.Route("", `C:\ajq\work\x`); err == nil {
		t.Errorf("two workers with the same folder: routed to %q, want an error", got)
	}
	if got, err := same.Route("pc2", `C:\ajq\work\x`); err != nil || got != "pc2" {
		t.Errorf("explicit target among equals = %q, %v", got, err)
	}
}

// Workers without workdirs (older tokens files) leave unmatched jobs open,
// as before, so existing setups keep working.
func TestRouteWithoutWorkdirsStaysOpen(t *testing.T) {
	ts := routeTokens(t, `{"name":"w","sha256":"`+HashToken("b")+`","scopes":["worker"]}`)
	if got, err := ts.Route("", `C:\anything`); err != nil || got != "" {
		t.Fatalf("Route = %q, %v; want open", got, err)
	}
	if got, err := ts.Route("w", `C:\anything`); err != nil || got != "w" {
		t.Fatalf("Route(w) = %q, %v", got, err)
	}
}

func TestWorkdirsMustBeAbsolute(t *testing.T) {
	if _, err := Parse([]byte(`{"tokens":[` + workerJSON("w", "b", `["work"]`) + `]}`)); err == nil {
		t.Fatal("relative workdir accepted")
	}
	if _, err := Parse([]byte(`{"tokens":[{"name":"r","sha256":"` + HashToken("b") + `","scopes":["jobs:read"],"workdirs":["/x"]}]}`)); err == nil {
		t.Fatal("workdirs on a non-worker token accepted")
	}
}
