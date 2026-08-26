package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"github.com/shreyash-lt/Hestia/internal/ctxfmt"
	"github.com/shreyash-lt/Hestia/internal/distill"
)

// compacting serialises compaction attempts within this process; the hub's
// claim endpoint serialises them across members.
var compacting sync.Mutex

// tryCompaction folds the oldest chat messages into context.md when the hub
// says the transcript has grown past its threshold (DESIGN.md §8.4).
//
// Exactly one member does the work: the hub hands the job to the first daemon
// that claims it, and only the hub ever truncates chat.md — computed under its
// own lock, so messages posted while we were distilling are never lost.
func (d *Daemon) tryCompaction(ctx context.Context) {
	if !compacting.TryLock() {
		return
	}
	defer compacting.Unlock()

	if d.Runner.Mode() == "echo" {
		return // echo mode has nothing useful to distil
	}
	claimed, fold, err := d.Client.ClaimCompaction(ctx, d.SessionID, d.Role)
	if err != nil || !claimed || len(fold) == 0 {
		return
	}
	d.Log.Printf("compacting %d messages into context.md", len(fold))

	known, err := d.Client.ContextEntries(ctx, d.SessionID, false)
	if err != nil {
		return
	}
	sess, err := d.Client.GetSession(ctx, d.SessionID)
	if err != nil {
		return
	}
	// Fold what is durable in the old messages into the shared memory as
	// entries, so archiving them loses nothing a ember needed.
	prompt, err := distill.Render(distill.TemplateContextEntries, distill.Vars{
		Role:        d.Role,
		MemberName:  d.Name,
		SessionName: sess.Name,
		Context:     ctxfmt.Render(known),
		Updates:     distill.FormatChat(fold),
	})
	if err != nil {
		return
	}
	out, err := d.Runner.Run(ctx, prompt)
	if err != nil {
		d.Log.Printf("compaction pass failed: %v", err)
		return
	}
	if entries := parseContextEntries(out, d.Role); len(entries) > 0 {
		if _, err := d.Client.AppendContextEntries(ctx, d.SessionID, entries); err != nil {
			d.Log.Printf("recording compacted context: %v", err)
			return
		}
	}

	folded, err := d.Client.CommitCompaction(ctx, d.SessionID, d.Role, fold[len(fold)-1].ID)
	if err != nil {
		d.Log.Printf("committing compaction: %v", err)
		return
	}
	d.Log.Printf("compaction done: %d messages archived", folded)
}

// parseContextEntries reads the JSON-lines a context pass emits. It mirrors the
// hook-side parser: keep what is valid, ignore prose and fences around it.
func parseContextEntries(out, role string) []ctxfmt.Entry {
	out = strings.TrimSpace(out)
	if out == "" || strings.Contains(out, distill.NothingRelevant) {
		return nil
	}
	var entries []ctxfmt.Entry
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "`"))
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var e ctxfmt.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if !ctxfmt.ValidKind(e.Kind) || strings.TrimSpace(e.Subject) == "" {
			continue
		}
		e.Role, e.ID = role, ""
		entries = append(entries, e)
		if len(entries) == 8 {
			break
		}
	}
	return entries
}
