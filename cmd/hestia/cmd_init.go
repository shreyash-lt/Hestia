package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

func init() {
	register(command{
		name:    "init",
		usage:   "init --hub-url URL --token T --role backend",
		summary: "configure this member in one go; re-run any time to update",
		run:     runInit,
	})
}

func runInit(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	hubURL := fs.String("hub-url", "", "hub URL — the link the hub printed works as-is, token and all")
	token := fs.String("token", "", "auth token (not needed if it is already in --hub-url)")
	role := fs.String("role", "", "your role: be | fe | qa")
	name := fs.String("name", "", "your display name in chat")
	session := fs.String("session", "", "active session id")
	mode := fs.String("ember-mode", "", "echo (free, canned replies) | claude (real ember turns)")
	model := fs.String("model", "", "model for ember turns, e.g. sonnet")
	noVerify := fs.Bool("no-verify", false, "skip checking that the hub is reachable")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	existed := cfg.HubURL != "" || cfg.DefaultRole != ""

	// A pasted link may carry the token in its query string.
	if *hubURL != "" {
		parsed, embedded, err := config.ParseConnectURL(*hubURL)
		if err != nil {
			return fail("--hub-url: %v", err)
		}
		*hubURL = parsed
		if embedded != "" && *token == "" {
			*token = embedded
		}
	}

	// Only ask for what is still missing, and only when someone is there to
	// answer. A non-interactive run says what to pass instead of hanging.
	if !existed {
		if *hubURL == "" {
			*hubURL = prompt("Hub URL (from your hub operator): ")
			if parsed, embedded, err := config.ParseConnectURL(*hubURL); err == nil {
				*hubURL = parsed
				if embedded != "" && *token == "" {
					*token = embedded
				}
			}
		}
		if *token == "" {
			*token = prompt("Auth token (printed by the hub on start): ")
		}
		if *role == "" {
			*role = prompt("Your role [backend/frontend/qa]: ")
		}
	}
	if !existed && *hubURL == "" {
		return fail("nothing to configure.\n" +
			"  hestia init --hub-url <url> --token <token> --role backend|fe|qa")
	}

	changes := []string{}
	set := func(key, value string) error {
		if value == "" {
			return nil
		}
		old, _ := cfg.Get(key)
		if old == value {
			return nil
		}
		if err := cfg.Set(key, value); err != nil {
			return fail("%s: %v", key, err)
		}
		changes = append(changes, describeChange(key, old, value))
		return nil
	}
	for _, kv := range [][2]string{
		{"hub_url", *hubURL}, {"auth_token", *token}, {"default_role", *role},
		{"name", *name}, {"active_session", *session},
		{"ember_mode", *mode}, {"ember_model", *model},
	} {
		if err := set(kv[0], kv[1]); err != nil {
			return err
		}
	}
	// Every member needs a stable identity, generated once and never changed:
	// it is how the hub and a dashboard know which sessions are yours.
	if created, err := cfg.EnsureUserID(); err == nil && created {
		changes = append(changes, "user_id = "+cfg.UserID+" (new)")
	}

	// A first init should have a name even if none was given.
	if cfg.Name == "" {
		if err := cfg.Set("name", cfg.DisplayName()); err == nil {
			changes = append(changes, "name = "+cfg.Name)
		}
	}
	if err := cfg.Save(); err != nil {
		return err
	}

	switch {
	case !existed:
		fmt.Printf("initialised %s\n", config.Path())
	case len(changes) == 0:
		fmt.Printf("already configured; nothing changed (%s)\n", config.Path())
	default:
		fmt.Printf("updated %s\n", config.Path())
	}
	for _, c := range changes {
		fmt.Printf("  %s\n", c)
	}

	if *noVerify {
		return nil
	}
	return verifyHub(ctx, cfg)
}

// verifyHub reports whether the settings just written actually work, so a
// wrong token surfaces here rather than at the first ask_team.
func verifyHub(ctx context.Context, cfg *config.Config) error {
	client, err := hubclient.New(cfg)
	if err != nil {
		return nil // no hub configured yet; nothing to check
	}
	fmt.Printf("\nchecking %s … ", cfg.HubURL)
	switch err := client.Health(ctx); {
	case err == nil:
		fmt.Println("reachable, token accepted")
	case hubclient.IsUnauthorized(err):
		fmt.Println("reachable, but the token was REJECTED")
		fmt.Println("  ask the hub operator for the current token, then:")
		fmt.Println("    hestia init --token <token>")
		return nil
	default:
		fmt.Println("UNREACHABLE")
		fmt.Println("  the hub may be down, or its tunnel URL changed on restart:")
		fmt.Println("    hestia init --hub-url <new-url>")
		return nil
	}

	fmt.Printf("\nyou are %s (%s) on this machine — every Claude Code session here\nreports as this user, so `hestia sessions --mine` shows your teams.\n",
		cfg.DisplayName(), cfg.UserID)

	if cfg.ActiveSession != "" {
		fmt.Printf("\nStart your daemon:\n  hestia join %s --role %s\n", cfg.ActiveSession, cfg.DefaultRole)
		return nil
	}
	sessions, err := client.ListSessions(ctx)
	if err != nil || len(sessions) == 0 {
		fmt.Printf("\nno sessions on the hub yet. Create one:\n  hestia session new --name \"my-feature\"\n")
		return nil
	}
	fmt.Printf("\nsessions on this hub:\n")
	for _, s := range sessions {
		fmt.Printf("  %-20s %s\n", s.ID, s.Name)
	}
	fmt.Printf("\njoin one:\n  hestia join %s --role %s\n", sessions[0].ID, orDash(cfg.DefaultRole))
	return nil
}

// describeChange renders one setting change, keeping secrets out of the output.
func describeChange(key, old, value string) string {
	if key == "auth_token" {
		if old == "" {
			return "auth_token set"
		}
		return "auth_token changed"
	}
	if old == "" {
		return fmt.Sprintf("%s = %s", key, value)
	}
	return fmt.Sprintf("%s: %s -> %s", key, old, value)
}

// prompt asks for one value, returning "" when there is no one to ask.
func prompt(question string) string {
	fi, err := os.Stdin.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return ""
	}
	fmt.Print(question)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return ""
	}
	return strings.TrimSpace(line)
}
