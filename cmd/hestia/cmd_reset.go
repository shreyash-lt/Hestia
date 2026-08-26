package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hub"
)

func init() {
	register(command{
		name:    "reset",
		usage:   "reset --hub | --sessions | --all",
		summary: "wipe the hub, or forget joined sessions (never touches your Claude Code setup)",
		run:     runReset,
	})
}

func runReset(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("reset", flag.ContinueOnError)
	resetHub := fs.Bool("hub", false, "delete the hub entirely: hub.json, its auth token, and every session it stores")
	resetSessions := fs.Bool("sessions", false, "forget every session: clears this machine's join state, and removes the sessions from a local hub while keeping the hub and its token")
	all := fs.Bool("all", false, "both of the above")
	dataDir := fs.String("data-dir", "", "hub data dir (default ~/.hestia/hub or $HESTIA_HUB_DIR)")
	yes := fs.Bool("yes", false, "skip the confirmation prompt")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	if *all {
		*resetHub, *resetSessions = true, true
	}
	if !*resetHub && !*resetSessions {
		fs.Usage()
		return fail("choose what to reset: --hub, --sessions, or --all")
	}

	dir := *dataDir
	if dir == "" {
		dir = hub.DefaultDataDir()
	}

	// Say exactly what is about to be destroyed before destroying it.
	fmt.Println("This will permanently delete:")
	if *resetHub {
		fmt.Printf("  - the whole hub data dir %s\n", dir)
		fmt.Println("    (its auth token too — teammates will need the new one)")
	} else if *resetSessions {
		fmt.Printf("  - every session in %s (the hub and its token stay)\n", dir)
	}
	if *resetSessions {
		fmt.Printf("  - this machine's join state in %s\n", config.Home())
	}
	fmt.Println("\nYour Claude Code setup is NOT touched: hooks, settings.json and the")
	fmt.Println("hestia MCP registration all stay exactly as they are.")

	if !*yes && !confirm() {
		fmt.Println("cancelled")
		return nil
	}

	if *resetHub {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove hub data dir: %w", err)
		}
		fmt.Printf("removed the hub at %s\n", dir)
	} else if *resetSessions {
		// Only a hub that actually lives here can have its sessions cleared;
		// a remote hub is somebody else's to reset.
		if _, err := os.Stat(dir); err == nil {
			store, err := hub.OpenStore(dir, 0)
			if err != nil {
				return err
			}
			n, err := store.DeleteAllSessions()
			if err != nil {
				return err
			}
			fmt.Printf("removed %d session(s) from the hub at %s (token kept)\n", n, dir)
		}
	}

	if *resetSessions {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		was := cfg.ActiveSession
		cfg.ActiveSession = ""
		if err := cfg.Save(); err != nil {
			return err
		}
		n, err := config.ClearState()
		if err != nil {
			return err
		}
		if was != "" {
			fmt.Printf("left session %s\n", was)
		}
		fmt.Printf("cleared %d local cursor/sync file(s)\n", n)
		fmt.Println("kept: hub_url, auth_token, name and role — you can rejoin straight away")
	}
	return nil
}

// confirm asks before an irreversible delete. Anything other than a typed
// "yes" is a no, and a run with nothing to read from — a pipe, /dev/null, CI —
// refuses rather than guessing, so a script can never wipe a hub by accident.
//
// Note this deliberately does not test for a terminal: /dev/null reports
// itself as a character device, so a Stat-based check would sail past it and
// then fail silently on EOF.
func confirm() bool {
	fmt.Print("\nType 'yes' to continue: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && strings.TrimSpace(line) == "" {
		fmt.Println("\n(no input to read — pass --yes to confirm)")
		return false
	}
	return strings.TrimSpace(strings.ToLower(line)) == "yes"
}
