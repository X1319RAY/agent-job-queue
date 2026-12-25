package api

import (
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// onlineWindow is how recently a worker must have polled or sent a heartbeat
// to count as connected. Workers poll every few seconds when idle and send a
// heartbeat every 30 seconds while running a job.
const onlineWindow = 2 * time.Minute

// presence remembers, in memory only, when each worker last talked to the
// server and which agents it asked for. It starts empty after a restart and
// fills in within one poll interval.
type presence struct {
	mu   sync.Mutex
	seen map[string]seenWorker
	now  func() time.Time
}

type seenWorker struct {
	at      time.Time
	agents  []string
	allowed []string // allowed_workdirs the worker reported; nil if it never did
}

func newPresence() *presence {
	return &presence{seen: map[string]seenWorker{}, now: time.Now}
}

// polled records a claim request; agents and allowed (nil: not reported)
// replace what the worker said before.
func (p *presence) polled(name string, agents, allowed []string) {
	a := append([]string(nil), agents...)
	sort.Strings(a)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen[name] = seenWorker{at: p.now(), agents: a, allowed: slices.Clone(allowed)}
}

// alive records any other sign of life (a heartbeat) without changing agents.
func (p *presence) alive(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.seen[name]
	s.at = p.now()
	p.seen[name] = s
}

type workerView struct {
	auth.Worker
	Online   bool       `json:"online"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
	Agents   []string   `json:"agents"`
	// AllowedWorkdirs is what the worker last reported from its config;
	// absent if it has not (an older worker, or no poll since a restart).
	AllowedWorkdirs []string `json:"allowed_workdirs,omitempty"`
	// Models is the model list per agent the worker last reported at startup
	// (kept in SQLite, so it survives a server restart); absent if never.
	Models map[string]store.AgentModels `json:"models,omitempty"`
	// Tiers is the worker's own tier table; entries it lacks use GET /models.
	Tiers store.Models `json:"tiers"`
}

func (p *presence) view(ws []auth.Worker) []workerView {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	out := make([]workerView, 0, len(ws))
	for _, w := range ws {
		v := workerView{Worker: w, Agents: []string{}}
		if s, ok := p.seen[w.Name]; ok {
			at := s.at.UTC()
			v.LastSeen = &at
			v.Online = now.Sub(s.at) <= onlineWindow
			if s.agents != nil {
				v.Agents = s.agents
			}
			v.AllowedWorkdirs = s.allowed
		}
		out = append(out, v)
	}
	return out
}
