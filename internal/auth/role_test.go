package auth

import (
	"strings"
	"testing"
)

func TestOrchestratorRole(t *testing.T) {
	tok := func(extra string) string {
		return `{"version":1,"tokens":[{"name":"muse","sha256":"` + HashToken("m") + `","scopes":["jobs:read","jobs:create"]` + extra + `},` +
			`{"name":"ext","profile":"mcp","max_pending":1,"sha256":"` + HashToken("e") + `","scopes":["jobs:read","jobs:propose"]}]}`
	}
	ts, err := Parse([]byte(tok(`,"role":"orchestrator"`)))
	if err != nil {
		t.Fatal(err)
	}
	if !ts.HasOrchestrator() {
		t.Fatal("HasOrchestrator = false")
	}
	if p, _ := ts.Authenticate("m"); !p.Orchestrator {
		t.Fatal("role orchestrator not set on the principal")
	}
	if p, _ := ts.Authenticate("e"); p.Orchestrator {
		t.Fatal("orchestrator set on a token without the role")
	}
	for _, bad := range []string{`,"role":"admin"`, `,"role":""`, `,"role":1`} {
		if _, err := Parse([]byte(tok(bad))); err == nil {
			t.Fatalf("role %s accepted", bad)
		}
	}
	mcp := strings.Replace(tok(""), `"max_pending":1,`, `"max_pending":1,"role":"orchestrator",`, 1)
	if _, err := Parse([]byte(mcp)); err == nil {
		t.Fatal("an mcp token accepted the orchestrator role")
	}
	noRead := strings.Replace(tok(`,"role":"orchestrator"`), `"jobs:read","jobs:create"`, `"jobs:create"`, 1)
	if _, err := Parse([]byte(noRead)); err == nil {
		t.Fatal("orchestrator without jobs:read accepted")
	}
}
