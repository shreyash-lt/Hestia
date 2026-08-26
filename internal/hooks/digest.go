package hooks

import (
	"context"
	"fmt"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// Digest is the SessionStart hook. Its stdout is injected into the outer
// session's context, so it must stay short and say nothing at all when there
// is nothing to say (DESIGN.md §9).
//
// This is the path by which a `needs_real_session` question actually reaches
// the developer: their ember could not answer it, so it waits here until
// their next session starts.
func Digest(ctx context.Context, ifActive bool, maxLines int, advance bool) (string, error) {
	quiet := func(err error) (string, error) {
		if ifActive {
			return "", nil
		}
		return "", err
	}

	cfg, err := config.Load()
	if err != nil {
		return quiet(err)
	}
	if cfg.HubURL == "" {
		return quiet(fmt.Errorf("no hub configured (hestia init --hub-url <url>)"))
	}

	// Which team is this session part of? As a SessionStart hook this runs in
	// every Claude Code session on the machine, so an unbound session gets
	// nothing: injecting another team's chatter into unrelated work is exactly
	// the context contamination hestia exists to prevent.
	session, role := cfg.ActiveSession, cfg.DefaultRole
	if claudeSession := config.CurrentSessionID(); claudeSession != "" {
		bindings, err := config.LoadBindings()
		if err != nil {
			return quiet(err)
		}
		bind, ok := bindings.Get(claudeSession)
		if !ok {
			if ifActive {
				return "", nil
			}
			return "", fmt.Errorf("this Claude Code session is not bound (hestia bind <session-id> --role backend)")
		}
		session, role = bind.Session, bind.Role
	} else if ifActive {
		// Running as a hook with no session id to check: stay quiet rather
		// than guessing which team this belongs to.
		return "", nil
	}
	if session == "" {
		return quiet(fmt.Errorf("no session bound (hestia bind <session-id> --role backend)"))
	}

	client, err := hubclient.New(cfg)
	if err != nil {
		return quiet(err)
	}
	member := role
	if member == "" {
		member = cfg.DisplayName()
	}
	d, err := client.Digest(ctx, session, member, role, "", maxLines, advance)
	if err != nil {
		// A hub that is down must never break session start.
		return quiet(err)
	}
	if d.Count == 0 {
		if ifActive {
			return "", nil
		}
		return "hestia: nothing new since your last digest.\n", nil
	}

	var b strings.Builder
	b.WriteString(d.Markdown)
	if d.Pending > 0 {
		fmt.Fprintf(&b, "\n%d item(s) above need YOUR session — your ember could not answer them. "+
			"Reply with the hestia MCP tool `notify_team`, or `hestia post \"...\" --to <role>`.\n", d.Pending)
	}
	return b.String(), nil
}
