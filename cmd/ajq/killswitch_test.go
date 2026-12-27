package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type killSwitchTransport func(*http.Request) (*http.Response, error)

func (f killSwitchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestKillSwitchCommands(t *testing.T) {
	for _, tt := range []struct {
		op, method, body string
	}{
		{"status", http.MethodGet, ""},
		{"on", http.MethodPost, `{"engaged":true}`},
		{"off", http.MethodPost, `{"engaged":false}`},
	} {
		t.Run(tt.op, func(t *testing.T) {
			transport := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = transport })
			http.DefaultTransport = killSwitchTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != tt.method || r.URL.Path != "/killswitch" || r.URL.RawQuery != "" {
					t.Errorf("request = %s %s, want %s /killswitch", r.Method, r.URL.RequestURI(), tt.method)
				}
				if r.Header.Get("Authorization") != "Bearer dummy" {
					t.Errorf("unexpected Authorization header")
				}
				var body json.RawMessage
				if r.Body != nil {
					defer r.Body.Close()
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode request: %v", err)
					}
				}
				if string(body) != tt.body {
					t.Errorf("body = %s, want %s", body, tt.body)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"engaged":false}`)),
				}, nil
			})
			t.Setenv("AJQ_URL", "http://example.invalid")
			t.Setenv("AJQ_TOKEN", "dummy")
			t.Setenv("AJQ_TOKEN_FILE", "")

			if err := cmdKillSwitch([]string{tt.op}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestKillSwitchInvalidArguments(t *testing.T) {
	for _, args := range [][]string{{"bogus"}, {"on", "extra"}} {
		if err := cmdKillSwitch(args); err == nil || !strings.Contains(err.Error(), "killswitch") {
			t.Errorf("cmdKillSwitch(%q) error = %v, want usage error", args, err)
		}
	}
}
