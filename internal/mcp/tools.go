package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/distill"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

const (
	defaultAskTimeout = 120 * time.Second

	// askPollInterval paces the reply poll: GET /chat returns immediately,
	// so ask_team polls on an interval rather than hanging a request.
	askPollInterval = time.Second

	// maxReturnChars caps read_artifact output — the contamination firewall
	// applies to artifacts too (DESIGN.md §2.1).
	maxReturnChars = 8000

	// maxShareBytes mirrors the hub's upload cap, so an oversized file fails
	// here with a clear message instead of a 413 from the hub.
	maxShareBytes = 32 << 20
)

// tool is one MCP tool: its wire description plus its implementation. run
// returns the result text and whether it represents a failure.
type tool struct {
	name        string
	description string
	schema      json.RawMessage
	run         func(ctx context.Context, args json.RawMessage) (text string, isError bool)
}

// registry lists the five tools in the order tools/list returns them.
var registry = []tool{
	{
		name:        "ask_team",
		description: "Ask a teammate's delegate (be/fe/qa) a question and wait for its answer. Synchronous: returns the reply, or a queued notice if the delegate is offline or slow. Make the question self-contained — the delegate cannot see your session.",
		schema: json.RawMessage(`{"type":"object","properties":{` +
			`"role":{"type":"string","enum":["be","fe","qa"],"description":"Teammate role to ask"},` +
			`"question":{"type":"string","description":"The question, with enough context to answer it"},` +
			`"timeout_s":{"type":"number","description":"Seconds to wait for an answer (default 120)"}},` +
			`"required":["role","question"]}`),
		run: runAskTeam,
	},
	{
		name:        "notify_team",
		description: "Post a short notice to the team chat: a contract change, a heads-up, a status line. Fire-and-forget.",
		schema: json.RawMessage(`{"type":"object","properties":{` +
			`"summary":{"type":"string","description":"One or two sentences, teammate-facing"},` +
			`"to":{"type":"string","enum":["all","be","fe","qa"],"description":"Audience (default all)"}},` +
			`"required":["summary"]}`),
		run: runNotifyTeam,
	},
	{
		name:        "get_digest",
		description: "Fetch a compact markdown digest of team activity since your last read, and mark it read. Pending questions for your real session come first.",
		schema: json.RawMessage(`{"type":"object","properties":{` +
			`"max_lines":{"type":"number","description":"Cap on digest lines (default 40)"}}}`),
		run: runGetDigest,
	},
	{
		name:        "share_artifact",
		description: "Upload a local file (schema, contract, spec) to the team's shared artifacts and announce it in chat.",
		schema: json.RawMessage(`{"type":"object","properties":{` +
			`"path":{"type":"string","description":"Path to the file to share"},` +
			`"description":{"type":"string","description":"What this artifact is, for the team index"}},` +
			`"required":["path","description"]}`),
		run: runShareArtifact,
	},
	{
		name:        "read_artifact",
		description: "Read a shared artifact by name. Returns its distilled summary when one exists; pass full=true for the raw content (capped at 8000 characters).",
		schema: json.RawMessage(`{"type":"object","properties":{` +
			`"name":{"type":"string","description":"Artifact name from the index"},` +
			`"full":{"type":"boolean","description":"Return the full content instead of the summary"}},` +
			`"required":["name"]}`),
		run: runReadArtifact,
	},
}

func toolByName(name string) (tool, bool) {
	for _, t := range registry {
		if t.name == name {
			return t, true
		}
	}
	return tool{}, false
}

func toolList() []map[string]any {
	list := make([]map[string]any, 0, len(registry))
	for _, t := range registry {
		list = append(list, map[string]any{
			"name":        t.name,
			"description": t.description,
			"inputSchema": t.schema,
		})
	}
	return list
}

// ----------------------------------------------------------------- helpers --

// env is everything a tool call needs. It is rebuilt on every call, so a
// config change (new tunnel URL, a fresh `hestia join`) takes effect without
// restarting Claude Code.
type env struct {
	cfg     *config.Config
	client  *hubclient.Client
	session string
}

// newEnv loads config and builds the hub client. A non-empty message means
// the tool should return it as-is: friendly setup guidance, not an error —
// an unconfigured hestia is an expected state, since Claude Code launches
// this server in every session.
func newEnv() (*env, string) {
	cfg, err := config.Load()
	if err != nil {
		return nil, "hestia config is unreadable: " + err.Error()
	}
	client, err := hubclient.New(cfg)
	if err != nil {
		return nil, "hestia is not connected to a hub yet. Run:\n" +
			"  hestia config set hub_url <url>\n  hestia config set auth_token <token>\n" +
			"then join a session: hestia join <session-id> --role be|fe|qa"
	}
	if cfg.ActiveSession == "" {
		return nil, "hestia has no active team session. Run: hestia join <session-id> --role be|fe|qa (ask the hub operator for the session id)."
	}
	return &env{cfg: cfg, client: client, session: cfg.ActiveSession}, ""
}

// decodeArgs unmarshals tool arguments; absent arguments leave the defaults.
func decodeArgs(raw json.RawMessage, into any) string {
	if len(raw) == 0 {
		return ""
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return "invalid arguments: " + err.Error()
	}
	return ""
}

// member is the cursor/attribution name for this member; it must match what
// the CLI and hooks use, or digests would track a second cursor.
func member(cfg *config.Config) string {
	if cfg.Name != "" {
		return cfg.Name
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "member"
}

// fromName is the chat From field for messages this member posts: the role,
// so the target daemon recognizes a real session asking (delegates never
// answer other delegates).
func fromName(cfg *config.Config) string {
	if cfg.DefaultRole != "" {
		return cfg.DefaultRole
	}
	return chatfmt.HumanName(member(cfg))
}

// hubErr turns a hub failure into guidance the outer session can act on.
func hubErr(action string, err error) string {
	switch {
	case hubclient.IsUnauthorized(err):
		return "the hub rejected the auth token; get the current one from the hub operator and run: hestia config set auth_token <token>"
	case hubclient.IsNotFound(err):
		return "the active session was not found on the hub; re-join with: hestia join <session-id> --role be|fe|qa"
	default:
		return fmt.Sprintf("could not %s: %v (if the hub's tunnel restarted its URL changed; run: hestia config set hub_url <url>)", action, err)
	}
}

// truncate cuts s to at most max bytes without splitting a rune.
func truncate(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// ------------------------------------------------------------------- tools --

func runAskTeam(ctx context.Context, raw json.RawMessage) (string, bool) {
	var args struct {
		Role     string  `json:"role"`
		Question string  `json:"question"`
		TimeoutS float64 `json:"timeout_s"`
	}
	if msg := decodeArgs(raw, &args); msg != "" {
		return msg, true
	}
	if !chatfmt.ValidRole(args.Role) {
		return fmt.Sprintf("invalid role %q: must be be, fe or qa", args.Role), true
	}
	if strings.TrimSpace(args.Question) == "" {
		return "question must not be empty", true
	}

	e, msg := newEnv()
	if e == nil {
		return msg, false
	}
	if args.Role == e.cfg.DefaultRole {
		return fmt.Sprintf("%s is your own role — its delegate answers from your context and will not reply to you. Ask a different role, or use notify_team to tell the team something.", args.Role), true
	}
	timeout := time.Duration(args.TimeoutS * float64(time.Second))
	if timeout <= 0 {
		timeout = defaultAskTimeout
	}

	sess, err := e.client.GetSession(ctx, e.session)
	if err != nil {
		return hubErr("check team presence", err), true
	}

	posted, err := e.client.Post(ctx, e.session, hub.PostMessage{
		From: fromName(e.cfg), To: args.Role, Type: chatfmt.TypeQuestion, Body: args.Question,
	})
	if err != nil {
		return hubErr("post the question", err), true
	}

	// An offline delegate cannot answer; return at once instead of burning
	// the timeout. The question stays queued for when its daemon connects.
	if !slices.Contains(sess.Online, args.Role) {
		return fmt.Sprintf("The %s delegate is offline right now. Your question is queued as %s and will be answered when %s's daemon connects — check later with get_digest.",
			args.Role, posted.ID, args.Role), false
	}

	answer, ok := awaitAnswer(ctx, e, posted.ID, timeout)
	if !ok {
		return fmt.Sprintf("No answer from the %s delegate within %ds. The question is posted as %s; it will be answered when %s's daemon picks it up (check with get_digest).",
			args.Role, int(timeout.Seconds()), posted.ID, args.Role), false
	}
	if answer.Type == chatfmt.TypeNeedsRealSession {
		return fmt.Sprintf("Not authoritative — the %s delegate could not answer from its shared context and has flagged the question for %s's real session:\n\n%s",
			args.Role, args.Role, answer.Body), false
	}
	return answer.Body, false
}

// awaitAnswer polls the chat until a reply to questionID appears or the
// timeout passes. Transient poll errors are retried until the deadline.
func awaitAnswer(ctx context.Context, e *env, questionID string, timeout time.Duration) (chatfmt.Message, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(askPollInterval)
	defer ticker.Stop()

	after := questionID
	for {
		msgs, err := e.client.Chat(ctx, e.session, after)
		if err == nil {
			for _, m := range msgs {
				if m.Re == questionID && (m.Type == chatfmt.TypeAnswer || m.Type == chatfmt.TypeNeedsRealSession) {
					return m, true
				}
			}
			if len(msgs) > 0 {
				after = msgs[len(msgs)-1].ID
			}
		}
		select {
		case <-ctx.Done():
			return chatfmt.Message{}, false
		case <-ticker.C:
		}
	}
}

func runNotifyTeam(ctx context.Context, raw json.RawMessage) (string, bool) {
	var args struct {
		Summary string `json:"summary"`
		To      string `json:"to"`
	}
	if msg := decodeArgs(raw, &args); msg != "" {
		return msg, true
	}
	if strings.TrimSpace(args.Summary) == "" {
		return "summary must not be empty", true
	}
	if args.To == "" {
		args.To = "all"
	}
	if !chatfmt.ValidTo(args.To) {
		return fmt.Sprintf("invalid to %q: must be all, be, fe or qa", args.To), true
	}

	e, msg := newEnv()
	if e == nil {
		return msg, false
	}
	posted, err := e.client.Post(ctx, e.session, hub.PostMessage{
		From: fromName(e.cfg), To: args.To, Type: chatfmt.TypeNotice, Body: args.Summary,
	})
	if err != nil {
		return hubErr("post the notice", err), true
	}
	return fmt.Sprintf("Notice posted to %s as %s.", args.To, posted.ID), false
}

func runGetDigest(ctx context.Context, raw json.RawMessage) (string, bool) {
	var args struct {
		MaxLines int `json:"max_lines"`
	}
	if msg := decodeArgs(raw, &args); msg != "" {
		return msg, true
	}

	e, msg := newEnv()
	if e == nil {
		return msg, false
	}
	d, err := e.client.Digest(ctx, e.session, member(e.cfg), e.cfg.DefaultRole, "", args.MaxLines, true)
	if err != nil {
		return hubErr("fetch the digest", err), true
	}
	if d.Count == 0 {
		return "No new team messages since your last digest.", false
	}
	return d.Markdown, false
}

func runShareArtifact(ctx context.Context, raw json.RawMessage) (string, bool) {
	var args struct {
		Path        string `json:"path"`
		Description string `json:"description"`
	}
	if msg := decodeArgs(raw, &args); msg != "" {
		return msg, true
	}
	if args.Path == "" {
		return "path must not be empty", true
	}
	if strings.TrimSpace(args.Description) == "" {
		return "description must not be empty — teammates find artifacts by it", true
	}

	info, err := os.Stat(args.Path)
	switch {
	case os.IsNotExist(err):
		return fmt.Sprintf("no file at %s", args.Path), true
	case err != nil:
		return fmt.Sprintf("cannot read %s: %v", args.Path, err), true
	case info.IsDir():
		return fmt.Sprintf("%s is a directory; share a single file", args.Path), true
	case info.Size() > maxShareBytes:
		return fmt.Sprintf("%s is %d bytes; the artifact limit is 32 MiB", args.Path, info.Size()), true
	}
	content, err := os.ReadFile(args.Path)
	if err != nil {
		return fmt.Sprintf("cannot read %s: %v", args.Path, err), true
	}

	e, msg := newEnv()
	if e == nil {
		return msg, false
	}
	name := filepath.Base(args.Path)

	// A large artifact gets a distilled summary uploaded alongside it, so that
	// delegates answering questions read a page instead of the whole file
	// (DESIGN.md §8.5). The summary is produced here, on the uploader's own
	// machine and subscription — the hub never calls a model.
	summary, err := distill.SummarizeArtifact(ctx,
		distill.NewRunner(e.cfg.DelegateMode, e.cfg.ClaudeBin, e.cfg.DelegateModel, e.cfg.DefaultRole),
		name, args.Description, content)
	if err != nil {
		summary = "" // a failed summary must not block sharing the artifact
	}

	art, err := e.client.PutArtifact(ctx, e.session, name, args.Description, member(e.cfg), content, summary)
	if err != nil {
		return hubErr("upload the artifact", err), true
	}
	posted, err := e.client.Post(ctx, e.session, hub.PostMessage{
		From: fromName(e.cfg), To: "all", Type: chatfmt.TypeArtifact,
		Body: fmt.Sprintf("shared artifact %q (v%d): %s", art.Name, art.Version, args.Description),
	})
	if err != nil {
		// The upload succeeded; report that honestly rather than failing the
		// call and inviting a retry that would bump the version.
		return fmt.Sprintf("Uploaded %s v%d, but announcing it in chat failed (%v). Teammates can still find it in the artifact index.", art.Name, art.Version, err), false
	}
	note := ""
	if summary != "" {
		note = " A summary was distilled for teammates' delegates."
	}
	return fmt.Sprintf("Shared %s v%d (%d bytes) — announced to the team as %s.%s", art.Name, art.Version, art.Size, posted.ID, note), false
}

func runReadArtifact(ctx context.Context, raw json.RawMessage) (string, bool) {
	var args struct {
		Name string `json:"name"`
		Full bool   `json:"full"`
	}
	if msg := decodeArgs(raw, &args); msg != "" {
		return msg, true
	}
	if args.Name == "" {
		return "name must not be empty", true
	}

	e, msg := newEnv()
	if e == nil {
		return msg, false
	}
	content, err := e.client.Artifact(ctx, e.session, args.Name, args.Full)
	if hubclient.IsNotFound(err) {
		return noSuchArtifact(ctx, e, args.Name), true
	}
	if err != nil {
		return hubErr("read the artifact", err), true
	}

	text, cut := truncate(string(content), maxReturnChars)
	if cut {
		text += fmt.Sprintf("\n\n[truncated: first %d of %d characters of %s]", len(text), len(content), args.Name)
	}
	return text, false
}

// noSuchArtifact names what is available, so the caller can retry without a
// second round-trip through the user.
func noSuchArtifact(ctx context.Context, e *env, name string) string {
	arts, err := e.client.Artifacts(ctx, e.session)
	if err != nil || len(arts) == 0 {
		return fmt.Sprintf("no artifact named %q in this session", name)
	}
	names := make([]string, len(arts))
	for i, a := range arts {
		names[i] = a.Name
	}
	return fmt.Sprintf("no artifact named %q; available: %s", name, strings.Join(names, ", "))
}
