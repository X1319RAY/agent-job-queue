package api

import (
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

func TestPresenceGoesOfflineAfterWindow(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	p := newPresence()
	p.now = func() time.Time { return now }
	ws := []auth.Worker{{Name: "dw", DisplayName: "DW"}}

	p.polled("dw", []string{"codex"}, nil)
	now = now.Add(onlineWindow)
	if v := p.view(ws)[0]; !v.Online {
		t.Fatalf("at the edge of the window: %+v", v)
	}
	now = now.Add(time.Second)
	if v := p.view(ws)[0]; v.Online || v.LastSeen == nil {
		t.Fatalf("after the window: %+v", v)
	}
	p.alive("dw") // a heartbeat keeps the agents it reported
	if v := p.view(ws)[0]; !v.Online || len(v.Agents) != 1 || v.Agents[0] != "codex" {
		t.Fatalf("after a heartbeat: %+v", v)
	}
}
