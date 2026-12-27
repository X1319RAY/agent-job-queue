// Package notify sends short notices to the user's Discord or Slack webhook:
// jobs that wait for approval, escalations the orchestrator forwarded, and
// open escalations when no orchestrator is configured (ADR-0018).
//
// The webhook URL is a secret: it is kept in a 0600 file, never logged and
// never returned by the API (only a hint). Notices carry IDs, token names,
// enumerated values and a link, never titles, prompts or output (R17).
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

const (
	KindDiscord = "discord"
	KindSlack   = "slack"
)

// Config is the stored webhook setting.
type Config struct {
	Kind  string `json:"kind"`
	URL   string `json:"url"`
	UIURL string `json:"ui_url,omitempty"`
}

// View is what the API may show: never the URL itself.
type View struct {
	Kind       string `json:"kind"`
	Configured bool   `json:"configured"`
	URLHint    string `json:"url_hint,omitempty"`
	UIURL      string `json:"ui_url,omitempty"`
}

var (
	discordPath = regexp.MustCompile(`^/api/webhooks/[0-9]+/[A-Za-z0-9_-]+$`)
	slackPath   = regexp.MustCompile(`^/services/[A-Za-z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]+$`)
)

// Validate checks a setting. An empty kind and URL turn notifications off.
func Validate(c Config) error {
	if c.UIURL != "" {
		u, err := url.Parse(c.UIURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("ui_url must be an http(s) URL without credentials, query or fragment")
		}
	}
	if c.Kind == "" && c.URL == "" {
		return nil
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("url must be an https webhook URL")
	}
	switch c.Kind {
	case KindDiscord:
		if (u.Host != "discord.com" && u.Host != "discordapp.com") || !discordPath.MatchString(u.Path) {
			return errors.New("url must be a Discord webhook (https://discord.com/api/webhooks/...)")
		}
	case KindSlack:
		if u.Host != "hooks.slack.com" || !slackPath.MatchString(u.Path) {
			return errors.New("url must be a Slack incoming webhook (https://hooks.slack.com/services/...)")
		}
	default:
		return errors.New("kind must be discord or slack")
	}
	return nil
}

// Settings holds the webhook setting, persisted in a 0600 JSON file.
type Settings struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// Load reads path; a missing file means notifications are off.
func Load(path string) (*Settings, error) {
	s := &Settings{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.cfg); err != nil {
		return nil, fmt.Errorf("notify file: %w", err)
	}
	if err := Validate(s.cfg); err != nil {
		return nil, fmt.Errorf("notify file: %w", err)
	}
	return s, nil
}

func (s *Settings) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// View returns the setting with the URL reduced to its host and last 4 characters.
func (s *Settings) View() View {
	c := s.Get()
	v := View{Kind: c.Kind, Configured: c.URL != "", UIURL: c.UIURL}
	if u, err := url.Parse(c.URL); err == nil && c.URL != "" {
		tail := c.URL[max(0, len(c.URL)-4):]
		v.URLHint = "https://" + u.Host + "/…" + tail
	}
	return v
}

// Set validates, writes the file (0600, replaced atomically) and applies c.
func (s *Settings) Set(c Config) error {
	if err := Validate(c); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".notify-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	s.cfg = c
	return nil
}

// Text renders a notice in one or two lines.
func Text(n store.Notice, uiURL string) string {
	if n.Reason == store.ReasonProjectIdle {
		return "[ajq] 次の判断が必要です (project_idle) " + n.Project + " " + n.Ref
	}
	if n.Reason == store.ReasonKillSwitch && n.JobID == "" {
		line := "[ajq] キュー緊急停止 (kill_switch)"
		if uiURL != "" {
			line += "\n" + strings.TrimRight(uiURL, "/") + "/"
		}
		return line
	}
	short := n.JobID
	if len(short) > 8 {
		short = short[:8]
	}
	var line string
	switch n.Kind {
	case store.NoticeApproval:
		parts := []string{"依頼主 " + n.CreatedBy, n.Agent, n.Permission}
		if len(n.Ops) > 0 {
			parts = append(parts, "印 "+strings.Join(n.Ops, ","))
		}
		line = fmt.Sprintf("[ajq] 承認待ち: job %s (%s)", short, strings.Join(parts, " / "))
	case store.NoticeForwarded:
		line = fmt.Sprintf("[ajq] ユーザーへの上申: %s (job %s, %s)", n.Reason, short, n.Agent)
	default:
		line = fmt.Sprintf("[ajq] 上申: %s (job %s, %s)", n.Reason, short, n.Agent)
	}
	if uiURL != "" {
		line += "\n" + strings.TrimRight(uiURL, "/") + "/#job=" + n.JobID
	}
	return line
}

func payload(kind, text string) []byte {
	key := "content" // Discord
	if kind == KindSlack {
		key = "text"
	}
	b, _ := json.Marshal(map[string]string{key: text})
	return b
}

// Send posts text to the configured webhook. Errors never include the URL.
func Send(ctx context.Context, client *http.Client, c Config, text string) error {
	if c.URL == "" {
		return errors.New("notifications are off")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(payload(c.Kind, text)))
	if err != nil {
		return errors.New("webhook request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL from the message
		}
		return fmt.Errorf("webhook: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("webhook: HTTP %d", resp.StatusCode)
	}
	return nil
}

// Notifier sends pending notices on every tick.
type Notifier struct {
	Store           *store.Store
	Settings        *Settings
	Client          *http.Client
	Log             *slog.Logger
	HasOrchestrator func() bool
}

// Tick sends every pending notice once. A notice that fails stays pending and
// is retried on the next tick; later notices wait so the order is kept.
func (n *Notifier) Tick(ctx context.Context) error {
	c := n.Settings.Get()
	if c.URL == "" {
		return nil
	}
	pending, err := n.Store.PendingNotices(ctx, n.HasOrchestrator == nil || !n.HasOrchestrator())
	if err != nil {
		return err
	}
	for _, p := range pending {
		if err := Send(ctx, n.Client, c, Text(p, c.UIURL)); err != nil {
			return err
		}
		if err := n.Store.MarkNoticesSent(ctx, p.Ref); err != nil {
			return err
		}
	}
	return nil
}

// Run ticks until ctx is done.
func (n *Notifier) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := n.Tick(ctx); err != nil && ctx.Err() == nil {
			n.Log.Warn("notification not sent; will retry", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
