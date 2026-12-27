// Command ajq is the agent-job-queue binary: API server, reaper, worker and a
// small admin CLI in one executable.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/api"
	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/client"
	"github.com/X1319RAY/agent-job-queue/internal/notify"
	"github.com/X1319RAY/agent-job-queue/internal/store"
	"github.com/X1319RAY/agent-job-queue/internal/worker"
)

var version = "dev" // set with -ldflags "-X main.version=..."

// docsURL is where the help points: users of a release binary have no checkout.
const docsURL = "https://github.com/X1319RAY/agent-job-queue/blob/main/"

const usage = `ajq - a reliable job queue for CLI AI agents

Usage:
  ajq mcp serve|client|publish --help
  ajq server  [--db PATH] [--listen ADDR] [--tokens FILE] [--lease DURATION] [--notify-file FILE] [--idle-escalation] [--idle-after 3m] [--idle-max-rounds 5]
  ajq reap    [--db PATH]
  ajq worker  --config FILE
  ajq session list|get|events|rotate|unblock|close
  ajq job     submit -f FILE [--project P [--role R]] [--require-approval] [--commit] [--push] [--network] [--target-worker W] | list [--state S] [--root ID] [--created-by NAME] [--project P]
              | get ID | events ID | events --all [--after ID] [--type TYPES] [--limit N]
              | approve ID | cancel ID
  ajq killswitch status|on|off
  ajq escalation list [--state S] [--forwarded B] [--after ID] | resolve ID --action close|forward [--outcome next|done] [--note TEXT]
  ajq token   new [--out FILE] | hash   (hash reads the token from stdin)
  ajq token   migrate --in OLD --out NEW [--unlimited NAME]
  ajq version

Environment: AJQ_DB, AJQ_LISTEN, AJQ_TOKENS_FILE (server); AJQ_URL, AJQ_TOKEN or AJQ_TOKEN_FILE (job);
             AJQ_TOKEN (worker, overrides token_file).

Run "ajq <command> -h" for the options of each command.
Docs: https://github.com/X1319RAY/agent-job-queue
`

const jobUsage = `Usage: ajq job <subcommand>

  submit -f FILE [--project P [--role R]] [--require-approval] [--commit] [--push] [--network] [--target-worker W]
                                        register a job (FILE "-" reads stdin)
  list [--state S] [--root ID] [--created-by NAME] [--project P]
                                        list jobs, newest first
  get ID                                show one job
  events ID                             show a job's event history
  events --all [--after ID] [--type TYPES] [--limit N]
                                        list events across jobs in ID order
  approve ID [--basis BASIS] [--reason REASON]  approve an awaiting_approval job
  cancel ID                             cancel a job

Job JSON fields: ` + docsURL + `docs/api.md (POST /jobs)
Example job:     ` + docsURL + `examples/job.example.json
States: awaiting_approval, queued, running, succeeded, dead, cancelled
Environment: AJQ_URL (default http://127.0.0.1:8080), AJQ_TOKEN or AJQ_TOKEN_FILE
`

const jobStates = "awaiting_approval | queued | running | succeeded | dead | cancelled"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var err error
	switch os.Args[1] {
	case "mcp":
		err = gatewayCommand(os.Args[2:], os.Stdout)
	case "server":
		err = cmdServer(os.Args[2:], logger)
	case "reap":
		err = cmdReap(os.Args[2:], logger)
	case "worker":
		err = cmdWorker(os.Args[2:], logger)
	case "session":
		err = cmdSession(os.Args[2:])
	case "job":
		err = cmdJob(os.Args[2:])
	case "killswitch":
		err = cmdKillSwitch(os.Args[2:])
	case "escalation":
		err = cmdEscalation(os.Args[2:])
	case "token":
		err = cmdToken(os.Args[2:])
	case "version":
		fmt.Println(version)
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ajq:", err)
		os.Exit(1)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func cmdServer(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	db := fs.String("db", envOr("AJQ_DB", "ajq.db"), "SQLite database path")
	listen := fs.String("listen", envOr("AJQ_LISTEN", "127.0.0.1:8080"), "listen address; use the Tailscale IP to expose it on the tailnet only")
	tokens := fs.String("tokens", envOr("AJQ_TOKENS_FILE", "tokens.json"), "tokens file (hashes only)")
	lease := fs.Duration("lease", 2*time.Minute, "lease length granted by claim and heartbeat")
	notifyFile := fs.String("notify-file", envOr("AJQ_NOTIFY_FILE", ""), "webhook setting file (0600; default notify.json next to the tokens file)")
	idle := fs.Bool("idle-escalation", false, "raise project_idle escalations")
	after := fs.Duration("idle-after", 3*time.Minute, "wait after the last project job finishes")
	rounds := fs.Int("idle-max-rounds", 5, "forward after this many unattended next replies")
	budget := budgetFlags(fs)
	fs.Parse(args)
	if *after < time.Millisecond || *rounds < 1 {
		return fmt.Errorf("idle-after must be at least 1ms and idle-max-rounds at least 1")
	}
	if *notifyFile == "" {
		*notifyFile = filepath.Join(filepath.Dir(*tokens), "notify.json")
	}

	ts, err := auth.LoadFile(*tokens)
	if err != nil {
		return err
	}
	st, err := store.Open(*db, store.Options{Lease: *lease, IsWorker: ts.IsWorker, Route: ts.Route, Budget: budget()})
	if err != nil {
		return err
	}
	defer st.Close()
	settings, err := notify.Load(*notifyFile)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: *listen, Handler: api.NewWithNotify(st, ts, logger, settings), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signalContext()
	defer stop()
	n := &notify.Notifier{Store: st, Settings: settings, Client: &http.Client{Timeout: 10 * time.Second}, Log: logger, HasOrchestrator: ts.HasOrchestrator}
	go n.Run(ctx, 30*time.Second)
	if *idle {
		go func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if ts.HasOrchestrator() {
						if err := st.CheckIdle(ctx, *after, *rounds); err != nil && ctx.Err() == nil {
							logger.Error("project idle check", "error", err)
						}
					}
				}
			}
		}()
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	logger.Info("listening", "addr", *listen, "db", *db)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// budgetFlags registers the per-workflow budget (Q8) and returns a function
// that reads it after parsing. 0 removes a limit.
func budgetFlags(fs *flag.FlagSet) func() store.Budget {
	runtime := fs.Duration("budget-runtime", 60*time.Minute, "total running time of one workflow's attempts before further claims are stopped and escalated (0: no limit)")
	claims := fs.Int("budget-claims", 6, "base claim limit per workflow; each auto-review round beyond two adds two claims; rate_limited and session_busy are free (0: no limit)")
	sameCause := fs.Int("budget-same-cause", 2, "failures with the same error class in one workflow before it is stopped and escalated (0: no limit)")
	return func() store.Budget {
		return store.Budget{MaxRuntime: *runtime, MaxClaims: *claims, MaxSameCause: *sameCause}
	}
}

func cmdReap(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("reap", flag.ExitOnError)
	db := fs.String("db", envOr("AJQ_DB", "ajq.db"), "SQLite database path")
	fs.Parse(args)
	st, err := store.Open(*db, store.Options{})
	if err != nil {
		return err
	}
	defer st.Close()
	n, err := st.Reap(context.Background())
	if err != nil {
		return err
	}
	logger.Info("reaped expired leases", "jobs", n)
	return nil
}

func cmdWorker(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("worker", flag.ExitOnError)
	cfgPath := fs.String("config", "", "worker config file (JSON)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: ajq worker --config FILE")
		fs.PrintDefaults()
		fmt.Fprintln(fs.Output(), "\nExample config:", docsURL+"examples/worker.example.json")
		fmt.Fprintln(fs.Output(), "Setup guide:   ", docsURL+"docs/operations.md")
		fmt.Fprintln(fs.Output(), "AJQ_TOKEN, if set, overrides token_file.")
	}
	fs.Parse(args)
	if *cfgPath == "" {
		return fmt.Errorf("--config is required")
	}
	cfg, err := worker.LoadConfig(*cfgPath, logger)
	if err != nil {
		return err
	}
	w, err := worker.New(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	logger.Info("worker started")
	return w.Run(ctx)
}

func apiClient() (*client.Client, error) {
	tok := os.Getenv("AJQ_TOKEN")
	if tok == "" {
		if f := os.Getenv("AJQ_TOKEN_FILE"); f != "" {
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, fmt.Errorf("AJQ_TOKEN_FILE: %w", err)
			}
			tok = strings.TrimSpace(string(b))
		}
	}
	if tok == "" {
		return nil, fmt.Errorf("set AJQ_TOKEN or AJQ_TOKEN_FILE")
	}
	return client.New(envOr("AJQ_URL", "http://127.0.0.1:8080"), tok), nil
}

func cmdJob(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("job: missing subcommand (submit | list | get | events | approve | cancel); see ajq job -h")
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Print(jobUsage)
		return nil
	}
	ctx := context.Background()
	var out json.RawMessage
	// The client is made only when a request is sent, so "-h" works without a token.
	do := func(method, path string, body any) error {
		c, err := apiClient()
		if err != nil {
			return err
		}
		_, err = c.Do(ctx, method, path, body, &out)
		return err
	}
	var err error
	needID := func() (string, error) {
		if len(args) < 2 {
			return "", fmt.Errorf("job %s: missing job id", args[0])
		}
		return url.PathEscape(args[1]), nil
	}
	switch args[0] {
	case "submit":
		fs := flag.NewFlagSet("submit", flag.ExitOnError)
		project := fs.String("project", "", "job project (add --role main to use a session lane)")
		role := fs.String("role", "", "session role (default main)")
		file := fs.String("f", "", "job JSON file (- for stdin)")
		approval := fs.Bool("require-approval", false, "create as awaiting_approval")
		tier := fs.String("tier", "", "light, standard or deep")
		model := fs.String("model", "", "override tier with a model name")
		commitOp := fs.Bool("commit", false, "the worker commits the files the job changed (ops: [\"commit\"])")
		push := fs.Bool("push", false, "mark the job as a push job (ops: [\"push\"]); it waits for the owner's approval")
		network := fs.Bool("network", false, "open the network for this job (ops: [\"network\"]); push already includes it")
		target := fs.String("target-worker", "", "the worker that runs the job (a worker token name; see GET /workers). Required when several workers are registered")
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "Usage: ajq job submit -f FILE [--project P [--role R]] [--require-approval] [--commit] [--push] [--network] [--target-worker NAME] [--tier TIER] [--model MODEL]")
			fs.PrintDefaults()
			fmt.Fprintln(fs.Output(), "\nJob JSON fields:", docsURL+"docs/api.md (POST /jobs)")
			fmt.Fprintln(fs.Output(), "Example job:    ", docsURL+"examples/job.example.json")
		}
		fs.Parse(args[1:])
		var b []byte
		if *file == "-" {
			b, err = readAll(os.Stdin)
		} else {
			b, err = os.ReadFile(*file)
		}
		if err != nil {
			return err
		}
		var body map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			return err
		}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "tier":
				body["tier"] = *tier
			case "model":
				body["model"] = *model
			}
		})
		if *approval {
			body["require_approval"] = true
		}
		var ops []string
		if *commitOp {
			ops = append(ops, "commit")
		}
		if *push {
			ops = append(ops, "push")
		}
		if *network {
			ops = append(ops, "network")
		}
		if ops != nil {
			body["ops"] = ops
		}
		if *target != "" {
			body["target_worker"] = *target
		}
		if *project != "" && *role == "" && body["session"] == nil {
			body["project"] = *project
		} else if *project != "" || *role != "" {
			session, _ := body["session"].(map[string]any)
			if session == nil {
				session = map[string]any{}
			}
			if *project != "" {
				session["project"] = *project
			}
			if *role != "" {
				session["role"] = *role
			}
			body["session"] = session
		}
		err = do(http.MethodPost, "/jobs", body)
	case "list":
		fs := flag.NewFlagSet("list", flag.ExitOnError)
		state := fs.String("state", "", "filter by state: "+jobStates)
		root := fs.String("root", "", "filter by root job id")
		project := fs.String("project", "", "filter by project")
		createdBy := fs.String("created-by", "", "filter by creator token name")
		fs.Parse(args[1:])
		q := url.Values{}
		if *project != "" {
			q.Set("project", *project)
		}
		if *state != "" {
			q.Set("state", *state)
		}
		if *root != "" {
			q.Set("root_id", *root)
		}
		if *createdBy != "" {
			q.Set("created_by", *createdBy)
		}
		err = do(http.MethodGet, "/jobs?"+q.Encode(), nil)
	case "events":
		fs := flag.NewFlagSet("events", flag.ContinueOnError)
		all := fs.Bool("all", false, "list events across all jobs")
		fs.Int64("after", 0, "return events after this event id")
		fs.String("type", "", "comma-separated event types")
		fs.Int("limit", 100, "maximum events to return (up to 1000)")
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "Usage: ajq job events ID | ajq job events --all [--after ID] [--type TYPES] [--limit N]")
			fs.PrintDefaults()
		}
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return err
		}
		if *all {
			if fs.NArg() != 0 {
				return fmt.Errorf("job events: --all cannot be combined with a job id")
			}
			q := url.Values{}
			fs.Visit(func(f *flag.Flag) {
				if f.Name != "all" {
					q.Set(f.Name, f.Value.String())
				}
			})
			err = do(http.MethodGet, "/events?"+q.Encode(), nil)
		} else {
			if fs.NArg() != 1 || fs.NFlag() != 0 {
				return fmt.Errorf("job events: specify one job id or use --all")
			}
			err = do(http.MethodGet, "/jobs/"+url.PathEscape(fs.Arg(0))+"/events", nil)
		}
	case "approve":
		fs := flag.NewFlagSet("approve", flag.ContinueOnError)
		basis := fs.String("basis", "manual", "manual or auto:<rule>")
		reason := fs.String("reason", "", "approval reason")
		tail := args[1:]
		if len(tail) > 0 && !strings.HasPrefix(tail[0], "-") {
			tail = append(append([]string{}, tail[1:]...), tail[0])
		}
		if e := fs.Parse(tail); e != nil {
			if e == flag.ErrHelp {
				return nil
			}
			return e
		}
		if fs.NArg() != 1 || fs.Arg(0) == "" {
			return fmt.Errorf("job approve: expected one job id")
		}
		var body any
		if fs.NFlag() != 0 {
			body = map[string]string{"basis": *basis, "reason": *reason}
		}
		err = do(http.MethodPost, "/jobs/"+url.PathEscape(fs.Arg(0))+"/approve", body)
	case "get", "cancel":
		id, idErr := needID()
		if idErr != nil {
			return idErr
		}
		switch args[0] {
		case "get":
			err = do(http.MethodGet, "/jobs/"+id, nil)
		default:
			err = do(http.MethodPost, "/jobs/"+id+"/"+args[0], nil)
		}
	default:
		return fmt.Errorf("job: unknown subcommand %q", args[0])
	}
	if err != nil {
		return err
	}
	var pretty any
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.UseNumber()
	if err := decoder.Decode(&pretty); err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(pretty)
}

func cmdToken(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("token: missing subcommand (new | hash | migrate)")
	}
	switch args[0] {
	case "migrate":
		fs := flag.NewFlagSet("token migrate", flag.ContinueOnError)
		in := fs.String("in", "", "unversioned input file")
		out := fs.String("out", "", "new version 1 file (must not exist)")
		owner := fs.String("unlimited", "", "explicit owner name for unlimited approval")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *in == "" || *out == "" || fs.NArg() != 0 {
			return fmt.Errorf("usage: ajq token migrate --in OLD --out NEW [--unlimited NAME]")
		}
		return auth.MigrateFile(*in, *out, *owner)
	case "new":
		fs := flag.NewFlagSet("token new", flag.ExitOnError)
		out := fs.String("out", "", "write the token to this file (0600, never overwritten) and print only its sha256")
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "Usage: ajq token new [--out FILE]")
			fmt.Fprintln(fs.Output(), "Creates a new token. With --out, the token is written only to FILE and only its sha256 is printed;")
			fmt.Fprintln(fs.Output(), "without it, the token itself is printed too. Add the sha256 to the server's tokens file with a name")
			fmt.Fprintln(fs.Output(), "and scopes, then restart the server. Run it on the machine that will use the token.")
			fs.PrintDefaults()
		}
		fs.Parse(args[1:])
		if *out != "" {
			hash, err := auth.WriteNewToken(*out)
			if err != nil {
				return err
			}
			fmt.Printf("sha256: %s\n", hash)
			fmt.Fprintf(os.Stderr, "Token written to %s. Put only the sha256 into the tokens file.\n", *out)
			return nil
		}
		tok, err := auth.NewToken()
		if err != nil {
			return err
		}
		fmt.Printf("token:  %s\nsha256: %s\n", tok, auth.HashToken(tok))
		fmt.Fprintln(os.Stderr, "Give the token to its client; put only the sha256 into the tokens file.")
	case "hash":
		fs := flag.NewFlagSet("token hash", flag.ExitOnError)
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "Usage: ajq token hash < TOKEN_FILE")
			fmt.Fprintln(fs.Output(), "Reads a token from stdin and prints its sha256 for the tokens file.")
		}
		fs.Parse(args[1:])
		b, err := readAll(os.Stdin)
		if err != nil {
			return err
		}
		tok := strings.TrimSpace(string(b))
		if tok == "" {
			return fmt.Errorf("token hash: no token on stdin")
		}
		fmt.Println(auth.HashToken(tok))
	default:
		return fmt.Errorf("token: unknown subcommand %q", args[0])
	}
	return nil
}

func readAll(f *os.File) ([]byte, error) {
	var sb strings.Builder
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		sb.WriteString(sc.Text())
		sb.WriteString("\n")
	}
	return []byte(sb.String()), sc.Err()
}
