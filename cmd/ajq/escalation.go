package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
)

const escalationUsage = `ajq escalation list [--state open|resolved] [--forwarded true|false] [--after ID] [--limit N]
ajq escalation resolve ID --action close|forward [--outcome next|done] [--note TEXT]
Escalations are read and resolved by the orchestrator ("role": "orchestrator") and the owner.`

func cmdEscalation(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println(escalationUsage)
		return nil
	}
	op, args := args[0], args[1:]
	var id string
	if op == "resolve" {
		if len(args) == 0 {
			return fmt.Errorf("escalation resolve: missing id")
		}
		id, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	state := fs.String("state", "", "open or resolved")
	forwarded := fs.String("forwarded", "", "true or false")
	outcome := fs.String("outcome", "", "project_idle close: next or done")
	after := fs.String("after", "", "only escalations after this id")
	limit := fs.String("limit", "", "maximum to return (1-1000)")
	action := fs.String("action", "", "close or forward")
	note := fs.String("note", "", "note (at most 500 characters)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("escalation %s: unexpected arguments", op)
	}
	method, path := http.MethodGet, ""
	var body any
	switch op {
	case "list":
		q := url.Values{}
		for k, v := range map[string]string{"state": *state, "forwarded": *forwarded, "after": *after, "limit": *limit} {
			if v != "" {
				q.Set(k, v)
			}
		}
		path = "/escalations?" + q.Encode()
	case "resolve":
		if *action == "" {
			return fmt.Errorf("escalation resolve: --action close|forward required")
		}
		method, path = http.MethodPost, "/escalations/"+url.PathEscape(id)+"/resolve"
		req := map[string]string{"action": *action, "note": *note}
		if *outcome != "" {
			req["outcome"] = *outcome
		}
		body = req
	default:
		return fmt.Errorf("escalation: unknown subcommand %q", op)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	var out json.RawMessage
	if _, err := c.Do(context.Background(), method, path, body, &out); err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
