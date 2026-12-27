package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestProjectCommands(t *testing.T) {
	t.Setenv("AJQ_URL", "http://example.invalid")
	t.Setenv("AJQ_TOKEN", "dummy")
	t.Setenv("AJQ_TOKEN_FILE", "")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	var got string
	http.DefaultTransport = killSwitchTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var b json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Fatal(err)
		}
		got = r.URL.Path + " " + string(b)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	for _, tc := range []struct {
		input, want string
		flags       []string
	}{
		{"{}", `/jobs {"session":{"project":"demo"}}`, []string{"--project", "demo"}},
		{`{"project":"demo"}`, `/jobs {"project":"demo"}`, nil},
	} {
		withStdin(t, tc.input, func() {
			if err := cmdJob(append([]string{"submit", "-f", "-"}, tc.flags...)); err != nil {
				t.Fatal(err)
			}
		})
		if got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
	if err := cmdEscalation([]string{"resolve", "4", "--action", "close", "--outcome", "next"}); err != nil {
		t.Fatal(err)
	}
	if got != `/escalations/4/resolve {"action":"close","note":"","outcome":"next"}` {
		t.Error(got)
	}
}
