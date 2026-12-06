package review

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// largeChange is a change of secondPassLines lines, the smallest that gets a
// second pass.
func largeChange() string { return strings.Repeat("line\n", secondPassLines) }

func TestSecondPassIsForTheFirstRoundOfALargeChange(t *testing.T) {
	large, small := Capture{ChangedLines: secondPassLines}, Capture{ChangedLines: secondPassLines - 1}
	for _, tc := range []struct {
		name    string
		round   int
		capture Capture
		adapter string
		want    bool
	}{
		{"Codex, first round", 1, large, codexAdapter, true},
		{"Claude Code, first round", 1, large, "claude", true},
		{"a later round", 2, large, codexAdapter, false},
		{"a small change", 1, small, codexAdapter, false},
		{"an adapter it was not tried on", 1, large, dshAdapter, false},
		{"a chat reviewer", 1, large, string(OpenRouter), false},
	} {
		if got := secondPass(tc.round, tc.capture, tc.adapter) != ""; got != tc.want {
			t.Errorf("%s: second pass %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestJoinPasses(t *testing.T) {
	first := "- [P1] one `a.go:1`\nBody."
	second := "Looking again, there is one more.\n\n- [P2] two `a.go:9`\nOther body.\n"
	added := addedFindings(second)
	if added != "- [P2] two `a.go:9`\nOther body." {
		t.Fatalf("added %q", added)
	}
	for _, tc := range []struct{ name, first, added, want string }{
		{"both report", first, added, first + "\n\n" + added},
		{"only the second reports", CleanReply, added, added},
		{"the second adds nothing", first, "", first},
		{"neither reports", CleanReply, "", CleanReply},
	} {
		if got := joinPasses(tc.first, tc.added); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// A reply that reports nothing in its own words adds nothing, and is
	// not a malformed finding.
	for _, reply := range []string{CleanReply, "No further findings.", "I found nothing more to report.", ""} {
		if got := addedFindings(reply); got != "" {
			t.Errorf("addedFindings(%q) = %q", reply, got)
		}
	}
	// Joined, the two passes parse as the findings of one reply, and the
	// second pass's preface is no part of the first pass's last finding.
	findings := ParseFindings("1-terra", joinPasses(first, added), nil)
	if len(findings) != 2 || findings[0].Message != "Body." || findings[1].Title != "two" || findings[1].Message != "Other body." {
		t.Fatalf("%+v", findings)
	}
	if !hasVerdict(CleanReply) || !hasVerdict(first) || hasVerdict("The change looks wrong to me.") || hasVerdict("") {
		t.Fatal("hasVerdict")
	}
}

// TestUsageThenKeepsTheSessionCost checks that a second prompt in one session
// adds its tokens and replaces the cost, which the adapter reports for the
// session so far.
func TestUsageThenKeepsTheSessionCost(t *testing.T) {
	first := &Usage{Prompts: 1, InputTokens: 100, CachedReadTokens: 10, OutputTokens: 20, ReportedUSD: dollars(0.25)}
	second := &Usage{Prompts: 1, InputTokens: 5, CachedReadTokens: 110, OutputTokens: 7, ReportedUSD: dollars(0.3)}
	got := first.then(second)
	if got.Prompts != 2 || got.InputTokens != 105 || got.CachedReadTokens != 120 || got.OutputTokens != 27 || got.ReportedUSD == nil || *got.ReportedUSD != 0.3 || got.Partial {
		t.Fatalf("%+v", got)
	}
	// A second turn that ended without a report is counted as unreported.
	got = first.then(&Usage{Prompts: 1, Unreported: 1})
	if got.Prompts != 2 || got.Unreported != 1 || got.InputTokens != 100 || got.ReportedUSD == nil || *got.ReportedUSD != 0.25 {
		t.Fatalf("%+v", got)
	}
	if got = (*Usage)(nil).then(second); got != second {
		t.Fatalf("%+v", got)
	}
}

// secondPassReview reviews a change of the given content with one fake Codex
// reviewer in mode, and returns the verdict and the fake's trace.
func secondPassReview(t *testing.T, mode, content string, timeout time.Duration) (Verdict, string) {
	t.Helper()
	root, c, store := reviewRepoWith(t, content)
	trace := filepath.Join(t.TempDir(), "trace")
	adapter := append(fakeAdapter(mode, "gpt-6.1-terra", trace), "--fake-usage=100,0,0,10,0,110")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Timeout: timeout, Adapters: map[string][]string{"codex": adapter}}}
	v := Run(context.Background(), store, c, o)
	data, _ := os.ReadFile(trace)
	return v, string(data)
}

// TestSecondPassAddsItsFindings checks that the first review of a large
// change prompts each reviewer twice in one session and that the findings of
// both replies are the reviewer's findings.
func TestSecondPassAddsItsFindings(t *testing.T) {
	v, trace := secondPassReview(t, "second-adds", largeChange(), 0)
	if v.Status != StatusFindings || len(v.Reviewers) != 1 {
		t.Fatalf("%+v", v)
	}
	r := v.Reviewers[0]
	if strings.Count(trace, "prompt\n") != 2 || strings.Count(trace, "second-pass\n") != 1 || strings.Count(trace, "new-session") > 1 {
		t.Fatalf("trace: %s", trace)
	}
	if r.Usage == nil || r.Usage.Prompts != 2 || r.Usage.InputTokens != 200 || r.Usage.OutputTokens != 20 {
		t.Fatalf("usage %+v", r.Usage)
	}
	if r.SecondPass == nil || r.SecondPass.Error != "" || !strings.HasPrefix(r.SecondPass.Text, "One more after a second look:") || r.SecondPass.Added() != 1 {
		t.Fatalf("second pass %+v", r.SecondPass)
	}
	findings := v.Findings()
	if len(findings) != 2 || findings[0].Title != "fake defect" || findings[1].Title != "mirror defect" || findings[1].Path != "change.txt" || findings[0].Message != "The first line is wrong." {
		t.Fatalf("findings %+v from %q", findings, r.Text)
	}
	sameOnReplay(t, v)
}

// sameOnReplay checks that rebuilding a review from its reviewers' logs, as
// `slopcop review show` and an override do, gives the replies it recorded:
// the log of a reviewer that looked twice holds two replies.
func sameOnReplay(t *testing.T, v Verdict) {
	t.Helper()
	replayed, errs := Replay(v)
	if len(errs) > 0 || replayed.Status != v.Status || len(replayed.Reviewers) != len(v.Reviewers) {
		t.Fatalf("replay: %v %+v", errs, replayed)
	}
	for i, r := range replayed.Reviewers {
		if r.Text != v.Reviewers[i].Text || r.Status != v.Reviewers[i].Status {
			t.Fatalf("replayed %s as %q (%s), recorded %q (%s)", r.Name, r.Text, r.Status, v.Reviewers[i].Text, v.Reviewers[i].Status)
		}
	}
}

// TestSecondPassCanBeTheOnlyOneWithFindings checks that a reviewer whose
// first reply was clean reports what its second pass found.
func TestSecondPassCanBeTheOnlyOneWithFindings(t *testing.T) {
	v, _ := secondPassReview(t, "second-alone", largeChange(), 0)
	if v.Status != StatusFindings || len(v.Findings()) != 1 || v.Findings()[0].Title != "mirror defect" {
		t.Fatalf("%+v", v)
	}
	sameOnReplay(t, v)
}

// TestSecondPassWithNothingToAdd checks that a second reply without a
// finding, however it is worded, leaves the first reply as it was.
func TestSecondPassWithNothingToAdd(t *testing.T) {
	v, trace := secondPassReview(t, "second-none", largeChange(), 0)
	r := v.Reviewers[0]
	if v.Status != StatusFindings || len(v.Findings()) != 1 || v.Findings()[0].Malformed || strings.Contains(r.Text, "nothing more") || strings.Count(trace, "second-pass\n") != 1 {
		t.Fatalf("%+v\ntrace: %s", v, trace)
	}
	if r.SecondPass == nil || r.SecondPass.Text != "I found nothing more to report." || r.SecondPass.Added() != 0 {
		t.Fatalf("second pass %+v", r.SecondPass)
	}
	sameOnReplay(t, v)
	// A clean reply and a clean second pass are a clean review.
	if v, _ = secondPassReview(t, "clean", largeChange(), 0); v.Status != StatusClean || v.Reviewers[0].SecondPass == nil || v.Reviewers[0].Usage.Prompts != 2 {
		t.Fatalf("%+v", v)
	}
	sameOnReplay(t, v)
}

// TestSmallChangesAndLaterRoundsGetOnePass checks both limits of the second
// pass against a reviewer that would report more in one.
func TestSmallChangesAndLaterRoundsGetOnePass(t *testing.T) {
	v, trace := secondPassReview(t, "second-adds", "changed", 0)
	if v.Status != StatusFindings || len(v.Findings()) != 1 || v.Reviewers[0].SecondPass != nil || v.Reviewers[0].Usage.Prompts != 1 || strings.Contains(trace, "second-pass") {
		t.Fatalf("%+v\ntrace: %s", v, trace)
	}
	// The round after one with findings reviews what changed since.
	root, c, store := reviewRepoWith(t, largeChange())
	trace = filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("second-adds", "gpt-6.1-terra", trace)}}}
	if v = Run(context.Background(), store, c, o); v.Convergence == nil || v.Convergence.Round != 1 || v.Reviewers[0].SecondPass == nil {
		t.Fatalf("%+v", v)
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := gitx.Run(root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	base := git("rev-parse", "HEAD~1")
	if err := os.WriteFile(filepath.Join(root, "change.txt"), []byte(largeChange()+"fixed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "change.txt")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "fix")
	next, err := NewCapture(root, base, git("rev-parse", "HEAD^{tree}"))
	if err != nil {
		t.Fatal(err)
	}
	if v = Run(context.Background(), store, next, o); v.Reused || v.Convergence == nil || v.Convergence.Round != 2 || v.Reviewers[0].SecondPass != nil || v.Reviewers[0].Usage.Prompts != 1 {
		t.Fatalf("%+v", v)
	}
}

// TestFailedSecondPassLeavesTheFirstReply checks that a second pass that
// errors, ends without a reply or outlasts the reviewer's timeout does not
// fail a reviewer that had already given its review.
func TestFailedSecondPassLeavesTheFirstReply(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		timeout time.Duration
		status  Status
		why     string
	}{
		{"second-errors", 0, StatusFindings, "Second prompt failed"},
		{"second-empty", 0, StatusFindings, "no reply"},
		{"second-hangs", 3 * time.Second, StatusClean, "deadline exceeded"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			v, trace := secondPassReview(t, tc.mode, largeChange(), tc.timeout)
			r := v.Reviewers[0]
			if v.Status != tc.status || r.Status != tc.status || r.Error != "" || r.FirstError != "" || strings.Count(trace, "second-pass\n") != 1 {
				t.Fatalf("%+v\ntrace: %s", v, trace)
			}
			if r.SecondPass == nil || !strings.Contains(r.SecondPass.Error, tc.why) || r.SecondPass.Text != "" {
				t.Fatalf("second pass %+v", r.SecondPass)
			}
			if r.Usage == nil || r.Usage.Prompts != 2 {
				t.Fatalf("usage %+v", r.Usage)
			}
			sameOnReplay(t, v)
		})
	}
}

// TestCancelDuringSecondPassFailsTheReviewer checks that a check canceled
// while a reviewer looks again is not reported as reviewed.
func TestCancelDuringSecondPassFailsTheReviewer(t *testing.T) {
	root, c, store := reviewRepoWith(t, largeChange())
	trace := filepath.Join(t.TempDir(), "trace")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			if data, _ := os.ReadFile(trace); strings.Contains(string(data), "second-pass\n") {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Timeout: 30 * time.Second, Adapters: map[string][]string{"codex": fakeAdapter("second-hangs", "gpt-6.1-terra", trace)}}}
	v := Run(ctx, store, c, o)
	if v.Status != StatusFailed || v.Reviewers[0].Status != StatusFailed {
		t.Fatalf("%+v", v)
	}
}
