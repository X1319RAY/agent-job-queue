package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/X1319RAY/agent-job-queue/internal/store"
	"net/url"
	"os"
	"strings"
)

const sessionUsage = `ajq session list [--project P]
ajq session get|events|close LANE
ajq session rotate LANE --reason TEXT [--digest]
ajq session unblock LANE --action retry|rotate --reason TEXT
LANE is an ID or project/agent/role.`

func cmdSession(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println(sessionUsage)
		return nil
	}
	op := args[0]
	args = args[1:]
	var id string
	if op != "list" {
		if len(args) == 0 {
			return fmt.Errorf("missing lane")
		}
		id = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	project := fs.String("project", "", "project filter")
	reason := fs.String("reason", "", "reason for change")
	digest := fs.Bool("digest", false, "use records only")
	action := fs.String("action", "", "retry or rotate")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	c, e := apiClient()
	if e != nil {
		return e
	}
	ctx := context.Background()
	if strings.Contains(id, "/") {
		parts := strings.Split(id, "/")
		if len(parts) != 3 {
			return fmt.Errorf("expected project/agent/role")
		}
		var result struct {
			Sessions []store.Lane `json:"sessions"`
		}
		if _, e = c.Do(ctx, "GET", "/sessions?project="+url.QueryEscape(parts[0]), nil, &result); e != nil {
			return e
		}
		id = ""
		for _, l := range result.Sessions {
			if l.Project == parts[0] && l.Agent == parts[1] && l.Role == parts[2] {
				id = l.ID
				break
			}
		}
		if id == "" {
			return store.ErrNotFound
		}
	}
	path, method := "/sessions/"+url.PathEscape(id), "GET"
	var body any
	switch op {
	case "list":
		path = "/sessions?project=" + url.QueryEscape(*project)
	case "get":
	case "events":
		path += "/events"
	case "rotate", "unblock", "close":
		method = "POST"
		path += "/" + op
		if op == "rotate" {
			if strings.TrimSpace(*reason) == "" {
				return fmt.Errorf("--reason required")
			}
			mode := "agent"
			if *digest {
				mode = "digest"
			}
			body = store.LaneChange{Reason: "manual", Detail: *reason, Handoff: mode}
		}
		if op == "unblock" {
			if strings.TrimSpace(*reason) == "" {
				return fmt.Errorf("--reason required")
			}
			body = store.LaneChange{Action: *action, Detail: *reason}
		}
	default:
		return fmt.Errorf("unknown session command %q", op)
	}
	var result json.RawMessage
	if _, e = c.Do(ctx, method, path, body, &result); e != nil {
		return e
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}
