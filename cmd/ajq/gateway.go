package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/X1319RAY/agent-job-queue/internal/mcpgw"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

const gatewayHelp = `ajq mcp COMMAND --config FILE --db FILE
  serve
  client list
  client revoke NAME
  client new NAME --out FILE (--oauth-client [--redirect-uri URI] | --client-id ID)
  publish JOB_ID --client NAME --attempt N --from-file FILE`

func gatewayCommand(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, gatewayHelp)
		return err
	}
	invalid := errors.New(gatewayHelp)
	action := args[0]
	args = args[1:]
	if action == "client" && len(args) > 0 {
		action += " " + args[0]
		args = args[1:]
	}
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	config := flags.String("config", "", "gateway JSON")
	db := flags.String("db", "", "gateway database")
	var owner, job, file, id, redirect string
	var prereg bool
	var attempt int
	switch action {
	case "serve", "client list":
	case "client revoke", "client new":
		if len(args) == 0 {
			return invalid
		}
		owner, args = args[0], args[1:]
		if action == "client new" {
			flags.StringVar(&file, "out", "", "new credentials file")
			flags.BoolVar(&prereg, "oauth-client", false, "create confidential client")
			flags.StringVar(&id, "client-id", "", "reviewed registration ID")
			flags.StringVar(&redirect, "redirect-uri", "", "redirect URI the participant may use (its allowed_redirect_uris, else the global list; with --oauth-client)")
		}
	case "publish":
		if len(args) == 0 {
			return invalid
		}
		job, args = args[0], args[1:]
		flags.StringVar(&owner, "client", "", "participant")
		flags.IntVar(&attempt, "attempt", 0, "source attempt")
		flags.StringVar(&file, "from-file", "", "reviewed copy")
	default:
		return invalid
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *config == "" || *db == "" {
		return invalid
	}
	ctx, cancel := signalContext()
	defer cancel()
	if action == "serve" {
		return runGateway(ctx, *config, *db)
	}
	g, err := mcpgw.OpenLocal(ctx, *config, *db)
	if err != nil {
		return err
	}
	defer g.Close()
	switch action {
	case "client list":
		clients, err := g.ListClients()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(clients)
	case "client revoke":
		return g.Revoke(owner)
	case "publish":
		if attempt < 1 || file == "" || !g.ActiveParticipant(owner) {
			return invalid
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		return g.Publish(ctx, owner, job, attempt, string(data))
	default:
		if file == "" || prereg == (id != "") || (redirect != "" && !prereg) {
			return invalid
		}
		return writeCredentials(g, owner, id, redirect, file, out)
	}
}

func writeCredentials(g *mcpgw.Gateway, owner, id, redirect, path string, out io.Writer) error {
	f, err := os.OpenFile(path, os.O_EXCL|os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	var value string
	field := "connection_code"
	if id != "" {
		value, err = g.ConnectionCode(owner, id)
	} else {
		field = "client_secret"
		id, value, err = g.Provision(owner, redirect)
	}
	if err == nil {
		err = json.NewEncoder(f).Encode(map[string]string{"client_id": id, field: value})
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	_, err = fmt.Fprintf(out, "sha256=%x\n", sha256.Sum256([]byte(value)))
	return err
}

func runGateway(ctx context.Context, path, db string) error {
	g, err := mcpgw.Open(ctx, path, db)
	if err != nil {
		return err
	}
	defer g.Close()
	host, _, err := net.SplitHostPort(g.Address())
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("gateway requires a loopback IP")
	}
	s := &http.Server{Addr: g.Address(), Handler: g.OAuthHandler(), ReadTimeout: 15 * time.Second, WriteTimeout: time.Minute, IdleTimeout: time.Minute}
	stopped := make(chan error, 1)
	go func() { stopped <- s.ListenAndServe() }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		limit, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.Shutdown(limit)
	}
}
