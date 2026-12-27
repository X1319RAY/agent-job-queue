package adapter

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func TestAgyStatus(t *testing.T) {
	a := NewAgy(nil)
	for _, s := range []string{`{"status":"ERROR","response":"ok"}`, `{}`, `bad`, `{"status":"UNKNOWN"}`} {
		if a.Parse(Run{}, 0, []byte(s), nil, nil).OK {
			t.Fatal(s)
		}
	}
	if a.Parse(Run{}, 1, []byte(`{"status":"SUCCESS","response":"ok"}`), nil, nil).OK {
		t.Fatal("nonzero")
	}
}
func TestAgyPermissions(t *testing.T) {
	for tier, effort := range map[string]string{"light": "low", "standard": "medium", "deep": "high"} {
		for _, write := range []bool{false, true} {
			j := store.Job{Mode: store.ModeResume, AgentSessionID: "id", Tier: tier, Permission: store.PermReadOnly, ResolvedModel: "helium"}
			j.Workdir = filepath.Join(t.TempDir(), "review workspace")
			if write {
				j.Permission = store.PermWorkspaceWrite
			}
			c, err := NewAgy(nil).Build(Run{Job: j, ArtifactDir: "art", Prompt: "--mode auto"})
			args := strings.Join(c.Args, " ")
			if err != nil {
				t.Fatal(err)
			}
			flags := c.Args[:len(c.Args)-2] // Exclude the prompt, which contains --mode.
			mode := slices.Index(flags, "--mode")
			if write && (mode < 0 || flags[mode+1] != "accept-edits") || !write && mode >= 0 {
				t.Fatalf("unexpected mode flags: %v", flags)
			}
			allow, _ := agyPermissions(t, flags)
			if !write {
				want := "read_file(" + filepath.ToSlash(j.Workdir) + "/**)"
				if !slices.Equal(allow, []string{want}) {
					t.Fatalf("allow = %v, want [%s]", allow, want)
				}
			}
			for _, want := range []string{"--sandbox", "--conversation id", "--effort " + effort, "--model helium", "command(*)", "mcp(*)"} {
				if err != nil || !strings.Contains(args, want) || slices.Contains(c.Args, "art") != write || strings.Contains(args, "write_file(*)") == write {
					t.Fatal(c, err)
				}
			}
		}
	}
}

func agyPermissions(t *testing.T, args []string) (allow, deny []string) {
	t.Helper()
	i := slices.Index(args, "--settings")
	if i < 0 {
		t.Fatal(args)
	}
	var s struct {
		Permissions struct{ Allow, Deny []string }
	}
	if err := json.Unmarshal([]byte(args[i+1]), &s); err != nil {
		t.Fatal(err)
	}
	return s.Permissions.Allow, s.Permissions.Deny
}

func TestAgyAllowCommands(t *testing.T) {
	for _, tc := range []struct {
		perm  string
		allow bool
		open  bool // command(*) lifted and the allow list applied
	}{
		{store.PermReadOnly, false, false},
		{store.PermReadOnly, true, false},
		{store.PermWorkspaceWrite, false, false},
		{store.PermWorkspaceWrite, true, true},
	} {
		a := NewAgy(nil)
		a.AllowCommands = tc.allow
		c, err := a.Build(Run{Job: store.Job{Permission: tc.perm}, Prompt: "x"})
		if err != nil {
			t.Fatal(err)
		}
		allow, deny := agyPermissions(t, c.Args)
		if slices.Contains(deny, "command(*)") == tc.open {
			t.Fatalf("%+v: deny=%v", tc, deny)
		}
		for _, d := range []string{"mcp(*)", "execute_url(*)", "download_url(*)"} {
			if !slices.Contains(deny, d) {
				t.Fatalf("%+v: missing deny %s in %v", tc, d, deny)
			}
		}
		if !tc.open {
			if len(allow) != 0 {
				t.Fatalf("%+v: allow=%v", tc, allow)
			}
			continue
		}
		for _, want := range []string{"command(git status)", "command(git diff)", "command(git log)", "command(git add)", "command(git commit)",
			"command(go test)", "command(go vet)", "command(go build)", "command(gofmt)", "command(node --check)", "command(ls)", "command(grep)"} {
			if !slices.Contains(allow, want) {
				t.Fatalf("missing allow %s in %v", want, allow)
			}
		}
		for _, want := range []string{"command(git push)", "command(git remote)", "command(git config)", "command(rm)", "command(curl)", "command(wget)", "command(ssh)", "command(sudo)"} {
			if !slices.Contains(deny, want) {
				t.Fatalf("missing deny %s in %v", want, deny)
			}
		}
		for _, a := range allow {
			if a == "command(*)" || a == "command(git)" || a == "command(go)" || slices.Contains(deny, a) {
				t.Fatalf("too broad or conflicting allow %s", a)
			}
		}
	}
}

func TestAgyReviewOutput(t *testing.T) {
	a := NewAgy(nil)
	r := Run{Job: store.Job{OutputSchema: json.RawMessage(store.ReviewOutputSchema)}}
	stdout := []byte(`{"status":"SUCCESS","conversation_id":"conv","response":"","json_schema":` +
		store.ReviewOutputSchema + `,"denied_actions":[{"action":"read_file","display_name":"ReadFile"}]}`)
	got := a.Parse(r, 0, stdout, nil, nil)
	if got.OK || got.ErrorClass != store.ErrClassPermissionDenied || got.SessionID != "conv" || !strings.Contains(got.Message, "read_file") {
		t.Fatalf("missing tool denial: %+v", got)
	}

	const answer = `{"verdict":"approved","severity":"none","issues":[]}`
	stdout = []byte(`{"status":"SUCCESS","conversation_id":"conv","response":"{\"verdict\":\"approved\",\"severity\":\"none\",\"issues\":[]}","denied_actions":[{"action":"read_file"}]}`)
	got = a.Parse(r, 0, stdout, nil, nil)
	if !got.OK || got.Text != answer {
		t.Fatalf("review answer was lost: %+v", got)
	}
}

func TestAgyToolDenialWithoutAnswer(t *testing.T) {
	a := NewAgy(nil)
	for _, tc := range []struct {
		name   string
		exit   int
		stdout string
		want   string
	}{
		{"error status", 0, `{"status":"ERROR","response":" ","denied_actions":[{"action":"read_file"}]}`, store.ErrClassPermissionDenied},
		{"nonzero exit", 1, `{"status":"ERROR","denied_actions":[{"action":"read_file"}]}`, store.ErrClassPermissionDenied},
		{"no denial", 0, `{"status":"ERROR","response":""}`, "agent_error"},
		{"rate limit", 1, `{"status":"ERROR","error":"quota exceeded","denied_actions":[{"action":"read_file"}]}`, store.ErrClassRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := a.Parse(Run{}, tc.exit, []byte(tc.stdout), nil, nil)
			if got.OK || got.ErrorClass != tc.want {
				t.Fatalf("got %+v, want %s", got, tc.want)
			}
		})
	}
}

func TestAgyUnsafeReadRulePath(t *testing.T) {
	for _, workdir := range []string{"", "relative", filepath.Join(t.TempDir(), "work[1]")} {
		c, err := NewAgy(nil).Build(Run{Job: store.Job{Workdir: workdir, Permission: store.PermReadOnly}})
		if err != nil {
			t.Fatal(err)
		}
		allow, _ := agyPermissions(t, c.Args)
		if len(allow) != 0 {
			t.Fatalf("workdir %q: unexpected allow %v", workdir, allow)
		}
	}
}
