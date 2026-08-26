package daemon

import (
	"context"
	"strings"
	"sync"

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

	current, err := d.Client.Context(ctx, d.SessionID)
	if err != nil {
		return
	}
	sess, err := d.Client.GetSession(ctx, d.SessionID)
	if err != nil {
		return
	}
	prompt, err := distill.Render(distill.TemplateCompact, distill.Vars{
		SessionName: sess.Name,
		Context:     current,
		RecentChat:  distill.FormatChat(fold),
	})
	if err != nil {
		return
	}
	merged, err := d.Runner.Run(ctx, prompt)
	if err != nil {
		d.Log.Printf("compaction pass failed: %v", err)
		return
	}
	if strings.TrimSpace(merged) == "" {
		return
	}
	if err := d.Client.PutContext(ctx, d.SessionID, merged); err != nil {
		d.Log.Printf("writing compacted context: %v", err)
		return
	}
	// Commit exactly what was distilled, not "whatever is old now": messages
	// posted while the pass was running are not in the new context.md and must
	// stay in chat.md for the next round.
	folded, err := d.Client.CommitCompaction(ctx, d.SessionID, d.Role, fold[len(fold)-1].ID)
	if err != nil {
		d.Log.Printf("committing compaction: %v", err)
		return
	}
	d.Log.Printf("compaction done: %d messages archived", folded)
}
