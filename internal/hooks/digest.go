package hooks

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// Digest is the SessionStart hook. Its stdout is injected into the outer
// session's context, so it must stay short and say nothing at all when there
// is nothing to say (DESIGN.md §9).
//
// This is the path by which a `needs_real_session` question actually reaches
// the developer: their delegate could not answer it, so it waits here until
// their next session starts.
func Digest(ctx context.Context, ifActive bool, maxLines int, advance bool) (string, error) {
	cfg, err := config.Load()
	if err != nil {
		if ifActive {
			return "", nil
		}
		return "", err
	}
	if cfg.ActiveSession == "" || cfg.HubURL == "" {
		if ifActive {
			return "", nil // the common case: hestia is not in use here
		}
		return "", fmt.Errorf("no active session (hestia join <session-id> --role be)")
	}

	// As a SessionStart hook this runs in every project. Injecting the team's
	// chatter into a session about an unrelated repo is exactly the context
	// contamination hestia exists to prevent, so stay quiet there. Running
	// `hestia digest` by hand still works from anywhere.
	if ifActive {
		cwd, err := os.Getwd()
		if err != nil || !cfg.InProject(cwd) {
			return "", nil
		}
	}

	client, err := hubclient.New(cfg)
	if err != nil {
		if ifActive {
			return "", nil
		}
		return "", err
	}
	member := cfg.DefaultRole
	if member == "" {
		member = cfg.Name
	}
	d, err := client.Digest(ctx, cfg.ActiveSession, member, cfg.DefaultRole, "", maxLines, advance)
	if err != nil {
		if ifActive {
			return "", nil // a hub that is down must never break session start
		}
		return "", err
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
		fmt.Fprintf(&b, "\n%d item(s) above need YOUR session — your delegate could not answer them. "+
			"Reply with the hestia MCP tool `notify_team`, or `hestia post \"...\" --to <role>`.\n", d.Pending)
	}
	return b.String(), nil
}
