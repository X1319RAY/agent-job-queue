package auth

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDisplayName(t *testing.T) {
	path := writeTokensFile(t)
	raw, _ := os.ReadFile(path)
	old := strings.Replace(string(raw), `"tokens":[`, `"colors":{"Claude":"#abcdef"},"tokens":[{"name":"Claude","sha256":"`+HashToken("fake-worker")+`","scopes":["worker"],"extension":true},`, 1)
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(strings.Replace(old, `"name":"Claude"`, `"name":"Claude@DW"`, 1))); err == nil {
		t.Fatal("invalid internal name loaded")
	}
	ts, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"Claude@DW", "reed", ""} {
		if err := ts.SetDisplayName("Claude", label); err != nil {
			t.Fatal(err)
		}
		reloaded, err := LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want := label
		if want == "" {
			want = "Claude"
		}
		for _, s := range []*TokenStore{ts, reloaded} {
			if got := s.Workers(); len(got) != 1 || got[0] != (Worker{"Claude", want}) {
				t.Fatal("worker metadata changed incorrectly")
			}
			if p, ok := s.Authenticate("fake-worker"); !ok || p.Name != "Claude" || !p.Has(ScopeWorker) {
				t.Fatal("authentication changed")
			}
			if p, ok := s.Authenticate("test-owner"); !ok || p.Name != "reed" || !p.Has(ScopeTokensWrite) {
				t.Fatal("owner changed")
			}
			if target, err := s.Route("Claude"); err != nil || target != "Claude" {
				t.Fatal("routing changed")
			}
		}
		after, _ := os.ReadFile(path)
		var before, current map[string]any
		json.Unmarshal([]byte(old), &before)
		json.Unmarshal(after, &current)
		delete(current["tokens"].([]any)[0].(map[string]any), "display_name")
		if !reflect.DeepEqual(before, current) {
			t.Fatal("unrelated file data changed")
		}
	}
	before, _ := os.ReadFile(path)
	for _, label := range []string{"a\nb", "a\x00b", strings.Repeat("あ", 33)} {
		if err := ts.SetDisplayName("Claude", label); !errors.Is(err, ErrInvalidToken) {
			t.Fatal("invalid label accepted")
		}
	}
	if err := ts.SetDisplayName("missing", "Claude"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatal("unknown identity accepted")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("invalid request changed file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := ts.SetDisplayName("Claude", "fail"); err == nil {
		t.Fatal("missing file accepted")
	}
	if ts.Workers()[0].DisplayName != "Claude" {
		t.Fatal("failed save changed memory")
	}
}

func TestDisplayNameConcurrent(t *testing.T) {
	path := writeTokensFile(t)
	ts, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- ts.SetDisplayName("reed", "Owner@DW") }()
	go func() { done <- ts.SetDisplayName("reed", "Owner@MV") }()
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	fresh, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ts.Tokens(), fresh.Tokens()) {
		t.Fatal("memory and file diverged")
	}
}
