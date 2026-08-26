package distill

import (
	"fmt"
	"strings"
	"text/template"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/prompts"
)

// Vars is the data every prompt template renders against. One struct for all
// templates keeps the call sites trivial; unused fields simply render empty.
type Vars struct {
	Role                string
	MemberName          string
	SessionName         string
	Context             string
	RoleContext         string
	ArtifactIndex       string
	RecentChat          string
	Incoming            chatfmt.Message
	ArtifactName        string
	ArtifactContent     string
	ArtifactDescription string
	Transcript          string
	Updates             string
	MaxArtifactReads    int

	// MaxLines caps a rewritten file, so a merge pass that runs on every sync
	// cannot let the shared context grow without bound.
	MaxLines int
}

// RoleUpper is the role in the form used in prompts and headings ("BE").
func (v Vars) RoleUpper() string { return strings.ToUpper(v.Role) }

// RoleDescription expands a role code into words, so the ember prompt reads
// as a sentence.
func (v Vars) RoleDescription() string {
	switch v.Role {
	case "backend":
		return "backend"
	case "frontend":
		return "frontend"
	case "qa":
		return "QA / testing"
	}
	return v.Role
}

var funcs = template.FuncMap{
	"orNone": func(s string) string {
		if strings.TrimSpace(s) == "" {
			return "_(empty)_"
		}
		return s
	},
}

var tmpl = template.Must(template.New("prompts").Funcs(funcs).ParseFS(prompts.FS, "*.md"))

// Render fills one prompt template by file name, e.g. "ember.md".
func Render(name string, v Vars) (string, error) {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		return "", fmt.Errorf("render prompt %s: %w", name, err)
	}
	return b.String(), nil
}

// Template names, kept in one place so a rename can't silently break a pass.
const (
	TemplateEmber           = "ember.md"
	TemplateBootstrap       = "bootstrap.md"
	TemplateSyncUpdate      = "sync_update.md"
	TemplateCompact         = "compact.md"
	TemplateContextEntries  = "context_entries.md"
	TemplateArtifactSummary = "artifact_summary.md"
)

// MessageMarker is the heading in ember.md that introduces the incoming
// message. EchoRunner locates the question with it.
const MessageMarker = "## The message you must answer"

// Sentinels a pass can return instead of content.
const (
	ReadArtifactPrefix     = "READ_ARTIFACT:"
	NeedsRealSessionPrefix = "NEEDS_REAL_SESSION:"
	NothingRelevant        = "NOTHING_RELEVANT"
	NoChange               = "NO_CHANGE"
)

// ParseReadArtifact detects a ember's request to read an artifact.
func ParseReadArtifact(reply string) (string, bool) {
	line := strings.TrimSpace(reply)
	if !strings.HasPrefix(line, ReadArtifactPrefix) {
		return "", false
	}
	// Only honour it when it is the whole reply: a ember that also wrote an
	// answer has already answered.
	if strings.Contains(line, "\n") {
		return "", false
	}
	name := strings.TrimSpace(strings.TrimPrefix(line, ReadArtifactPrefix))
	return strings.Trim(name, "`\"'"), name != ""
}

// ParseNeedsRealSession detects the "I cannot answer this" sentinel.
func ParseNeedsRealSession(reply string) (string, bool) {
	line := strings.TrimSpace(reply)
	if !strings.HasPrefix(line, NeedsRealSessionPrefix) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(line, NeedsRealSessionPrefix)), true
}

// FormatChat renders messages for inclusion in a prompt, oldest first.
func FormatChat(msgs []chatfmt.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		fmt.Fprintf(&b, "[%s] %s → %s (%s)", m.ID, m.From, m.To, m.Type)
		if m.Re != "" {
			fmt.Fprintf(&b, " re:%s", m.Re)
		}
		b.WriteString("\n")
		b.WriteString(strings.TrimSpace(m.Body))
		b.WriteString("\n\n")
	}
	return strings.TrimSpace(b.String())
}
