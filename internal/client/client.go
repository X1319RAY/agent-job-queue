// Package client is a small HTTP client for the jobs API, used by the worker and the CLI.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// ErrConflict means the server answered 409: the lease is no longer ours, or the
// job is in a state that does not allow the operation.
var ErrConflict = errors.New("conflict")

// HTTPError is any other non-2xx answer.
type HTTPError struct {
	Code int
	Body string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("http %d: %s", e.Code, e.Body) }

// Retryable reports whether the request may succeed later (server-side errors).
func (e *HTTPError) Retryable() bool { return e.Code >= 500 || e.Code == http.StatusTooManyRequests }

type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func New(baseURL, token string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Do sends body (any JSON-encodable value, or json.RawMessage) and decodes the
// answer into out when out is non-nil. It returns the HTTP status code.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) (int, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, r)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	switch {
	case resp.StatusCode == http.StatusConflict:
		return resp.StatusCode, fmt.Errorf("%w: %s", ErrConflict, strings.TrimSpace(string(raw)))
	case resp.StatusCode >= 300:
		return resp.StatusCode, &HTTPError{Code: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// ReportModels sends the worker's model lists (per agent) found at startup.
func (c *Client) ReportModels(ctx context.Context, agents map[string]store.AgentModels) error {
	_, err := c.Do(ctx, http.MethodPut, "/workers/self/models", map[string]any{"agents": agents}, nil)
	return err
}

// Claim returns nil, nil when there is no job. Non-empty workdirs asks the
// server for jobs inside those roots only; allowed is the worker's configured
// allowed_workdirs, reported so people can compare it with the server's.
// Non-empty permissions asks for jobs with one of those permissions only
// (servers older than this field answer 400).
func (c *Client) Claim(ctx context.Context, agents, permissions, workdirs, allowed []string) (*store.Job, error) {
	var j store.Job
	body := map[string]any{"agents": agents, "features": []string{"session_lanes"}}
	if len(permissions) > 0 {
		body["permissions"] = permissions
	}
	if len(workdirs) > 0 {
		body["workdirs"] = workdirs
	}
	if len(allowed) > 0 {
		body["allowed_workdirs"] = allowed
	}
	code, err := c.Do(ctx, http.MethodPost, "/jobs/claim", body, &j)
	if err != nil {
		return nil, err
	}
	if code == http.StatusNoContent {
		return nil, nil
	}
	return &j, nil
}

func (c *Client) Heartbeat(ctx context.Context, id string, attempt int, started bool, session string) error {
	body := map[string]any{"attempt": attempt, "started": started}
	if session != "" {
		body["agent_session_id"] = session
	}
	_, err := c.Do(ctx, http.MethodPost, "/jobs/"+url.PathEscape(id)+"/heartbeat", body, nil)
	return err
}

// Report posts a pre-built complete or fail body ("complete" or "fail" as kind).
func (c *Client) Report(ctx context.Context, kind, id string, body json.RawMessage) error {
	if kind != "complete" && kind != "fail" {
		return fmt.Errorf("unknown report kind %q", kind)
	}
	_, err := c.Do(ctx, http.MethodPost, "/jobs/"+url.PathEscape(id)+"/"+kind, body, nil)
	return err
}
