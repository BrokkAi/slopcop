package review

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// pinnedRevision and pinnedPrompt are the review revision and the hash of the
// prompt it was set for. Change them together.
const (
	pinnedRevision = 3
	pinnedPrompt   = "8e554a3e45611e2defac3c36ae118b613bfac0d89c31276b255ddcd789e0a8d5"
)

// TestReviewRevisionPinsThePrompt renders every part of the review prompt, so
// a change to it cannot leave saved reviews to be reused.
func TestReviewRevisionPinsThePrompt(t *testing.T) {
	start, end := 3, 5
	// A finding without a path renders in the earlier rounds without git.
	earlier := Finding{ID: "rv-0123456789ab", Reviewer: "1-terra", Priority: "P1", Title: "title", Message: "message"}
	cited := Finding{ID: "rv-ba9876543210", Priority: "P2", Path: "a.go", StartLine: &start, EndLine: &end, Title: "title", Message: "message"}
	capture := Capture{BaseTree: "base", Tree: "tree", Numstat: "1\t1\ta.go\n-\t-\tb.bin", ChangedLines: 2}
	overridden, _ := overriddenSection([]FindingOverride{{ID: cited.ID, Finding: cited, Reason: "reason"}}, capture)
	history := earlierRounds("", []Round{{Number: 1, Capture: capture, Findings: []Finding{earlier}, Override: "reason"}}, capture) + overridden
	merged := capture
	merged.MergedIn, merged.Unattributed, merged.DiffTree = []string{"first", "second"}, "why", "diff"

	var b strings.Builder
	for _, adapter := range []string{"codex", "claude", antigravityAdapter, kimiAdapter, grokAdapter, ollamaAdapter, string(OpenRouter)} {
		b.WriteString(reviewPrompt("/repo", capture, intent{Source: intentNone}, "", "/patches", adapter))
		b.WriteString(reviewPrompt("/repo", capture, intent{Source: intentFallback, Text: "intent"}, history, "/patches", adapter))
		b.WriteString(reviewPrompt("/repo", merged, intent{Source: "user messages", Text: "intent"}, history, "/patches", adapter))
	}
	b.WriteString(retryNote("error"))
	b.WriteString(secondPassPrompt)
	sum := sha256.Sum256([]byte(b.String()))
	got := hex.EncodeToString(sum[:])
	if reviewRevision != pinnedRevision || got != pinnedPrompt {
		t.Fatalf("revision %d renders prompt %s, pinned as revision %d and %s.\n"+
			"A change to the prompt must raise reviewRevision, so saved reviews run again; then pin both here.",
			reviewRevision, got, pinnedRevision, pinnedPrompt)
	}
}
