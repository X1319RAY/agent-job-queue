package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

const discord = "https://discord.com/api/webhooks/123/abcDEF_-xyz9"

func TestValidate(t *testing.T) {
	for _, ok := range []Config{{}, {Kind: KindDiscord, URL: discord}, {Kind: KindSlack, URL: "https://hooks.slack.com/services/T1/B2/c3"},
		{Kind: KindDiscord, URL: discord, UIURL: "https://ajq.example/ui/"}} {
		if err := Validate(ok); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for _, bad := range []Config{{Kind: KindDiscord, URL: "http://discord.com/api/webhooks/1/a"},
		{Kind: KindDiscord, URL: "https://evil.example/api/webhooks/1/a"},
		{Kind: KindSlack, URL: discord}, {Kind: "teams", URL: discord}, {Kind: KindDiscord},
		{Kind: KindDiscord, URL: discord + "?x=1"}, {UIURL: "javascript:alert(1)"}} {
		if err := Validate(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestSettingsFileIsPrivateAndViewHidesURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify.json")
	s, err := Load(path)
	if err != nil || s.View().Configured {
		t.Fatalf("missing file: %+v, %v", s.View(), err)
	}
	if err := s.Set(Config{Kind: KindDiscord, URL: discord, UIURL: "https://ajq.example/ui/"}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || (fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Fatalf("file mode = %v, %v", fi.Mode(), err)
	}
	v := s.View()
	b, _ := json.Marshal(v)
	if !v.Configured || strings.Contains(string(b), "abcDEF") || !strings.HasSuffix(v.URLHint, "xyz9") {
		t.Fatalf("view = %s", b)
	}
	again, err := Load(path)
	if err != nil || again.Get().URL != discord {
		t.Fatalf("reload = %+v, %v", again.Get(), err)
	}
	if err := s.Set(Config{Kind: KindDiscord, URL: "https://evil.example/x"}); err == nil || s.Get().URL != discord {
		t.Fatal("an invalid setting replaced the valid one")
	}
}

func TestTextCarriesNoFreeText(t *testing.T) {
	got := Text(store.Notice{Kind: store.NoticeApproval, JobID: "01234567-89ab", CreatedBy: "muse", Agent: "claude",
		Permission: "workspace_write", Ops: []string{"push"}}, "https://ajq.example/ui/")
	if !strings.Contains(got, "承認待ち") || !strings.Contains(got, "印 push") || !strings.HasSuffix(got, "https://ajq.example/ui/#job=01234567-89ab") {
		t.Fatalf("text = %q", got)
	}
}

func TestNotifierSendsEachNoticeOnce(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	fail := true
	hook := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
	}))
	defer hook.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "jobs.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	creator := auth.Principal{Name: "muse", Scopes: map[string]bool{auth.ScopeCreate: true}}
	nj := store.NewJob{IdempotencyKey: "p", Agent: "claude", Permission: store.PermWorkspaceWrite, Workdir: "/w", Prompt: "secret prompt", Title: "secret title"}
	if _, _, err := st.CreateFor(ctx, nj, creator, true); err != nil {
		t.Fatal(err)
	}
	// The test server stands in for Discord; Set would refuse its address.
	s := &Settings{path: filepath.Join(t.TempDir(), "n.json"), cfg: Config{Kind: KindDiscord, URL: hook.URL}}
	n := &Notifier{Store: st, Settings: s, Client: hook.Client()}

	if err := n.Tick(ctx); err == nil || strings.Contains(err.Error(), hook.URL) {
		t.Fatalf("failed delivery: err = %v (must not name the URL)", err)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	for i := 0; i < 2; i++ {
		if err := n.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"content"`) || strings.Contains(bodies[0], "secret") {
		t.Fatalf("bodies = %q", bodies)
	}
	off := &Notifier{Store: st, Settings: &Settings{}, Client: hook.Client()}
	if err := off.Tick(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestProjectIdleText(t *testing.T) {
	line := Text(store.Notice{Reason: store.ReasonProjectIdle, Project: "example-project", Ref: "forward:17"}, "https://example.invalid")
	if !strings.Contains(line, "example-project") || !strings.Contains(line, "forward:17") || strings.Contains(line, "#job=") {
		t.Fatal(line)
	}
}
