package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/shreyash-lt/Hestia/internal/hooks"
)

func init() {
	register(command{
		name:    "sync-hook",
		usage:   "sync-hook",
		summary: "Claude Code Stop hook: sync your work to the team (reads hook JSON on stdin)",
		run:     runSyncHook,
	})
	register(command{
		name:    "digest",
		usage:   "digest [--if-active] [--max-lines N]",
		summary: "print what the team has said since your last digest",
		run:     runDigest,
	})
}

// runSyncHook always exits 0. A hook that fails loudly would interrupt the
// developer's session for a problem that is entirely hestia's own.
func runSyncHook(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sync-hook", flag.ContinueOnError)
	verbose := fs.Bool("v", false, "explain what the sync did (for debugging)")
	force := fs.Bool("force", false, "sync even if the delta looks too small to bother with")
	if err := fs.Parse(args); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, hooks.SyncTimeout)
	defer cancel()

	start := time.Now()
	syncFn := hooks.Sync
	if *force {
		syncFn = hooks.SyncForce
	}
	res, err := syncFn(ctx, os.Stdin)
	if *verbose {
		switch {
		case err != nil:
			fprintf("sync failed after %s: %v\n", time.Since(start).Round(time.Millisecond), err)
		case res.Skipped != "":
			fprintf("skipped after %s: %s\n", time.Since(start).Round(time.Millisecond), res.Skipped)
		default:
			fprintf("synced in %s (notice posted: %v)\n%s\n", time.Since(start).Round(time.Millisecond), res.Notified, res.Updates)
		}
	}
	return nil
}

func runDigest(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("digest", flag.ContinueOnError)
	ifActive := fs.Bool("if-active", false, "print nothing unless a hestia session is active (for the SessionStart hook)")
	maxLines := fs.Int("max-lines", 30, "maximum digest lines")
	keep := fs.Bool("keep-cursor", false, "do not advance the read cursor")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out, err := hooks.Digest(ctx, *ifActive, *maxLines, !*keep)
	if err != nil {
		if *ifActive {
			return nil
		}
		return err
	}
	if out != "" {
		fmt.Print(out)
	}
	return nil
}
