package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/distill"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/transcript"
)

// bootstrapMaxChars caps how much transcript text goes into one distillation.
const bootstrapMaxChars = 120_000

// EmptyRoleFile is the skeleton written when there is nothing to distil, so
// teammates' delegates always find the expected section structure.
func EmptyRoleFile(role string) string {
	return fmt.Sprintf(`# %s — role context

## Current interfaces
_nothing yet_

## Decisions
_nothing yet_

## Recent changes
_nothing yet_

## Work in flight
_nothing yet_

## Open questions / pending for real session
_nothing yet_
`, strings.ToUpper(role))
}

// Bootstrap fills an empty role file from this member's recent Claude Code
// transcripts (DESIGN.md §8.1), then announces the join in chat.
//
// It is a no-op when the role file already has content: re-joining a session
// must never overwrite context the team has been building on.
func (d *Daemon) Bootstrap(ctx context.Context, cwd string, transcriptCount int) error {
	existing, err := d.Client.Role(ctx, d.SessionID, d.Role)
	if err != nil {
		return err
	}
	if hasContent(existing) {
		d.Log.Printf("role file for %s already has content — keeping it", d.Role)
		d.announce(ctx, fmt.Sprintf("%s joined (%s).", strings.ToUpper(d.Role), d.Name))
		return nil
	}

	body, note := d.distillBootstrap(ctx, cwd, transcriptCount)
	if err := d.Client.PutRole(ctx, d.SessionID, d.Role, body); err != nil {
		return err
	}
	d.announce(ctx, fmt.Sprintf("%s joined (%s); %s", strings.ToUpper(d.Role), d.Name, note))
	return nil
}

// distillBootstrap returns the role file body and a one-line note for chat.
func (d *Daemon) distillBootstrap(ctx context.Context, cwd string, count int) (body, note string) {
	if d.Runner.Mode() == "echo" {
		return EmptyRoleFile(d.Role), "context left empty (echo mode)."
	}
	paths, err := transcript.Recent(cwd, count)
	if err != nil || len(paths) == 0 {
		d.Log.Printf("no transcripts to bootstrap from: %v", err)
		return EmptyRoleFile(d.Role), "no local transcripts found, so context starts empty."
	}

	var merged transcript.Delta
	for i := len(paths) - 1; i >= 0; i-- { // oldest first
		delta, err := transcript.Read(paths[i], "")
		if err != nil {
			continue
		}
		merged.Entries = append(merged.Entries, delta.Entries...)
	}
	if merged.Empty() {
		return EmptyRoleFile(d.Role), "recent transcripts had nothing to distil."
	}

	d.Log.Printf("bootstrapping context from %d transcript(s), %d turns", len(paths), len(merged.Entries))
	prompt, err := distill.Render(distill.TemplateBootstrap, distill.Vars{
		Role:       d.Role,
		MemberName: d.Name,
		Transcript: merged.Format(bootstrapMaxChars),
	})
	if err != nil {
		return EmptyRoleFile(d.Role), "bootstrap prompt failed; context starts empty."
	}
	out, err := d.Runner.Run(ctx, prompt)
	if err != nil || strings.TrimSpace(out) == "" {
		d.Log.Printf("bootstrap distillation failed: %v", err)
		return EmptyRoleFile(d.Role), "bootstrap distillation failed; context starts empty."
	}
	return out, fmt.Sprintf("context bootstrapped from %d recent session(s).", len(paths))
}

// announce posts a notice. A failure here is logged, never fatal: not being
// able to say hello must not stop the daemon from working.
func (d *Daemon) announce(ctx context.Context, body string) {
	if _, err := d.Client.Post(ctx, d.SessionID, hub.PostMessage{
		From: d.Role, To: "all", Type: chatfmt.TypeNotice, Body: body,
	}); err != nil {
		d.Log.Printf("announce: %v", err)
	}
}

// hasContent reports whether a role file holds anything beyond the empty
// skeleton's placeholders.
func hasContent(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || line == "_nothing yet_" || line == "_(empty)_" {
			continue
		}
		return true
	}
	return false
}
