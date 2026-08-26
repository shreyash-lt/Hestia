package daemon

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"

	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/distill"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// stubbornRunner always asks to read an artifact. Without a hard round cap
// this would loop forever, spending real tokens on every iteration.
type stubbornRunner struct{ calls int }

func (r *stubbornRunner) Mode() string { return "claude" }

func (r *stubbornRunner) Run(_ context.Context, _ string) (string, error) {
	r.calls++
	return "READ_ARTIFACT: openapi.yaml", nil
}

func TestArtifactLoopIsBounded(t *testing.T) {
	runner := &stubbornRunner{}
	// A hub that refuses connections: every artifact read fails, which is
	// itself a case the loop has to survive without spinning.
	client, err := hubclient.New(&config.Config{HubURL: "http://127.0.0.1:1", AuthToken: "x"})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{Role: "backend", Runner: runner, Client: client, Log: log.New(io.Discard, "", 0)}

	reply, err := d.runWithArtifactLoop(context.Background(), distill.Vars{Role: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if runner.calls > maxEmberRounds {
		t.Errorf("the ember ran %d times, hard cap is %d", runner.calls, maxEmberRounds)
	}
	if runner.calls == 0 {
		t.Fatal("the ember never ran at all")
	}
	if _, ok := distill.ParseNeedsRealSession(reply); !ok {
		t.Errorf("a ember that never answers should end in needs_real_session, got %q", reply)
	}
}

// The normal path: one artifact read, then an answer.
func TestArtifactLoopAnswersAfterReading(t *testing.T) {
	replies := []string{"READ_ARTIFACT: limits.md", "The limit is 240 requests per minute."}
	i := 0
	runner := runnerFunc(func(prompt string) (string, error) {
		r := replies[i]
		i++
		return r, nil
	})
	client, err := hubclient.New(&config.Config{HubURL: "http://127.0.0.1:1", AuthToken: "x"})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{Role: "backend", Runner: runner, Client: client, Log: log.New(io.Discard, "", 0)}

	reply, err := d.runWithArtifactLoop(context.Background(), distill.Vars{Role: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "240 requests") {
		t.Errorf("reply = %q", reply)
	}
	if i != 2 {
		t.Errorf("the ember ran %d times, want exactly 2", i)
	}
}

type runnerFunc func(prompt string) (string, error)

func (f runnerFunc) Mode() string { return "claude" }

func (f runnerFunc) Run(_ context.Context, prompt string) (string, error) { return f(prompt) }

// If a ember turn fails AND the failure notice cannot be posted, nothing
// reached the chat — so the question is still unanswered and must be retried
// on the next reconnect, not silently dropped for the process's lifetime.
func TestUnansweredQuestionIsRetriableWhenTheHubIsDown(t *testing.T) {
	client, err := hubclient.New(&config.Config{HubURL: "http://127.0.0.1:1", AuthToken: "x"})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{
		Role:     "backend",
		Client:   client,
		Runner:   runnerFunc(func(string) (string, error) { return "an answer", nil }),
		Log:      log.New(io.Discard, "", 0),
		queue:    make(chan chatfmt.Message, 4),
		answered: map[string]bool{},
	}
	msg := chatfmt.Message{ID: chatfmt.FormatID(1), From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "contract?"}
	d.queue <- msg

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { d.serveQueue(ctx); close(done) }()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if len(d.queue) == 0 {
			time.Sleep(200 * time.Millisecond) // let serveQueue finish the item
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done

	if d.answered[msg.ID] {
		t.Error("the question is marked answered even though nothing was ever posted; it would never be retried")
	}
}
