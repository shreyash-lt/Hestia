package distill

import (
	"context"
	"strings"
	"unicode/utf8"
)

// ArtifactSummaryThreshold is the size past which an uploaded artifact gets a
// distilled summary (DESIGN.md §8.5). Below it, delegates can afford to read
// the whole file, and a summary would only add a lossy layer.
const ArtifactSummaryThreshold = 20 << 10 // 20 KiB

// artifactSummaryMaxChars bounds what is fed to the summary pass.
const artifactSummaryMaxChars = 200_000

// SummarizeArtifact produces the summary delegates read instead of a large
// artifact. It returns an empty string — with no error — whenever a summary is
// not warranted: a small file, a binary, or a member running in echo mode.
// Callers upload whatever it returns and simply skip an empty result.
func SummarizeArtifact(ctx context.Context, runner Runner, name, description string, content []byte) (string, error) {
	if runner == nil || runner.Mode() == "echo" {
		return "", nil
	}
	if len(content) <= ArtifactSummaryThreshold {
		return "", nil
	}
	if !utf8.Valid(content) || isBinary(content) {
		return "", nil
	}
	text := string(content)
	if len(text) > artifactSummaryMaxChars {
		text = text[:artifactSummaryMaxChars] + "\n\n…(truncated for summarisation)"
	}
	prompt, err := Render(TemplateArtifactSummary, Vars{
		ArtifactName:        name,
		ArtifactDescription: description,
		ArtifactContent:     text,
	})
	if err != nil {
		return "", err
	}
	summary, err := runner.Run(ctx, prompt)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(summary), nil
}

// isBinary reports whether content looks like a binary blob. A NUL byte in the
// first few KiB is the cheap, reliable signal.
func isBinary(content []byte) bool {
	head := content
	if len(head) > 8<<10 {
		head = head[:8<<10]
	}
	for _, b := range head {
		if b == 0 {
			return true
		}
	}
	return false
}
