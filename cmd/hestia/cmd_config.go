package main

import (
	"context"
	"fmt"

	"github.com/shreyash-lt/Hestia/internal/config"
)

func init() {
	register(command{
		name:    "config",
		usage:   "config set <key> <value> | config get [key]",
		summary: "read and write member config (~/.hestia/config.json)",
		run:     runConfig,
	})
}

func runConfig(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fail("expected 'set' or 'get'\nvalid keys: %v", config.Keys())
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	switch args[0] {
	case "set":
		if len(args) != 3 {
			return fail("usage: hestia config set <key> <value>\nvalid keys: %v", config.Keys())
		}
		if err := cfg.Set(args[1], args[2]); err != nil {
			return err
		}
		if err := cfg.Save(); err != nil {
			return err
		}
		fmt.Printf("%s = %s\n", args[1], args[2])
		return nil

	case "get":
		if len(args) == 2 {
			v, err := cfg.Get(args[1])
			if err != nil {
				return err
			}
			fmt.Println(v)
			return nil
		}
		fmt.Printf("# %s\n", config.Path())
		for _, kv := range cfg.All() {
			value := kv[1]
			if kv[0] == "auth_token" && value != "" {
				value = redact(value)
			}
			fmt.Printf("%-22s %s\n", kv[0], value)
		}
		return nil

	case "path":
		fmt.Println(config.Path())
		return nil
	}
	return fail("unknown config subcommand %q (want set, get or path)", args[0])
}

// redact keeps enough of a token to recognise it without printing it whole
// into a terminal that may be shared on a call.
func redact(s string) string {
	if len(s) <= 8 {
		return "********"
	}
	return s[:4] + "…" + s[len(s)-4:]
}
