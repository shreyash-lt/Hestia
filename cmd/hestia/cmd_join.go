package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/shreyash-lt/Hestia/internal/daemon"
	"github.com/shreyash-lt/Hestia/internal/distill"
)

func init() {
	register(command{
		name:    "join",
		usage:   "join <session-id> --role be",
		summary: "run this member's daemon: answers teammates as your delegate",
		run:     runJoin,
	})
}

func runJoin(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	role := fs.String("role", "", "your role: be | fe | qa")
	name := fs.String("name", "", "your display name (default: config name)")
	cwd := fs.String("cwd", "", "project dir whose Claude Code transcripts seed your context (default: current dir)")
	noBootstrap := fs.Bool("no-bootstrap", false, "skip seeding the role file from local transcripts")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	sessionID := first(positional)
	if sessionID == "" {
		return fail("usage: hestia join <session-id> --role be|fe|qa")
	}

	cfg, c, err := clientFromConfig()
	if err != nil {
		return err
	}
	if *name != "" {
		cfg.Name = *name
	}
	r, err := resolveRole(cfg, *role)
	if err != nil {
		return err
	}
	if err := checkHub(ctx, c); err != nil {
		return err
	}
	if _, err := c.GetSession(ctx, sessionID); err != nil {
		return fail("session %q not found on the hub (list them: hestia session list)", sessionID)
	}

	// Record the active session so the MCP tools, hooks and `hestia post` all
	// act on the same one without repeating flags.
	cfg.ActiveSession = sessionID
	cfg.DefaultRole = r

	// Scope the Claude Code hooks to this codebase. Without it the Stop hook
	// would distil work from every other project on this machine into this
	// member's role file.
	projectDir := *cwd
	if projectDir == "" {
		projectDir, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(projectDir); err == nil {
		projectDir = abs
	}
	cfg.ProjectDir = projectDir
	if err := cfg.Save(); err != nil {
		return err
	}

	runner := distill.NewRunner(cfg.DelegateMode, cfg.ClaudeBin, cfg.DelegateModel, r)
	d := daemon.New(c, cfg, sessionID, r, runner)

	if !*noBootstrap {
		dir := *cwd
		if dir == "" {
			dir, _ = os.Getwd()
		}
		if err := d.Bootstrap(ctx, dir, cfg.BootstrapTranscripts); err != nil {
			fprintf("bootstrap: %v\n", err)
		}
	}

	fmt.Printf("joined %s as %s (%s). Keep this running; Ctrl-C to stop.\n", sessionID, r, cfg.DisplayName())
	if cfg.DelegateMode == "echo" {
		fmt.Println("delegate mode is 'echo' — canned replies, no AI calls. Switch with: hestia config set delegate_mode claude")
	}
	return d.Run(ctx)
}
