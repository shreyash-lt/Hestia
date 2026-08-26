package main

import (
	"context"
	"flag"
	"fmt"
	"sort"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

func init() {
	register(command{
		name:    "session",
		usage:   "session new --name X | session list",
		summary: "create or list team sessions on the hub",
		run:     runSession,
	})
	register(command{
		name:    "post",
		usage:   `post "msg" [--to frontend]`,
		summary: "post a message to the team chat as yourself",
		run:     runPost,
	})
	register(command{
		name:    "status",
		usage:   "status",
		summary: "show hub reachability, session, role and sync state",
		run:     runStatus,
	})
	register(command{
		name:    "leave",
		usage:   "leave",
		summary: "clear the active session for this member",
		run:     runLeave,
	})
}

func runSession(ctx context.Context, args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("session "+sub, flag.ContinueOnError)
	name := fs.String("name", "", "session name")
	mine := fs.Bool("mine", false, "only sessions this user takes part in")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	cfg, c, err := clientFromConfig()
	if err != nil {
		return err
	}
	if err := checkHub(ctx, c); err != nil {
		return err
	}

	switch sub {
	case "new":
		if *name == "" {
			*name = strings.Join(positional, " ")
		}
		sess, err := c.CreateSession(ctx, *name)
		if err != nil {
			return err
		}
		fmt.Println(sess.ID)
		fprintf("\nsession %q created. Share this with your team:\n  hestia join %s --role backend|fe|qa\n", sess.Name, sess.ID)
		return nil

	case "list":
		var sessions []hub.SessionView
		if *mine {
			if cfg.UserID == "" {
				return fail("this machine has no user id yet — run: hestia init")
			}
			sessions, err = c.MySessions(ctx, cfg.UserID)
		} else {
			sessions, err = c.ListSessions(ctx)
		}
		if err != nil {
			return err
		}
		if len(sessions) == 0 {
			fmt.Println("no sessions yet — create one: hestia session new --name \"my-feature\"")
			return nil
		}
		for _, s := range sessions {
			marker := "  "
			if s.ID == cfg.ActiveSession {
				marker = "* "
			}
			online := "-"
			if len(s.Online) > 0 {
				online = strings.Join(s.Online, ",")
			}
			people := make([]string, 0, len(s.Users))
			for _, u := range s.Users {
				label := u.Name
				if label == "" {
					label = u.ID
				}
				if u.ID == cfg.UserID {
					label += " (you)"
				}
				people = append(people, label)
			}
			sort.Strings(people)
			fmt.Printf("%s%-20s %-24s online: %-12s members: %s\n",
				marker, s.ID, s.Name, online, orDash(strings.Join(people, ", ")))
		}
		return nil
	}
	return fail("unknown session subcommand %q (want new or list)", sub)
}

func runPost(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("post", flag.ContinueOnError)
	to := fs.String("to", "all", "recipient: all | be | fe | qa")
	session := fs.String("session", "", "session id (default: active session)")
	msgType := fs.String("type", "", "message type (default: question when --to is a role, else chat)")
	asRole := fs.String("as", "", "post as this role instead of your configured one")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	body := strings.TrimSpace(strings.Join(positional, " "))
	if body == "" {
		return fail(`usage: hestia post "your message" [--to frontend]`)
	}

	cfg, c, err := clientFromConfig()
	if err != nil {
		return err
	}
	sessionID, err := resolveSession(cfg, *session)
	if err != nil {
		return err
	}
	if err := checkHub(ctx, c); err != nil {
		return err
	}

	from := *asRole
	if from == "" {
		from = cfg.DefaultRole
	}
	if from == "" {
		from = chatfmt.HumanName(cfg.DisplayName())
	}
	// Addressing a specific role means you want an answer from it; broadcast
	// means you are just talking. Getting this default right is what makes
	// `hestia post "..." --to backend` actually wake the BE ember.
	t := chatfmt.Type(*msgType)
	if t == "" {
		t = chatfmt.TypeChat
		if *to != "all" {
			t = chatfmt.TypeQuestion
		}
	}
	msg, err := c.Post(ctx, sessionID, hub.PostMessage{From: from, To: *to, Type: t, Body: body})
	if err != nil {
		return err
	}
	fmt.Printf("%s posted to %s\n", msg.ID, sessionID)
	return nil
}

func runStatus(ctx context.Context, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	fmt.Printf("home           %s\n", config.Home())
	fmt.Printf("name           %s\n", cfg.DisplayName())
	fmt.Printf("user           %s\n", orDash(cfg.UserID))
	fmt.Printf("role           %s\n", orDash(cfg.DefaultRole))
	fmt.Printf("ember mode  %s\n", cfg.EmberMode)
	fmt.Printf("hub_url        %s\n", orDash(cfg.HubURL))
	if cfg.HubURL == "" {
		fmt.Println("\nnot configured yet:\n  hestia config set hub_url <url>\n  hestia config set auth_token <token>")
		return nil
	}

	c, err := hubclient.New(cfg)
	if err != nil {
		return err
	}
	if err := c.Health(ctx); err != nil {
		fmt.Printf("hub            UNREACHABLE (%v)\n", err)
		return nil
	}
	fmt.Printf("hub            reachable\n")

	if cfg.ActiveSession == "" {
		fmt.Printf("session        - (join one: hestia join <session-id> --role %s)\n", orDash(cfg.DefaultRole))
		return nil
	}
	sess, err := c.GetSession(ctx, cfg.ActiveSession)
	if err != nil {
		fmt.Printf("session        %s (not on hub: %v)\n", cfg.ActiveSession, err)
		return nil
	}
	fmt.Printf("session        %s (%s)\n", sess.ID, sess.Name)
	fmt.Printf("online now     %s\n", orDash(strings.Join(sess.Online, ", ")))
	for _, role := range chatfmt.Roles {
		info, ok := sess.RolesSeen[role]
		if !ok {
			continue
		}
		last := "never"
		if !info.LastSync.IsZero() {
			last = info.LastSync.Local().Format("2006-01-02 15:04:05")
		}
		fmt.Printf("  %-3s %-12s last sync %s\n", role, info.Name, last)
	}
	return nil
}

func runLeave(ctx context.Context, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.ActiveSession == "" {
		fmt.Println("not in a session")
		return nil
	}
	was := cfg.ActiveSession
	cfg.ActiveSession = ""
	if err := cfg.Save(); err != nil {
		return err
	}
	fmt.Printf("left %s\n", was)
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
