package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestModelResolution(t *testing.T) {
	for _, tc := range []struct{ tier, model, want string }{
		{"", "", "sonnet"}, {"light", "", "haiku"}, {"deep", "", ""}, {"light", "custom", "custom"},
	} {
		s, _, _ := newTestStore(t)
		nj := produceJob("models")
		nj.Tier, nj.Model = tc.tier, tc.model
		mustCreate(t, s, nj)
		if err := s.SetModels(context.Background(), Models{"claude": {"standard": "sonnet", "light": "haiku"}}); err != nil {
			t.Fatal(err)
		}
		j := mustClaim(t, s, "worker", "claude")
		if j.ResolvedModel != tc.want || j.Model != tc.model || j.Tier != tc.tier {
			t.Fatalf("%+v: %+v", tc, j)
		}
	}
}

func TestModelWorkflow(t *testing.T) {
	s, _, _ := newTestStore(t)
	nj := produceJob("k")
	nj.Tier, nj.Model = "light", "custom"
	mustCreate(t, s, nj)
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	rv := completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "a"), "")
	if rv.Tier != "standard" || rv.Model != "" {
		t.Fatalf("review: %+v", rv)
	}
	fix := mustClaim(t, s, "win", "claude")
	if fix.Mode != ModeResume || fix.Tier != "light" || fix.ResolvedModel != "custom" {
		t.Fatalf("fix: %+v", fix)
	}
}

func TestMigrateExistingModelDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, name := range []string{"0001_init.sql", "0002_job_title.sql", "0003_target_worker.sql"} {
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(string(body)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`PRAGMA user_version=3;
INSERT INTO jobs(id,idempotency_key,kind,agent,mode,permission,workdir,prompt,state,created_by,created_at,updated_at)
VALUES('old','old','produce','claude','new','read_only','/work','original','queued','user',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j := mustClaim(t, s, "win", "claude")
	if j.Prompt != "original" || j.Tier != "" || j.Model != "" || j.ResolvedModel != "" {
		t.Fatalf("%+v", j)
	}
}
