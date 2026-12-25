package auth

import (
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestAuthenticate(t *testing.T) {
	tok := "ajq_dummy-token-for-tests"
	cfg := `{"version":1,"tokens":[{"name":"worker-1","sha256":"` + HashToken(tok) + `","scopes":["worker"]}]}`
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
		"unknown scope":  `{"version":1,"tokens":[{"name":"a","sha256":"` + h + `","scopes":["root"]}]}`,
		"bad hash":       `{"version":1,"tokens":[{"name":"a","sha256":"abc","scopes":["worker"]}]}`,
		"duplicate name": `{"version":1,"tokens":[{"name":"a","sha256":"` + h + `","scopes":["worker"]},{"name":"a","sha256":"` + HashToken("y") + `","scopes":["worker"]}]}`,
		"no scopes":      `{"version":1,"tokens":[{"name":"a","sha256":"` + h + `","scopes":[]}]}`,
		"empty":          `{"version":1,"tokens":[]}`,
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
	cfg := `{"version":1,"tokens":[
		{"name":"reed","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]},
		{"name":"win-worker","display_name":"MV","sha256":"` + HashToken("b") + `","scopes":["worker"]},
		{"name":"ubuntu-worker","sha256":"` + HashToken("c") + `","scopes":["worker"]}]}`
	ts, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	got := ts.Workers()
	want := []Worker{{Name: "ubuntu-worker", DisplayName: "ubuntu-worker"}, {Name: "win-worker", DisplayName: "MV"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Workers() = %+v, want %+v (sorted, name as fallback)", got, want)
	}
	if !ts.IsWorker("win-worker") || ts.IsWorker("reed") || ts.IsWorker("nobody") {
		t.Fatalf("IsWorker is wrong")
	}
	bad := `{"version":1,"tokens":[{"name":"w","display_name":"two\nlines","sha256":"` + HashToken("b") + `","scopes":["worker"]}]}`
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatalf("multi-line display_name accepted")
	}
}

func tokensWithWorkers(t *testing.T, workers ...string) *TokenStore {
	t.Helper()
	cfg := `{"version":1,"tokens":[{"name":"reed","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]}`
	for i, w := range workers {
		cfg += `,{"name":"` + w + `","display_name":"` + strings.ToUpper(w) + `","sha256":"` + HashToken(w+string(rune('0'+i))) + `","scopes":["worker"]}`
	}
	ts, err := Parse([]byte(cfg + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

// With one registered worker a job may leave target_worker out and goes to
// that worker, so a single-machine setup needs no extra settings. With two or
// more, the job must say which, and the error names the choices.
func TestRoute(t *testing.T) {
	one := tokensWithWorkers(t, "dw")
	if got, err := one.Route(""); err != nil || got != "dw" {
		t.Fatalf("one worker, no target: %q, %v", got, err)
	}
	two := tokensWithWorkers(t, "mv", "dw")
	_, err := two.Route("")
	if err == nil || !strings.Contains(err.Error(), "MV (mv)") || !strings.Contains(err.Error(), "DW (dw)") {
		t.Fatalf("two workers, no target: err = %v, want one naming MV (mv) and DW (dw)", err)
	}
	if got, err := two.Route("mv"); err != nil || got != "mv" {
		t.Fatalf("two workers, target mv: %q, %v", got, err)
	}
	for _, bad := range []string{"nobody", "reed"} {
		if _, err := two.Route(bad); err == nil {
			t.Errorf("Route(%q) accepted", bad)
		}
	}
	if _, err := tokensWithWorkers(t).Route(""); err == nil {
		t.Error("no workers registered, no target: accepted")
	}
}

// The admin scope and tokens.json workdirs were withdrawn (ADR-0007 addendum 3): an
// unknown scope still fails loudly, and a leftover workdirs key is rejected.
func TestWithdrawnSettings(t *testing.T) {
	if _, err := Parse([]byte(`{"version":1,"tokens":[{"name":"r","sha256":"` + HashToken("a") + `","scopes":["jobs:read","admin"]}]}`)); err == nil {
		t.Error("admin scope accepted")
	}
	_, err := Parse([]byte(`{"version":1,"tokens":[{"name":"w","sha256":"` + HashToken("a") + `","scopes":["worker"],"workdirs":["C:\\x"]}]}`))
	if err == nil {
		t.Fatal("accepted withdrawn workdirs")
	}

}

// Badge colours can be set per name (requester, agent or worker token) in the
// tokens file's "colors"; anything unset keeps the UI's automatic colour.
func TestColors(t *testing.T) {
	tok := `"version":1,"tokens":[{"name":"r","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]}]`
	ts, err := Parse([]byte(`{` + tok + `,"colors":{"r":"#3F6FD8","claude":" #d4702a "}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"r": "#3f6fd8", "claude": "#d4702a"}
	if got := ts.Colors(); !reflect.DeepEqual(got, want) {
		t.Errorf("Colors = %v, want %v", got, want)
	}
	plain, err := Parse([]byte(`{` + tok + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := plain.Colors(); len(got) != 0 {
		t.Errorf("no colors: %v", got)
	}
	for _, bad := range []string{`{"r":"red"}`, `{"r":"#12345"}`, `{"r":"#1234567"}`, `{"r":"#12345g"}`, `{"":"#123456"}`, `{"r":"url(x)"}`} {
		if _, err := Parse([]byte(`{` + tok + `,"colors":` + bad + `}`)); err == nil {
			t.Errorf("colors %s accepted", bad)
		}
	}
}

func TestTokens(t *testing.T) {
	cfg := `{"version":1,"tokens":[{"name":"z","display_name":"Machine","sha256":"` + HashToken("z") + `","scopes":["worker","jobs:read"]},{"name":"a","sha256":"` + HashToken("a") + `","scopes":["jobs:read"]}],"colors":{"z":"#abcdef"}}`
	ts, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	want := []TokenInfo{
		{Name: "a", DisplayName: "a", Scopes: []string{ScopeRead}},
		{Name: "z", DisplayName: "Machine", Scopes: []string{ScopeRead, ScopeWorker}, Worker: true, Color: "#abcdef"},
	}
	if got := ts.Tokens(); !reflect.DeepEqual(got, want) {
		t.Fatal("unexpected token metadata")
	}
	if reflect.TypeOf(TokenInfo{}).NumField() != 5 {
		t.Fatal("TokenInfo must contain only the five metadata fields")
	}
}

func TestApprovalConfig(t *testing.T) {
	const limits = `"approve_limits":{"requesters":["mcp-dots"],"permissions":["read_only"],"require_reason":true,"destinations":{"mcp-dots":[{"target_worker":"win-worker","workdir":"/work/x"}]},"tiers":["standard"],"agents":["claude"],"max_attempts":3}`
	others := `{"name":"mcp-dots","profile":"mcp","max_pending":1,"sha256":"` + HashToken("dummy-mcp") + `","scopes":["jobs:read","jobs:propose"]},` +
		`{"name":"muse","sha256":"` + HashToken("dummy-muse") + `","scopes":["jobs:read","jobs:propose"]},`
	cfg := func(scope, field string) string {
		return `{"version":1,"tokens":[` + others + `{"name":"delegate","sha256":"` + HashToken("dummy") + `","scopes":["` + scope + `"],` + field + `}]}`
	}
	// Delegated approval covers only read_only proposals from MCP participants (ADR-0012).
	for _, change := range [][2]string{{`["read_only"]`, `["read_only","workspace_write"]`}, {`["read_only"]`, `["workspace_write"]`}, {`"mcp-dots"`, `"muse"`}, {`"mcp-dots"`, `"unknown"`}, {"true", "null"}, {`["standard"]`, "[]"}, {`"standard"`, `"unknown"`}, {`"claude"`, `"other"`}, {`"read_only"`, `"root"`}, {`"/work/x"`, `" "`}, {`"max_attempts":3`, `"max_attempts":0`}, {`"max_attempts":3`, `"max_attempts":3,"MAX_ATTEMPTS":2`}, {`"mcp-dots":[`, `"other":[`}, {`"approve_limits":`, `"approve_unlimited":true,"approve_limits":`}} {
		bad := strings.ReplaceAll(limits, change[0], change[1])
		if _, err := Parse([]byte(cfg(ScopeApprove, bad))); err == nil {
			t.Errorf("accepted change %v", change)
		}
	}
	for _, scope := range []string{ScopeRead, ScopeApprove} {
		if _, err := Parse([]byte(cfg(scope, limits))); err != nil {
			t.Fatal(err)
		}
	}
	for _, scope := range []string{ScopeCreate, ScopePropose, ScopeCancel, ScopeTokensWrite, ScopeWorker, ScopeModelsWrite} {
		if _, err := Parse([]byte(cfg(scope, limits))); err == nil {
			t.Errorf("accepted %s", scope)
		}
	}
	for i, bad := range []string{cfg(ScopeApprove, `"approve_limits":null`), cfg(ScopeApprove, `"approve_limit":{}`), cfg(ScopeApprove, `"approve_limits":{"require_reasons":true}`), `{"note":true,` + cfg(ScopeRead, limits)[1:], cfg(ScopeRead, limits) + `{}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted invalid config %d", i)
		}
	}
}

func TestMCPConfig(t *testing.T) {
	base := `{"version":1,"tokens":[{"name":"external","sha256":"` + HashToken("dummy") + `","scopes":["jobs:read","jobs:propose"],"profile":"mcp","max_pending":1}]}`
	for _, change := range [][2]string{{"mcp", "unknown"}, {"jobs:read", "jobs:create"}, {"pending\":1", "pending\":0"}, {`"profile":"mcp"`, `"profile":"x","PROFILE":"mcp"`}, {`"max_pending":1`, `"max_pending":1},{"name":"other","scopes":["jobs:read"],"sha256":"` + HashToken("dummy") + `"`}} {
		if _, err := Parse([]byte(strings.Replace(base, change[0], change[1], 1))); err == nil {
			t.Error("accepted invalid profile", change[0])
		}
	}
}

func TestApprovalVersion(t *testing.T) {
	base := `{"version":1,"tokens":[{"name":"owner","sha256":"` + HashToken("dummy") + `","scopes":["jobs:approve"],"approve_unlimited":true}]}`
	if _, err := Parse([]byte(base)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(base, `"version":1,`, "", 1), strings.Replace(base, `"version":1`, `"version":2`, 1), strings.Replace(base, `,"approve_unlimited":true`, "", 1), strings.Replace(base, "true", "false", 1), strings.Replace(base, "true", "null", 1)} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Error("invalid approval accepted")
		}
	}
}
