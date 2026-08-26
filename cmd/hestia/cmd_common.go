package main

import (
	"context"
	"fmt"
	"os"

	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// clientFromConfig loads member config and builds a hub client, turning the
// two common misconfigurations into actionable messages.
func clientFromConfig() (*config.Config, *hubclient.Client, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	c, err := hubclient.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	return cfg, c, nil
}

// resolveSession picks the session to act on: an explicit flag, else the
// active session recorded by `hestia join`.
func resolveSession(cfg *config.Config, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if cfg.ActiveSession != "" {
		return cfg.ActiveSession, nil
	}
	return "", fail("no session (pass --session <id>, or join one: hestia join <session-id> --role backend)")
}

// resolveRole picks the role: an explicit flag, else the configured default.
func resolveRole(cfg *config.Config, explicit string) (string, error) {
	role := explicit
	if role == "" {
		role = cfg.DefaultRole
	}
	if role == "" {
		return "", fail("no role (pass --role backend|fe|qa, or: hestia config set default_role be)")
	}
	return role, nil
}

// checkHub verifies the hub is reachable and the token works, so every command
// fails with one clear line instead of a transport error.
func checkHub(ctx context.Context, c *hubclient.Client) error {
	err := c.Health(ctx)
	switch {
	case err == nil:
		return nil
	case hubclient.IsUnauthorized(err):
		return fail("hub rejected the auth token — ask the hub operator for the current one:\n  hestia config set auth_token <token>")
	case err != nil:
		return fail("hub at %s is unreachable (%v)\nif the tunnel restarted, its URL changed:\n  hestia config set hub_url <new-url>", c.BaseURL, err)
	}
	return nil
}

func fprintf(format string, args ...any) { fmt.Fprintf(os.Stderr, format, args...) }

// first returns the first element of a slice, or "".
func first(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
