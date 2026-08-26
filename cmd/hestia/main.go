// Command hestia is the whole system in one binary: hub, member daemon, MCP
// server and Claude Code hook helper. The subcommand selects the mode.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"syscall"
)

// command is one subcommand. Keeping this table flat and explicit means
// `hestia help` can never drift from what actually runs.
type command struct {
	name    string
	usage   string
	summary string
	run     func(ctx context.Context, args []string) error
}

var commands []command

func register(c command) { commands = append(commands, c) }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	args := os.Args[1:]
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		usage(os.Stdout)
		return
	}
	name := args[0]
	for _, c := range commands {
		if c.name == name {
			if err := c.run(ctx, args[1:]); err != nil {
				if errors.Is(err, context.Canceled) {
					return // Ctrl-C is not an error
				}
				fmt.Fprintf(os.Stderr, "hestia %s: %v\n", name, err)
				os.Exit(1)
			}
			return
		}
	}
	fmt.Fprintf(os.Stderr, "hestia: unknown command %q\n\n", name)
	usage(os.Stderr)
	os.Exit(2)
}

func usage(w *os.File) {
	fmt.Fprint(w, "hestia — a hearth for Claude Code sessions\n\nUsage: hestia <command> [flags]\n\nCommands:\n")
	sorted := append([]command(nil), commands...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	width := 0
	for _, c := range sorted {
		if n := len(c.usage); n > width {
			width = n
		}
	}
	for _, c := range sorted {
		fmt.Fprintf(w, "  %-*s   %s\n", width, c.usage, c.summary)
	}
	fmt.Fprint(w, "\nEnvironment:\n")
	fmt.Fprint(w, "  HESTIA_HOME      client config + state dir (default ~/.hestia)\n")
	fmt.Fprint(w, "  HESTIA_HUB_DIR   hub data dir (default ~/.hestia/hub)\n")
}

// fail builds a user-facing error without a stack of wrapping.
func fail(format string, args ...any) error { return fmt.Errorf(format, args...) }

// parseArgs parses flags that may appear before, after, or between positional
// arguments, and returns the positionals.
//
// Go's flag package stops at the first non-flag argument, which would silently
// drop the flag in `hestia join brave-otter-42 --role backend` — the most natural
// way to type it. Parsing in rounds keeps that form working.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}
