package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
)

const killSwitchUsage = "ajq killswitch status|on|off"

func cmdKillSwitch(args []string) error {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "-h" || args[0] == "--help")) {
		fmt.Println(killSwitchUsage)
		return nil
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: %s", killSwitchUsage)
	}

	method := http.MethodGet
	var body any
	switch args[0] {
	case "status":
	case "on", "off":
		method = http.MethodPost
		body = map[string]bool{"engaged": args[0] == "on"}
	default:
		return fmt.Errorf("killswitch: unknown subcommand %q (want status, on or off)", args[0])
	}

	c, err := apiClient()
	if err != nil {
		return err
	}
	var out json.RawMessage
	if _, err := c.Do(context.Background(), method, "/killswitch", body, &out); err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
