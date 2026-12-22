package adapter

import "testing"

func TestMissingSession(t *testing.T) {
	for _, tc := range []struct {
		a   Adapter
		msg string
	}{{NewClaude(ClaudeConfig{}), "No conversation found"}, {NewCodex(CodexConfig{}), "no rollout found"}, {NewCodex(CodexConfig{SessionNotFoundPatterns: []string{"lost!"}}), "lost!"}} {
		var r Run
		if tc.a.Parse(r, 1, nil, []byte(tc.msg), nil).ErrorClass == "session_not_found" {
			t.Fatal("new")
		}
		r.Job.Mode = "resume"
		if tc.a.Parse(r, 1, nil, []byte(tc.msg), nil).ErrorClass != "session_not_found" {
			t.Fatal(tc.msg)
		}
	}
}

func TestSessionClaudeUsage(t *testing.T) {
	c := NewClaude(ClaudeConfig{})
	r := c.Parse(Run{}, 0, []byte(`{"type":"result","result":"ok","usage":{"input_tokens":5,"cache_read_input_tokens":42,"output_tokens":3}}`), nil, nil)
	if !r.OK || r.Details["usage"].(map[string]any)["input_tokens"] != float64(5) {
		t.Fatal(r)
	}
}

func TestSessionCodexUsage(t *testing.T) {
	r := NewCodex(CodexConfig{}).Parse(Run{}, 0, []byte(`{"type":"turn.completed","usage":{"input_tokens":17}}`), nil, nil)
	if !r.OK || r.Details["usage"].(map[string]any)["input_tokens"] != float64(17) {
		t.Fatal(r)
	}
}
