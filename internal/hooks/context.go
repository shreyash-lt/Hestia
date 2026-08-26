package hooks

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/ctxfmt"
	"github.com/shreyash-lt/Hestia/internal/distill"
)

const (
	// maxEntriesPerSync bounds one sync's total contribution. A pass wanting
	// more than this is describing its work rather than stating facts.
	maxEntriesPerSync = 8
	// maxTeamEntriesPerSync is the tighter cap on the SHARED memory, which
	// every role reads on every question they ask.
	maxTeamEntriesPerSync = 4
)

// recordFacts distils this sync into entries and files them: team-wide facts
// into the shared memory, the rest into this role's own context.
//
// One model pass produces both, which is why the sync is two calls rather than
// three. Everything is appended, never rewritten — that is what allows several
// Claude Code sessions to work as the SAME role at once without overwriting
// one another, and what makes running this on every sync safe.
//
// A failure here is deliberately not fatal: the notice has already been posted.
func (s *Syncer) recordFacts(ctx context.Context, updates string) (team, role int, err error) {
	if strings.TrimSpace(updates) == "" {
		return 0, 0, nil
	}
	sessionName := s.Session
	if view, err := s.Client.GetSession(ctx, s.Session); err == nil && view.Name != "" {
		sessionName = view.Name
	}
	knownTeam, err := s.Client.ContextEntries(ctx, s.Session, false)
	if err != nil {
		return 0, 0, err
	}
	knownRole, err := s.Client.RoleEntries(ctx, s.Session, s.Role, false)
	if err != nil {
		return 0, 0, err
	}

	prompt, err := distill.Render(distill.TemplateContextEntries, distill.Vars{
		Role:        s.Role,
		MemberName:  s.Config.DisplayName(),
		SessionName: sessionName,
		Context:     ctxfmt.Render(knownTeam),
		RoleContext: ctxfmt.Render(knownRole),
		Updates:     updates,
	})
	if err != nil {
		return 0, 0, err
	}
	out, err := s.Runner.Run(ctx, prompt)
	if err != nil {
		return 0, 0, err
	}

	teamEntries, roleEntries := splitByScope(parseEntries(out, s.Role, s.ClaudeSession))
	if len(teamEntries) > 0 {
		added, err := s.Client.AppendContextEntries(ctx, s.Session, teamEntries)
		if err != nil {
			return team, role, err
		}
		team = len(added)
	}
	if len(roleEntries) > 0 {
		added, err := s.Client.AppendRoleEntries(ctx, s.Session, s.Role, roleEntries)
		if err != nil {
			return team, role, err
		}
		role = len(added)
	}
	return team, role, nil
}

// splitByScope routes entries to the shared memory or the role's own context.
// Anything unlabelled is treated as role-scoped: the shared memory is read by
// everyone on every question, so it is the one that must stay small, and an
// unlabelled guess should not land there.
func splitByScope(entries []ctxfmt.Entry) (team, role []ctxfmt.Entry) {
	for _, e := range entries {
		if e.Scope == ctxfmt.ScopeTeam && len(team) < maxTeamEntriesPerSync {
			team = append(team, e)
			continue
		}
		role = append(role, e)
	}
	return team, role
}

// parseEntries reads the JSON-lines a context pass emits, keeping the valid
// ones and ignoring the rest.
//
// Models wrap output in prose or a code fence often enough that being strict
// here would throw away good entries; being lenient costs nothing, because a
// malformed line simply does not become a fact.
func parseEntries(out, role, author string) []ctxfmt.Entry {
	out = strings.TrimSpace(out)
	if out == "" || strings.Contains(out, distill.NothingRelevant) {
		return nil
	}
	var entries []ctxfmt.Entry
	seenStatus := false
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
		// One status per role per sync: the newest wins anyway, so extras are
		// noise in the log.
		if e.Kind == ctxfmt.KindStatus {
			if seenStatus {
				continue
			}
			seenStatus = true
		}
		e.Role = role     // never let a pass attribute a fact to someone else
		e.Author = author // which session contributed it; several share a role
		e.ID = ""         // the hub assigns ids
		entries = append(entries, e)
		if len(entries) == maxEntriesPerSync {
			break
		}
	}
	return entries
}

// looksTeamRelevant reports whether an update plausibly contains something the
// WHOLE team needs. It is no longer used to gate the pass — role facts are
// worth recording either way — but it still tunes how the prompt is framed.
func looksTeamRelevant(updates string) bool {
	if strings.TrimSpace(updates) == "" {
		return false
	}
	lower := strings.ToLower(updates)
	// Deliberately loose. The two failure modes are not equal: a false
	// positive costs one cheap call that answers NOTHING_RELEVANT, while a
	// false negative silently loses a contract the team needed. So the list
	// covers anything interface-shaped — but not bare verbs like "added" or
	// "renamed", which appear in almost every update and would filter nothing.
	for _, signal := range []string{
		"contract", "endpoint", "api", "payload", "schema", "response", "request",
		"breaking", "decided", "decision", "agreed", "deprecat", "interface",
		"event", "field", "parameter", "status code", "signature", "version",
		"/", "()", "->",
	} {
		if strings.Contains(lower, signal) {
			return true
		}
	}
	return false
}
