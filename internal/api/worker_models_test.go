package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func firstWorker(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	ws, _ := body["workers"].([]any)
	if len(ws) == 0 {
		t.Fatalf("no workers: %v", body)
	}
	return ws[0].(map[string]any)
}

// A worker reports its model lists under its own name; GET /workers shows them.
func TestWorkerReportsModels(t *testing.T) {
	srv := newTestServer(t)
	report := map[string]any{"agents": map[string]any{
		"codex":  map[string]any{"source": "cache", "fetched_at": "2026-12-24T03:00:00Z", "models": []any{map[string]any{"id": "gpt-6.3-astra", "display_name": "GPT-6.3 Astra"}}},
		"claude": map[string]any{"source": "static", "models": []any{map[string]any{"id": "sonnet"}}},
	}}
	if code, _ := call(t, srv, tokReed, "PUT", "/workers/self/models", report); code != 403 {
		t.Fatalf("non-worker = %d", code)
	}
	if code, b := call(t, srv, tokWorker, "PUT", "/workers/self/models", report); code != 204 {
		t.Fatalf("report = %d %v", code, b)
	}
	_, body := call(t, srv, tokReed, "GET", "/workers", nil)
	w := firstWorker(t, body)
	codex := w["models"].(map[string]any)["codex"].(map[string]any)
	if codex["source"] != "cache" || fmt.Sprint(codex["models"]) != "[map[display_name:GPT-6.3 Astra id:gpt-6.3-astra]]" || codex["reported_at"] == nil {
		t.Fatalf("models = %v", w["models"])
	}
	bad := map[string]any{"agents": map[string]any{"claude": map[string]any{"source": "static", "models": []any{map[string]any{"id": "bad id"}}}}}
	if code, _ := call(t, srv, tokWorker, "PUT", "/workers/self/models", bad); code != 400 {
		t.Fatalf("bad report = %d", code)
	}
}

// Each worker can have its own tier table; GET /workers shows it, and an empty
// table returns the worker to the global one.
func TestWorkerTiers(t *testing.T) {
	srv := newTestServer(t)
	tiers := map[string]any{"agy": map[string]any{"deep": "gemini-not-listed"}}
	if code, _ := call(t, srv, tokReed, "PUT", "/workers/win-worker/tiers", tiers); code != 403 {
		t.Fatalf("without models:write = %d", code)
	}
	if code, _ := call(t, srv, "test-admin", "PUT", "/workers/win-wroker/tiers", tiers); code != 404 {
		t.Fatalf("unknown worker = %d", code)
	}
	if code, _ := call(t, srv, "test-admin", "PUT", "/workers/reed/tiers", tiers); code != 404 {
		t.Fatalf("non-worker token = %d", code)
	}
	if code, b := call(t, srv, "test-admin", "PUT", "/workers/win-worker/tiers", tiers); code != 200 || b["agy"] == nil {
		t.Fatalf("set = %d %v", code, b)
	}
	_, body := call(t, srv, tokReed, "GET", "/workers", nil)
	if w := firstWorker(t, body); fmt.Sprint(w["tiers"]) != "map[agy:map[deep:gemini-not-listed]]" {
		t.Fatalf("tiers = %v", w["tiers"])
	}
	// The job is resolved with the worker's own table at claim time.
	b := newJobBody("w-tier")
	b["agent"], b["tier"] = "agy", "deep"
	if code, _ := call(t, srv, tokReed, "POST", "/jobs", b); code != 201 {
		t.Fatal(code)
	}
	if code, j := call(t, srv, tokWorker, "POST", "/jobs/claim", map[string]any{"agents": []string{"agy"}}); code != 200 || j["resolved_model"] != "gemini-not-listed" {
		t.Fatalf("claim = %d %v", code, j)
	}
	if code, _ := call(t, srv, "test-admin", "PUT", "/workers/win-worker/tiers", map[string]any{}); code != 200 {
		t.Fatal(code)
	}
	_, body = call(t, srv, tokReed, "GET", "/workers", nil)
	if w := firstWorker(t, body); fmt.Sprint(w["tiers"]) != "map[]" {
		t.Fatalf("cleared tiers = %v", w["tiers"])
	}
}

func TestAgentsReturnReportedAgentWithoutLimitHistory(t *testing.T) {
	handler := policyHandler(t, filepath.Join(t.TempDir(), "jobs.db"), func(cfg string) string { return cfg }, nil)
	report := httptest.NewRequest("PUT", "/workers/self/models",
		strings.NewReader(`{"agents":{"claude":{"source":"static"}}}`))
	report.Header.Set("Authorization", "Bearer "+tokWorker)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, report)
	if w.Code != 204 {
		t.Fatalf("report = %d %s", w.Code, w.Body)
	}

	req := httptest.NewRequest("GET", "/agents", nil)
	req.Header.Set("Authorization", "Bearer "+tokReed)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	code := w.Code
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	agents, _ := body["agents"].([]any)
	if code != 200 || len(agents) != 1 {
		t.Fatalf("agents = %d %v", code, body)
	}
	a := agents[0].(map[string]any)
	if a["agent"] != "claude" || a["paused_until"] != nil || a["reason"] != nil ||
		a["consecutive_limits"] != float64(0) || a["updated_at"] == nil {
		t.Fatalf("available agent = %v", a)
	}
}
