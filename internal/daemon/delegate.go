package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/distill"
	"github.com/shreyash-lt/Hestia/internal/hub"
)

// maxArtifactReads bounds the READ_ARTIFACT loop (DESIGN.md §8.2): after this
// many rounds the delegate must answer with what it has.
const maxArtifactReads = 2

// maxDelegateRounds is the hard ceiling on model invocations per turn,
// including the round that tells the delegate it is out of artifact reads.
// Without it, a delegate that stubbornly replies READ_ARTIFACT every time
// would loop forever, burning tokens on every iteration.
const maxDelegateRounds = maxArtifactReads + 2

// recentChatWindow is how many prior messages a delegate sees.
const recentChatWindow = 20

// handle runs one delegate turn for an incoming message and posts the reply.
func (d *Daemon) handle(ctx context.Context, incoming chatfmt.Message) error {
	if answered, err := d.alreadyAnswered(ctx, incoming.ID); err == nil && answered {
		d.Log.Printf("%s already has an answer in chat — skipping", incoming.ID)
		return nil
	}
	d.Log.Printf("delegate turn for %s (from %s)", incoming.ID, incoming.From)

	vars, err := d.assembleVars(ctx, incoming)
	if err != nil {
		return err
	}

	reply, err := d.runWithArtifactLoop(ctx, vars)
	if err != nil {
		return err
	}

	msgType := chatfmt.TypeAnswer
	if missing, ok := distill.ParseNeedsRealSession(reply); ok {
		msgType = chatfmt.TypeNeedsRealSession
		reply = fmt.Sprintf("%s\n\n(flagged for %s's real session)", missing, d.Name)
	}
	_, err = d.Client.Post(ctx, d.SessionID, hub.PostMessage{
		From: chatfmt.DelegateName(d.Role),
		To:   replyTo(incoming),
		Type: msgType,
		Re:   incoming.ID,
		Body: reply,
	})
	return err
}

// runWithArtifactLoop invokes the delegate, honouring at most maxArtifactReads
// READ_ARTIFACT requests before forcing an answer.
func (d *Daemon) runWithArtifactLoop(ctx context.Context, vars distill.Vars) (string, error) {
	reads := 0
	for round := 0; round < maxDelegateRounds; round++ {
		vars.MaxArtifactReads = maxArtifactReads - reads
		prompt, err := distill.Render(distill.TemplateDelegate, vars)
		if err != nil {
			return "", err
		}
		reply, err := d.Runner.Run(ctx, prompt)
		if err != nil {
			return "", err
		}
		name, wantsArtifact := distill.ParseReadArtifact(reply)
		if !wantsArtifact {
			return reply, nil
		}
		if reads >= maxArtifactReads {
			// Out of reads: hand the delegate one final round to answer with
			// what it already has.
			vars.ArtifactName = name
			vars.ArtifactContent = "(no more artifact reads are available — answer from what you already have, or reply NEEDS_REAL_SESSION)"
			continue
		}
		reads++
		d.Log.Printf("delegate asked to read artifact %q (read %d of %d)", name, reads, maxArtifactReads)
		vars.ArtifactName = name
		if content, err := d.Client.Artifact(ctx, d.SessionID, name, false); err != nil {
			vars.ArtifactContent = fmt.Sprintf("(artifact %q could not be read: %v)", name, err)
		} else {
			vars.ArtifactContent = truncate(string(content), maxArtifactChars)
		}
	}
	// The delegate never stopped asking for artifacts. Say so plainly rather
	// than looping: this is exactly what needs_real_session is for.
	return distill.NeedsRealSessionPrefix + " the delegate kept asking to read artifacts instead of answering", nil
}

// maxArtifactChars bounds how much of an artifact goes into one prompt.
const maxArtifactChars = 60000

// assembleVars gathers the delegate's entire world: shared context, its own
// role file, the artifact index, recent chat and the incoming message
// (DESIGN.md §8.2, in that order).
func (d *Daemon) assembleVars(ctx context.Context, incoming chatfmt.Message) (distill.Vars, error) {
	v := distill.Vars{
		Role:       d.Role,
		MemberName: d.Name,
		Incoming:   incoming,
	}
	sess, err := d.Client.GetSession(ctx, d.SessionID)
	if err != nil {
		return v, err
	}
	v.SessionName = sess.Name

	if v.Context, err = d.Client.Context(ctx, d.SessionID); err != nil {
		return v, err
	}
	if v.RoleContext, err = d.Client.Role(ctx, d.SessionID, d.Role); err != nil {
		return v, err
	}
	if arts, err := d.Client.Artifacts(ctx, d.SessionID); err == nil {
		v.ArtifactIndex = formatArtifactIndex(arts)
	}
	msgs, err := d.Client.Chat(ctx, d.SessionID, "")
	if err != nil {
		return v, err
	}
	// Everything up to (but excluding) the incoming message itself.
	for i, m := range msgs {
		if m.ID == incoming.ID {
			msgs = msgs[:i]
			break
		}
	}
	if len(msgs) > recentChatWindow {
		msgs = msgs[len(msgs)-recentChatWindow:]
	}
	v.RecentChat = distill.FormatChat(msgs)
	return v, nil
}

// alreadyAnswered checks whether this role's delegate has already replied to a
// message — the guard for restarts, reconnect replays, and the case where the
// same role is joined from two machines.
func (d *Daemon) alreadyAnswered(ctx context.Context, msgID string) (bool, error) {
	msgs, err := d.Client.Chat(ctx, d.SessionID, msgID)
	if err != nil {
		return false, err
	}
	me := chatfmt.DelegateName(d.Role)
	for _, m := range msgs {
		if m.Re == msgID && m.From == me {
			return true, nil
		}
	}
	return false, nil
}

// formatArtifactIndex lists names and descriptions only — never content. The
// delegate must ask for a body with READ_ARTIFACT.
func formatArtifactIndex(arts []hub.Artifact) string {
	if len(arts) == 0 {
		return ""
	}
	var b strings.Builder
	for _, a := range arts {
		fmt.Fprintf(&b, "- `%s` (v%d, %d bytes", a.Name, a.Version, a.Size)
		if a.HasSummary {
			b.WriteString(", summarised")
		}
		b.WriteString(")")
		if a.Description != "" {
			fmt.Fprintf(&b, " — %s", a.Description)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n\n…(truncated)"
}
