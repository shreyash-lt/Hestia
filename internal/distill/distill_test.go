package distill

import (
	"context"
	"strings"
	"testing"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/prompts"
)

// Every template must render with empty vars: a missing field or a renamed
// helper should fail here, not mid-conversation on someone's machine.
func TestAllTemplatesRender(t *testing.T) {
	entries, err := prompts.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		count++
		if _, err := Render(e.Name(), Vars{}); err != nil {
			t.Errorf("%s: %v", e.Name(), err)
		}
	}
	if count < 6 {
		t.Errorf("found %d prompt templates, expected at least 6", count)
	}
}

func TestEmberPromptCarriesTheWholeWorld(t *testing.T) {
	out, err := Render(TemplateEmber, Vars{
		Role:          "backend",
		MemberName:    "shreyash",
		SessionName:   "checkout",
		Context:       "SHARED-CONTEXT-MARKER",
		RoleContext:   "ROLE-CONTEXT-MARKER",
		ArtifactIndex: "- `openapi.yaml`",
		RecentChat:    "RECENT-CHAT-MARKER",
		Incoming:      chatfmt.Message{ID: "msg-000009", From: "frontend", Type: chatfmt.TypeQuestion, Body: "INCOMING-MARKER"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"BACKEND ember", "backend", "shreyash", "checkout",
		"SHARED-CONTEXT-MARKER", "ROLE-CONTEXT-MARKER", "openapi.yaml", "RECENT-CHAT-MARKER",
		"INCOMING-MARKER", MessageMarker,
		"NEEDS_REAL_SESSION", "READ_ARTIFACT", "NOT the real Claude Code session",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("ember prompt is missing %q", want)
		}
	}
	// The ember must be told never to guess — this is design principle 4.
	if !strings.Contains(out, "Never guess about code you cannot see") {
		t.Error("ember prompt lost its anti-confabulation rule")
	}
}

func TestEchoRunnerQuotesTheQuestion(t *testing.T) {
	prompt, err := Render(TemplateEmber, Vars{
		Role:     "backend",
		Incoming: chatfmt.Message{ID: "msg-000001", From: "frontend", Type: chatfmt.TypeQuestion, Body: "what is the /users contract?"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := EchoRunner{Role: "backend"}.Run(context.Background(), prompt)
	if err != nil {
		t.Fatal(err)
	}
	if got != "[echo from backend] re: what is the /users contract?" {
		t.Errorf("echo answer = %q", got)
	}
}

func TestParseSentinels(t *testing.T) {
	for _, tc := range []struct {
		reply string
		name  string
		ok    bool
	}{
		{"READ_ARTIFACT: openapi.yaml", "openapi.yaml", true},
		{"  READ_ARTIFACT: `openapi.yaml`  ", "openapi.yaml", true},
		{"READ_ARTIFACT: openapi.yaml\nand also here is my answer", "", false},
		{"The answer is 42", "", false},
	} {
		name, ok := ParseReadArtifact(tc.reply)
		if ok != tc.ok || name != tc.name {
			t.Errorf("ParseReadArtifact(%q) = %q, %v; want %q, %v", tc.reply, name, ok, tc.name, tc.ok)
		}
	}

	if msg, ok := ParseNeedsRealSession("NEEDS_REAL_SESSION: I cannot see line 40 of the handler"); !ok || msg != "I cannot see line 40 of the handler" {
		t.Errorf("ParseNeedsRealSession = %q, %v", msg, ok)
	}
	if _, ok := ParseNeedsRealSession("the endpoint returns a cursor"); ok {
		t.Error("a normal answer was mistaken for the needs_real_session sentinel")
	}
}

func TestSummarizeArtifactOnlyWhenWarranted(t *testing.T) {
	big := []byte(strings.Repeat("openapi: 3.1.0\n", 3000)) // well over the threshold
	small := []byte("openapi: 3.1.0\n")
	binary := append([]byte{0x00, 0x01, 0x02}, big...)

	fake := &recordingRunner{reply: "## Summary\nOne endpoint."}

	for _, tc := range []struct {
		name    string
		runner  Runner
		content []byte
		want    bool // a summary is expected
	}{
		{"large text file", fake, big, true},
		{"small file", fake, small, false},
		{"binary file", fake, binary, false},
		{"echo mode never spends tokens", EchoRunner{Role: "backend"}, big, false},
		{"no runner at all", nil, big, false},
	} {
		got, err := SummarizeArtifact(context.Background(), tc.runner, "openapi.yaml", "the contract", tc.content)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if (got != "") != tc.want {
			t.Errorf("%s: summary=%q, wanted one: %v", tc.name, got, tc.want)
		}
	}
	if fake.calls != 1 {
		t.Errorf("the model was called %d times; only the large text file should reach it", fake.calls)
	}
	if !strings.Contains(fake.lastPrompt, "openapi.yaml") || !strings.Contains(fake.lastPrompt, "the contract") {
		t.Error("the summary prompt is missing the artifact name or description")
	}
}

type recordingRunner struct {
	reply      string
	calls      int
	lastPrompt string
}

func (r *recordingRunner) Mode() string { return "claude" }

func (r *recordingRunner) Run(_ context.Context, prompt string) (string, error) {
	r.calls++
	r.lastPrompt = prompt
	return r.reply, nil
}
