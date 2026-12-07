package review

import (
	"context"
	"errors"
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
		on      bool
		round   int
		capture Capture
		adapter string
		want    bool
	}{
		{"Codex, first round", true, 1, large, codexAdapter, true},
		{"Claude Code, first round", true, 1, large, "claude", true},
		{"the setting off", false, 1, large, codexAdapter, false},
		{"a later round", true, 2, large, codexAdapter, false},
		{"a small change", true, 1, small, codexAdapter, false},
		{"an adapter it was not tried on", true, 1, large, dshAdapter, false},
		{"a chat reviewer", true, 1, large, string(OpenRouter), false},
	} {
		if got := secondPass(tc.on, tc.round, tc.capture, tc.adapter) != ""; got != tc.want {
			t.Errorf("%s: second pass %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestJoinPasses(t *testing.T) {
	first := "- [P1] one `a.go:1`\nBody.\nTags: category=correctness"
	second := "Looking again, the retry path is wrong too.\n\n- [P2] two `a.go:9`\nOther body.\n"
	added := passAdds(second)
	if added != secondPassMark+"\n"+strings.TrimSpace(second) {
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
	// A reply that says it has no more findings adds nothing.
	for _, reply := range []string{CleanReply, "`No findings.`", "No further findings.", "no additional findings", "No more findings.\n", ""} {
		if got := passAdds(reply); got != "" {
			t.Errorf("passAdds(%q) = %q", reply, got)
		}
	}
	// Joined, the two passes parse as the findings of two replies. What the
	// second says before its first tagged finding stays in the reviewer's
	// text and is no part of the first reply's last finding, whose tag line
	// still closes it.
	for _, text := range []string{joinPasses(first, added), joinPasses(CleanReply, added)} {
		if !strings.Contains(text, "the retry path is wrong too") {
			t.Fatalf("the second reply's own words were cut: %q", text)
		}
		findings := ParseFindings("1-terra", text, nil)
		last := findings[len(findings)-1]
		if last.Title != "two" || last.Message != "Other body." || last.Malformed {
			t.Fatalf("%+v", findings)
		}
		if len(findings) == 2 && (findings[0].Message != "Body." || findings[0].Category != "correctness") {
			t.Fatalf("%+v", findings[0])
		}
		if want := 1 + strings.Count(text, "[P1]"); len(findings) != want {
			t.Fatalf("%d findings, want %d: %+v", len(findings), want, findings)
		}
	}
	if !hasVerdict(CleanReply) || !hasVerdict(first) || hasVerdict("The change looks wrong to me.") || hasVerdict("") {
		t.Fatal("hasVerdict")
	}
}

// TestUntaggedSecondPassIsKept checks that a second pass that reports a
// problem in its own words is a finding of its own, like a whole reply
// without a tagged finding, and not dropped or folded into the finding
// before it.
func TestUntaggedSecondPassIsKept(t *testing.T) {
	first := "- [P1] one `a.go:1`\nBody.\nTags: category=correctness"
	prose := "I found nothing else in the format, but the retry path\nalso drops the error."
	for _, tc := range []struct {
		name, first string
		want        int
	}{{"after findings", first, 2}, {"after a clean reply", CleanReply, 1}} {
		text := joinPasses(tc.first, passAdds(prose))
		findings := ParseFindings("1-terra", text, nil)
		if len(findings) != tc.want {
			t.Fatalf("%s: %+v", tc.name, findings)
		}
		last := findings[len(findings)-1]
		if !last.Malformed || last.Title != "I found nothing else in the format, but the retry path" || last.Message != "also drops the error." || last.ID == "" {
			t.Fatalf("%s: %+v", tc.name, last)
		}
		if tc.want == 2 && (findings[0].Malformed || findings[0].Message != "Body." || findings[0].Category != "correctness") {
			t.Fatalf("%s: the first finding took the second pass's text: %+v", tc.name, findings[0])
		}
		if parseVerdict(Reviewer{Text: text}) != StatusFindings {
			t.Fatalf("%s: not findings", tc.name)
		}
	}
	// The mark with nothing after it adds no finding.
	if findings := ParseFindings("1-terra", first+"\n\n"+secondPassMark+"\n", nil); len(findings) != 1 {
		t.Fatalf("%+v", findings)
	}
	if got := (&SecondPass{Text: prose}).Added(); got != 1 {
		t.Fatalf("added %d", got)
	}
	if got := (&SecondPass{Text: "Two more.\n- [P2] a `a.go:2`\nB.\n- [P3] b `a.go:3`\nB."}).Added(); got != 2 {
		t.Fatalf("added %d", got)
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
	if got.Prompts != 2 || got.Unreported != 1 || got.InputTokens != 100 || got.ReportedUSD == nil || *got.ReportedUSD != 0.25 || !got.Partial {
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
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, SecondPass: true, Timeout: timeout, Adapters: map[string][]string{"codex": adapter}}}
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

// TestSecondPassWithNothingToAdd checks that a second reply that says it has
// no additional findings leaves the first reply as it was.
func TestSecondPassWithNothingToAdd(t *testing.T) {
	v, trace := secondPassReview(t, "second-none", largeChange(), 0)
	r := v.Reviewers[0]
	if v.Status != StatusFindings || len(v.Findings()) != 1 || v.Findings()[0].Malformed || strings.Contains(r.Text, "additional") || strings.Count(trace, "second-pass\n") != 1 {
		t.Fatalf("%+v\ntrace: %s", v, trace)
	}
	if r.SecondPass == nil || r.SecondPass.Text != "No additional findings." || r.SecondPass.Added() != 0 {
		t.Fatalf("second pass %+v", r.SecondPass)
	}
	sameOnReplay(t, v)
	// A clean reply and a clean second pass are a clean review.
	if v, _ = secondPassReview(t, "clean", largeChange(), 0); v.Status != StatusClean || v.Reviewers[0].SecondPass == nil || v.Reviewers[0].Usage.Prompts != 2 {
		t.Fatalf("%+v", v)
	}
	sameOnReplay(t, v)
}

// TestSecondPassInItsOwnWordsIsReported checks, through a review, that a
// second reply outside the finding format fails the review like any reply
// without a tagged finding, after a first reply with findings and after a
// clean one.
func TestSecondPassInItsOwnWordsIsReported(t *testing.T) {
	for mode, want := range map[string]int{"second-prose": 2, "second-prose-alone": 1} {
		v, _ := secondPassReview(t, mode, largeChange(), 0)
		findings := v.Findings()
		if v.Status != StatusFindings || len(findings) != want {
			t.Fatalf("%s: %+v", mode, v)
		}
		last := findings[len(findings)-1]
		if !last.Malformed || last.Title != "The retry path has the same fault." || last.Message != "It drops the error in change.txt." {
			t.Fatalf("%s: %+v", mode, last)
		}
		sameOnReplay(t, v)
	}
}

// TestSecondPassProseBeforeCleanDidNotFinish checks that a second reply that
// explains itself and ends in "No findings." is no verdict: the first reply
// stands, with its one finding and no malformed one, and the pass is recorded
// as not finished with its text kept.
func TestSecondPassProseBeforeCleanDidNotFinish(t *testing.T) {
	v, _ := secondPassReview(t, "second-prose-clean", largeChange(), 0)
	findings := v.Findings()
	p := v.Reviewers[0].SecondPass
	if v.Status != StatusFindings || len(findings) != 1 || findings[0].Malformed || p == nil || !strings.Contains(p.Error, "not a verdict") || !strings.HasSuffix(p.Text, CleanReply) {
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
	// The round after one with findings gets one pass.
	root, c, store := reviewRepoWith(t, largeChange())
	trace = filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, SecondPass: true, Adapters: map[string][]string{"codex": fakeAdapter("second-adds", "gpt-6.1-terra", trace)}}}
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

// TestSecondPassWithoutACostLeavesItPartial checks the session cost of a
// reviewer that looked twice: the figure of the second turn stands for both,
// and a second turn that ended before its adapter sent one leaves the first
// turn's figure, marked as covering less than the reviewer used.
func TestSecondPassWithoutACostLeavesItPartial(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		partial bool
	}{{"second-adds", false}, {"second-errors", true}} {
		root, c, store := reviewRepoWith(t, largeChange())
		adapter := append(fakeAdapter(tc.mode, "gpt-6.1-terra", filepath.Join(t.TempDir(), "trace")), "--fake-usage=100,0,0,10,0,110,0.25")
		o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, SecondPass: true, Adapters: map[string][]string{"codex": adapter}}}
		v := Run(context.Background(), store, c, o)
		u := v.Reviewers[0].Usage
		if v.Reviewers[0].SecondPass == nil || u == nil || u.Prompts != 2 || u.ReportedUSD == nil || *u.ReportedUSD != 0.25 || u.Partial != tc.partial {
			t.Fatalf("%s: usage %+v of %+v", tc.mode, u, v.Reviewers[0])
		}
	}
}

// TestSecondPassIsOffUnlessSet checks that a large change gets one pass
// without the setting, and that the setting is part of what a saved review is
// reused for: turning it on runs the review again.
func TestSecondPassIsOffUnlessSet(t *testing.T) {
	root, c, store := reviewRepoWith(t, largeChange())
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("second-adds", "gpt-6.1-terra", trace)}}}
	v := Run(context.Background(), store, c, o)
	data, _ := os.ReadFile(trace)
	if v.Reused || len(v.Findings()) != 1 || v.Reviewers[0].SecondPass != nil || v.Reviewers[0].Usage.Prompts != 1 || strings.Contains(string(data), "second-pass") {
		t.Fatalf("%+v\ntrace: %s", v, data)
	}
	if v = Run(context.Background(), store, c, o); !v.Reused {
		t.Fatalf("an unchanged review ran again: %+v", v)
	}
	o.Settings.SecondPass = true
	if v = Run(context.Background(), store, c, o); v.Reused {
		t.Fatalf("a review saved without a second pass was reused with the setting on: %+v", v)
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

// TestWatchdogStopDuringSecondPassLeavesTheFirstReply checks that a reviewer
// stopped for sending nothing during its second pass keeps the review it
// gave: the watchdog records its reason where a forbidden tool call is
// recorded, and that one still fails the reviewer.
func TestWatchdogStopDuringSecondPassLeavesTheFirstReply(t *testing.T) {
	oldLimit, oldTick := NoProgressTimeout, progressTick
	NoProgressTimeout, progressTick = 1500*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { NoProgressTimeout, progressTick = oldLimit, oldTick })
	v, trace := secondPassReview(t, "second-hangs", largeChange(), time.Minute)
	r := v.Reviewers[0]
	if v.Status != StatusClean || r.Status != StatusClean || r.Error != "" || strings.Count(trace, "second-pass\n") != 1 {
		t.Fatalf("%+v\ntrace: %s", v, trace)
	}
	if r.SecondPass == nil || !strings.Contains(r.SecondPass.Error, "stopped instead of waiting out its timeout") {
		t.Fatalf("second pass %+v", r.SecondPass)
	}
}

// TestCancelDuringSecondPassFailsTheReviewer checks that a check canceled or
// interrupted while a reviewer looks again is not reported as reviewed. The
// CLI cancels with the signal as the cause, so the cause is no plain
// cancellation.
func TestCancelDuringSecondPassFailsTheReviewer(t *testing.T) {
	for _, cause := range []error{nil, errors.New("interrupt")} {
		root, c, store := reviewRepoWith(t, largeChange())
		trace := filepath.Join(t.TempDir(), "trace")
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		go func() {
			for {
				if data, _ := os.ReadFile(trace); strings.Contains(string(data), "second-pass\n") {
					cancel(cause)
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}()
		o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, SecondPass: true, Timeout: 30 * time.Second, Adapters: map[string][]string{"codex": fakeAdapter("second-hangs", "gpt-6.1-terra", trace)}}}
		v := Run(ctx, store, c, o)
		if v.Status != StatusFailed || v.Reviewers[0].Status != StatusFailed {
			t.Fatalf("cause %v: %+v", cause, v)
		}
	}
}
