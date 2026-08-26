package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/shreyash-lt/Hestia/internal/hub"
)

func init() {
	register(command{
		name:    "hub",
		usage:   "hub init|start|sessions",
		summary: "run the team hub (one member does this)",
		run:     runHub,
	})
}

func runHub(ctx context.Context, args []string) error {
	sub := "start"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		sub, args = args[0], args[1:]
	}

	fs := flag.NewFlagSet("hub "+sub, flag.ContinueOnError)
	port := fs.Int("port", 7777, "port to listen on")
	dataDir := fs.String("data-dir", "", "hub data dir (default ~/.hestia/hub or $HESTIA_HUB_DIR)")
	tunnel := fs.String("tunnel", "auto", "cloudflare | none | auto (cloudflare if cloudflared is installed)")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}

	store, err := hub.OpenStore(*dataDir, *port)
	if err != nil {
		return err
	}

	if sub == "sessions" {
		sessions, err := store.ListSessions()
		if err != nil {
			return err
		}
		if len(sessions) == 0 {
			fmt.Println("no sessions yet — create one with: hestia session new --name \"my-feature\"")
			return nil
		}
		for _, s := range sessions {
			fmt.Printf("%-20s %-28s created %s\n", s.ID, s.Name, s.CreatedAt.Local().Format("2006-01-02 15:04"))
		}
		return nil
	}
	if sub != "init" && sub != "start" {
		return fail("unknown hub subcommand %q (want init, start or sessions)", sub)
	}
	return serveHub(ctx, store, *port, *tunnel, sub == "init")
}

func serveHub(ctx context.Context, store *hub.Store, port int, tunnelMode string, ceremony bool) error {
	srv := hub.New(store)
	addrCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx, port, addrCh) }()

	var addr string
	select {
	case addr = <-addrCh:
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return nil
	}
	localURL := "http://" + addr
	token := store.Config().AuthToken

	publicURL := localURL
	if tunnelMode == "auto" {
		if _, err := exec.LookPath("cloudflared"); err == nil {
			tunnelMode = "cloudflare"
		} else {
			tunnelMode = "none"
		}
	}
	if tunnelMode == "cloudflare" {
		fmt.Fprintln(os.Stderr, "starting cloudflare quick tunnel…")
		t, err := hub.StartTunnel(ctx, localURL, 45*time.Second)
		switch {
		case err == hub.TunnelNotInstalled:
			fmt.Fprintln(os.Stderr, "cloudflared not installed — serving locally only.")
			fmt.Fprintln(os.Stderr, "install: https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/")
		case err != nil:
			fmt.Fprintf(os.Stderr, "tunnel failed (%v) — serving locally only.\n", err)
		default:
			publicURL = t.URL
			defer t.Stop()
		}
	}

	printBanner(store, publicURL, localURL, token, ceremony)

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, "\nshutting down hub…")
		return nil
	}
}

func printBanner(store *hub.Store, publicURL, localURL, token string, ceremony bool) {
	line := "──────────────────────────────────────────────────────────────"
	fmt.Printf("\n%s\n hestia hub is up\n%s\n", line, line)
	fmt.Printf(" data dir   %s\n", store.DataDir())
	fmt.Printf(" local      %s\n", localURL)
	if publicURL != localURL {
		fmt.Printf(" public     %s\n", publicURL)
	}
	fmt.Printf(" token      %s\n", token)
	// A clickable link: the UI moves the token into localStorage and strips it
	// from the address bar on load, so nobody has to copy-paste it by hand.
	fmt.Printf(" web UI     %s/?token=%s\n", publicURL, token)

	if sessions, err := store.ListSessions(); err == nil && len(sessions) > 0 {
		fmt.Printf("\n existing sessions (reused, never recreated):\n")
		for _, s := range sessions {
			fmt.Printf("   %-20s %s\n", s.ID, s.Name)
		}
	}
	fmt.Printf("\n send this to your teammates:\n")
	fmt.Printf("   hestia config set hub_url %s && hestia config set auth_token %s\n", publicURL, token)
	if ceremony {
		fmt.Printf("\n then create a session:  hestia session new --name \"my-feature\"\n")
	}
	fmt.Printf("%s\n\n", line)
}
