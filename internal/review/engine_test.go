package review

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

func reviewRepo(t *testing.T) (string, Capture, *Store) {
	t.Helper()
	return reviewRepoWith(t, "changed")
}

// reviewRepoWith is reviewRepo with a change that writes content to
// change.txt.
func reviewRepoWith(t *testing.T, content string) (string, Capture, *Store) {
	t.Helper()
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		v, err := gitx.Run(root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	git("init")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "change.txt"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "change.txt")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "change")
	capture, err := NewCapture(root, base, git("rev-parse", "HEAD^{tree}"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	t.Setenv("SLOPCOP_FAKE_ACP", "1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	return root, capture, store
}
func fakeAdapter(mode, model, trace string) []string {
	return []string{os.Args[0], "-test.run=^TestFakeAgent$", "--", "--fake-mode=" + mode, "--fake-model=" + model, "--fake-trace=" + trace}
}
func TestConfiguredReviewersNoFallback(t *testing.T) {
	root, c, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra, Flash}, Adapters: map[string][]string{"codex": fakeAdapter("clean", "gpt-6-terra", trace), "dsh": fakeAdapter("new-error", "deepseek-flash", trace)}}}
	v := Run(context.Background(), store, c, o)
	// Without fallbacks, two reviewers and a minimum of two, one failure
	// fails the review; it still does not stop the reviewer that started.
	if v.Status != StatusFailed || !v.Incomplete || len(v.Reviewers) != 2 || v.Reviewers[0].Status != StatusClean || v.Reviewers[1].Status != StatusFailed || v.Reviewers[1].FirstError == "" {
		t.Fatalf("%+v", v)
	}
	data, _ := os.ReadFile(trace)
	if strings.Count(string(data), "prompt") != 1 {
		t.Fatal(string(data))
	}
}

// TestProseBeforeCleanReplyIsNoFinding checks that a reviewer whose reply
// ends in "No findings." after other text, and tags no finding, fails without
// a verdict instead of counting as one malformed finding: it is retried, and
// when it never gives a verdict the review is incomplete, not one with
// findings.
func TestProseBeforeCleanReplyIsNoFinding(t *testing.T) {
	t.Run("retried", func(t *testing.T) {
		root, c, store := reviewRepo(t)
		o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra, Flash}, Adapters: map[string][]string{"codex": fakeAdapter("clean", "gpt-6-terra", ""), "dsh": fakeAdapter("prose-clean-once", "deepseek-flash", "")}}}
		v := Run(context.Background(), store, c, o)
		r := v.Reviewers[1]
		if v.Status != StatusClean || len(v.Findings()) != 0 || r.Status != StatusClean || !strings.Contains(r.FirstError, "not a verdict") {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("never", func(t *testing.T) {
		root, c, store := reviewRepo(t)
		o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra, Flash}, Adapters: map[string][]string{"codex": fakeAdapter("clean", "gpt-6-terra", ""), "dsh": fakeAdapter("prose-clean", "deepseek-flash", "")}}}
		v := Run(context.Background(), store, c, o)
		r := v.Reviewers[1]
		if v.Status != StatusFailed || !v.Incomplete || len(v.Findings()) != 0 || r.Status != StatusFailed || !strings.Contains(r.Error, "not a verdict") {
			t.Fatalf("%+v", v)
		}
	})
}

func TestProseBeforeClean(t *testing.T) {
	for text, want := range map[string]bool{
		"No findings.":     false,
		"  No findings.\n": false,
		"I could not read the patches.\n\nNo findings.": true,
		"Looks fine.\nNo findings.\n":                   true,
		"- [P1] a defect\nNo findings.":                 false,
		"Looks fine to me.":                             false,
		"Not quite: No findings.":                       false,
	} {
		if got := proseBeforeClean(text); got != want {
			t.Errorf("proseBeforeClean(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestAuthFailureKeepsPartial(t *testing.T) {
	root, c, store := reviewRepo(t)
	o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra, Flash}, Adapters: map[string][]string{"codex": fakeAdapter("findings", "gpt-6-terra", ""), "dsh": fakeAdapter("auth-required", "deepseek-flash", "")}}}
	v := Run(context.Background(), store, c, o)
	// Findings stand even though the other reviewer failed; a missing login
	// is not retried.
	if v.Status != StatusFindings || len(v.Reviewers) != 2 || !strings.Contains(v.Reviewers[0].Text, "fake defect") || v.Reviewers[1].Status != StatusFailed || v.Reviewers[1].FirstError != "" {
		t.Fatalf("%+v", v)
	}
	if err := store.Override("reason", c.Tree); err == nil {
		t.Fatal("override allowed while a reviewer failed")
	}
}

// TestRefusedEscalationIsRetried checks that a Codex reviewer whose turn ends
// because slopcop refused a command outside its sandbox runs once more in a
// fresh session, told why, and that its verdict then counts.
func TestRefusedEscalationIsRetried(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Sol}, Adapters: map[string][]string{"codex": fakeAdapter("escalate", "gpt-6.10-terra,gpt-6.1-sol", trace)}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusClean || len(v.Reviewers) != 2 {
		t.Fatalf("%+v", v)
	}
	for _, r := range v.Reviewers {
		if r.Status != StatusClean || !strings.Contains(r.FirstError, "incomplete turn: cancelled") || !strings.Contains(r.FirstError, `"go test ./..."`) || !strings.HasSuffix(r.Log, "-retry.jsonl") || r.FirstLog == "" {
			t.Fatalf("%+v", r)
		}
	}
	data, _ := os.ReadFile(trace)
	if strings.Count(string(data), "permission=cancel") != 2 || strings.Count(string(data), "retry-prompt") != 2 {
		t.Fatalf("trace: %s", data)
	}
	// A review with a retried reviewer that finished is complete, so it is
	// reused.
	if v = Run(context.Background(), s, c, o); !v.Reused {
		t.Fatalf("%+v", v)
	}
}

// TestDeclineKeepsTheTurnGoing checks that slopcop picks the refusal that
// lets the reviewer continue when the adapter offers one, so no retry is
// needed.
func TestDeclineKeepsTheTurnGoing(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Sol}, Adapters: map[string][]string{"codex": fakeAdapter("escalate-decline", "gpt-6.1-sol", trace)}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusClean || v.Reviewers[0].FirstError != "" {
		t.Fatalf("%+v", v)
	}
	data, _ := os.ReadFile(trace)
	if !strings.Contains(string(data), "permission=decline") || strings.Contains(string(data), "retry-prompt") {
		t.Fatalf("trace: %s", data)
	}
}

// TestMinCompletedReviewers checks the rule for a reviewer that still fails
// after its retry: the review stands on the reviewers that finished when at
// least MinCompleted did, and fails otherwise.
func TestMinCompletedReviewers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		min       int
		reviewers []Family
		want      Status
	}{
		{"default of two, two reviewers", 0, []Family{Terra, Flash}, StatusFailed},
		{"minimum of one", 1, []Family{Terra, Flash}, StatusClean},
		{"default of two, three reviewers", 0, []Family{Terra, Terra, Flash}, StatusClean},
		{"none finished", 0, []Family{Flash}, StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, c, s := reviewRepo(t)
			// Flash stands in for a reviewer that keeps failing.
			o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: tc.reviewers, MinCompleted: tc.min, Adapters: map[string][]string{"codex": fakeAdapter("clean", "gpt-6.10-terra", ""), "dsh": fakeAdapter("escalate-always", "deepseek-flash", "")}}}
			v := Run(context.Background(), s, c, o)
			if v.Status != tc.want {
				t.Fatalf("%+v", v)
			}
			failed := v.Reviewers[len(v.Reviewers)-1]
			if failed.Status != StatusFailed || !strings.Contains(failed.Error, "retried once") || !strings.Contains(failed.Error, "Run the check again") || failed.FirstLog == "" {
				t.Fatalf("%+v", failed)
			}
			// A review a reviewer did not finish is never reused.
			if v = Run(context.Background(), s, c, o); v.Reused {
				t.Fatalf("reused: %+v", v)
			}
		})
	}
}

func TestReviewStatus(t *testing.T) {
	clean, findings, failed := Reviewer{Text: CleanReply}, Reviewer{Text: "bug"}, Reviewer{Error: "x"}
	for _, tc := range []struct {
		rs         []Reviewer
		min        int
		want       Status
		incomplete bool
	}{
		{nil, 1, StatusFailed, true},
		{[]Reviewer{failed}, 1, StatusFailed, true},
		{[]Reviewer{clean, failed}, 1, StatusClean, false},
		{[]Reviewer{clean, failed}, 2, StatusFailed, true},
		{[]Reviewer{findings, failed}, 2, StatusFindings, true},
		{[]Reviewer{clean, findings}, 2, StatusFindings, false},
		{[]Reviewer{clean, clean, failed}, 2, StatusClean, false},
	} {
		if got, incomplete := reviewStatus(tc.rs, tc.min); got != tc.want || incomplete != tc.incomplete {
			t.Errorf("%+v min %d: %s %v, want %s %v", tc.rs, tc.min, got, incomplete, tc.want, tc.incomplete)
		}
	}
}

// runTimingOut reviews with a fake adapter in mode, which hangs once it
// records marker, under a reviewer timeout short enough to end the hang. The
// timeout also covers launching the adapter, which a loaded runner (Windows
// especially) can spend in full before marker, so the review runs again with
// a longer timeout until the fake records marker before the deadline.
func runTimingOut(t *testing.T, mode, marker string) (Verdict, string) {
	t.Helper()
	var data []byte
	for _, timeout := range []time.Duration{300 * time.Millisecond, time.Second, 3 * time.Second, 10 * time.Second} {
		root, c, s := reviewRepo(t)
		trace := filepath.Join(t.TempDir(), "trace")
		o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Timeout: timeout, Adapters: map[string][]string{"codex": fakeAdapter(mode, "gpt-6.10-terra", trace)}}}
		v := Run(context.Background(), s, c, o)
		data, _ = os.ReadFile(trace)
		if strings.Contains(string(data), marker+"\n") {
			return v, string(data)
		}
	}
	t.Fatalf("the fake adapter never recorded %s before the timeout: %s", marker, data)
	return Verdict{}, ""
}

// TestReviewerSessionsAreDeleted checks that slopcop deletes each reviewer's
// session from the adapter's history when the reviewer is done, whether it
// finished, failed, or timed out, and only when the adapter supports it.
func TestReviewerSessionsAreDeleted(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		deletes int
	}{
		{"clean", 1},
		{"escalate-always", 2},
		{"hang", 1},
		{"no-delete", 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var v Verdict
			var data string
			if tc.mode == "hang" {
				// The session exists once the prompt arrives; the timeout
				// then ends the hung prompt.
				v, data = runTimingOut(t, tc.mode, "prompt")
			} else {
				root, c, s := reviewRepo(t)
				trace := filepath.Join(t.TempDir(), "trace")
				o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter(tc.mode, "gpt-6.10-terra", trace)}}}
				v = Run(context.Background(), s, c, o)
				raw, _ := os.ReadFile(trace)
				data = string(raw)
			}
			if got := strings.Count(data, "delete=fake"); got != tc.deletes {
				log, _ := os.ReadFile(filepath.Join(v.LogDir, "1-terra.stderr.log"))
				t.Fatalf("deletes %d, want %d: %s\n%s", got, tc.deletes, data, log)
			}
		})
	}
}

// TestStartupTimeoutIsNotRetried checks that a reviewer whose session setup
// times out fails without a second attempt, which would wait out another
// full timeout.
func TestStartupTimeoutIsNotRetried(t *testing.T) {
	v, data := runTimingOut(t, "hang-session", "new-session")
	if v.Status != StatusFailed || v.Reviewers[0].FirstError != "" || !strings.Contains(v.Reviewers[0].Error, "deadline exceeded") || strings.Count(data, "new-session") != 1 {
		t.Fatalf("%+v\n%s", v, data)
	}
}

// TestTakeFallback checks that fallbacks go in order, prefer another adapter
// than the reviewer they replace, and stop once enough reviewers finished.
func TestTakeFallback(t *testing.T) {
	p := &panel{min: 2, fallbacks: []Family{Sol, Flash, Haiku}}
	for _, want := range []Family{Flash, Haiku, Sol} {
		if f, _, ok := p.takeFallback(Terra); !ok || f != want {
			t.Fatalf("got %s %v, want %s", f, ok, want)
		}
	}
	if _, _, ok := p.takeFallback(Terra); ok {
		t.Fatal("fallbacks ran out")
	}
	p = &panel{min: 2, completed: 2, fallbacks: []Family{Haiku}}
	if _, _, ok := p.takeFallback(Terra); ok {
		t.Fatal("fallback after the minimum finished")
	}
}

func TestFailureCause(t *testing.T) {
	for _, tc := range []struct {
		err  string
		want string
	}{
		{`{"code":-32000,"message":"Authentication required"}`, "not signed in"},
		{"You exceeded your current quota, please check your plan and billing details", "out of credits"},
		{"429 Too Many Requests", "rate limiting"},
		{"connect ECONNREFUSED 127.0.0.1:443", "could not be reached"},
		{"incomplete turn: cancelled", "Run the check again to retry"},
	} {
		got := explainFailure(Reviewer{Family: Sol, Error: tc.err}, errors.New(tc.err))
		if !strings.Contains(got, tc.want) || !strings.Contains(got, tc.err) {
			t.Errorf("%q: %q", tc.err, got)
		}
	}
}

// TestFallbackStandsIn checks that a reviewer that still fails after its
// retry hands its place to a fallback on another adapter, and that the
// fallback's verdict counts toward the minimum.
func TestFallbackStandsIn(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Flash}, Fallbacks: []Family{Flash, Haiku}, Adapters: map[string][]string{
		"codex":  fakeAdapter("clean", "gpt-6.10-terra", ""),
		"dsh":    fakeAdapter("escalate-always", "deepseek-flash", ""),
		"claude": fakeAdapter("clean", "haiku", trace),
	}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusClean || v.Incomplete || len(v.Reviewers) != 3 {
		t.Fatalf("%+v", v)
	}
	fb := v.Reviewers[2]
	if fb.Name != "fallback1-haiku" || fb.StandsInFor != "2-flash" || fb.Status != StatusClean || v.Reviewers[1].Status != StatusFailed {
		t.Fatalf("%+v", v.Reviewers)
	}
	if err := s.Override("reason", c.Tree); err == nil {
		t.Fatal("override allowed while a reviewer failed")
	}
}

// TestUnreadChangeSkipsAReplacedReviewer checks that what a failed primary
// could not read does not block a slot its fallback finished.
func TestUnreadChangeSkipsAReplacedReviewer(t *testing.T) {
	v := Verdict{Status: StatusFindings, Reviewers: []Reviewer{
		{Name: "1-terra", Error: "boom", UnreadChange: "big.rs was not read"},
		{Name: "2-sol", Text: "- [P1] x"},
		{Name: "fallback1-opus", StandsInFor: "1-terra", Text: CleanReply},
	}}
	if got := v.unreadChange(); got != "" || !v.Overridable() {
		t.Fatalf("unreadChange %q, overridable %v", got, v.Overridable())
	}
	v.Reviewers = v.Reviewers[:2]
	if got := v.unreadChange(); got == "" || v.Overridable() {
		t.Fatalf("unreadChange %q, overridable %v", got, v.Overridable())
	}
}

// TestOverrideAcceptsAFallbacksFindings checks that a review whose failed
// primary was replaced by a fallback that reported findings can be
// overridden: the slot finished, so the check's "override" advice and the
// override itself agree. A failed reviewer no fallback replaced still blocks
// the override, and the refusal names it instead of saying there is nothing
// to override.
func TestOverrideAcceptsAFallbacksFindings(t *testing.T) {
	t.Run("replaced", func(t *testing.T) {
		root, c, s := reviewRepo(t)
		o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Flash}, Fallbacks: []Family{Haiku}, Adapters: map[string][]string{
			"codex":  fakeAdapter("clean", "gpt-6.10-terra", ""),
			"dsh":    fakeAdapter("escalate-always", "deepseek-flash", ""),
			"claude": fakeAdapter("findings", "haiku", ""),
		}}}
		v := Run(context.Background(), s, c, o)
		if v.Status != StatusFindings || v.Incomplete || len(v.Reviewers) != 3 || v.Reviewers[1].Status != StatusFailed || v.Reviewers[2].StandsInFor != "2-flash" {
			t.Fatalf("%+v", v)
		}
		if !v.Overridable() {
			t.Fatalf("not overridable: %+v", v.Reviewers)
		}
		if err := s.Override("reason", c.Tree); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("not replaced", func(t *testing.T) {
		root, c, s := reviewRepo(t)
		o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Flash}, MinCompleted: 1, Adapters: map[string][]string{
			"codex": fakeAdapter("findings", "gpt-6.10-terra", ""),
			"dsh":   fakeAdapter("escalate-always", "deepseek-flash", ""),
		}}}
		v := Run(context.Background(), s, c, o)
		if v.Status != StatusFindings || v.Reviewers[1].Status != StatusFailed {
			t.Fatalf("%+v", v)
		}
		err := s.Override("reason", c.Tree)
		if err == nil || !strings.Contains(err.Error(), "reviewer 2-flash did not finish") || strings.Contains(err.Error(), "nothing to override") {
			t.Fatalf("%v", err)
		}
	})
}

func TestGroupVerdictJudgesASlotByItsLastStandIn(t *testing.T) {
	failed := Reviewer{Name: "1-terra", Error: "boom"}
	for _, tc := range []struct {
		rs   []Reviewer
		want Status
	}{
		{[]Reviewer{failed, {Name: "2-sol", Text: CleanReply}}, StatusFailed},
		{[]Reviewer{failed, {Name: "2-sol", Text: CleanReply}, {Name: "fallback1-opus", StandsInFor: "1-terra", Text: CleanReply}}, StatusClean},
		{[]Reviewer{failed, {Name: "2-sol", Text: CleanReply}, {Name: "fallback1-opus", StandsInFor: "1-terra", Text: "- [P1] x"}}, StatusFindings},
		{[]Reviewer{failed, {Name: "2-sol", Text: CleanReply}, {Name: "fallback1-opus", StandsInFor: "1-terra", Text: CleanReply}, {Name: "fallback2-flash", StandsInFor: "1-terra", Error: "boom"}}, StatusFailed},
		{[]Reviewer{failed, {Name: "2-sol", Text: CleanReply}, {Name: "fallback1-flash", StandsInFor: "1-terra", Error: "boom"}, {Name: "fallback2-opus", StandsInFor: "1-terra", Text: CleanReply}}, StatusClean},
		// A saved stand-in whose prose ends in the clean reply, from before
		// such a reply failed the reviewer, did not finish its slot.
		{[]Reviewer{failed, {Name: "2-sol", Text: CleanReply}, {Name: "fallback1-flash", StandsInFor: "1-terra", Status: StatusFindings, Text: "I could not read the patches.\n\nNo findings."}}, StatusFailed},
	} {
		if got := groupVerdict(tc.rs); got != tc.want {
			t.Errorf("groupVerdict(%+v) = %s, want %s", tc.rs, got, tc.want)
		}
	}
}

func TestEmptyReviewers(t *testing.T) {
	root, c, store := reviewRepo(t)
	v := Run(context.Background(), store, c, Options{Root: root})
	if v.Status != StatusFailed || !strings.Contains(v.Error, "slopcop init") {
		t.Fatalf("%+v", v)
	}
}
func TestNoEchoAndNoAllow(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want Status
	}{{"no-echo", StatusClean}, {"no-allow", StatusFailed}} {
		t.Run(tc.mode, func(t *testing.T) {
			root, c, s := reviewRepo(t)
			o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter(tc.mode, "gpt-6.10-terra", "")}}}
			v := Run(context.Background(), s, c, o)
			if v.Status != tc.want {
				t.Fatalf("%+v", v)
			}
		})
	}
}

// TestConnectionErrorReplyFails checks that an adapter that ends its turn
// with its own connection error is a failed reviewer that gets its retry, not
// a reviewer with findings.
func TestConnectionErrorReplyFails(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("offline", "gpt-6.10-terra", trace)}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusFailed || len(v.Reviewers) != 1 || v.Reviewers[0].Status != StatusFailed || !strings.Contains(v.Reviewers[0].Error, "could not be reached") {
		t.Fatalf("%+v", v)
	}
	data, _ := os.ReadFile(trace)
	if strings.Count(string(data), "\nprompt\n") != 2 {
		t.Fatalf("reviewer was not retried: %s", data)
	}
}

// TestReviewerWithoutRestrictiveModeFails checks that a reviewer whose adapter
// offers no read-only mode fails rather than running in the adapter's default.
func TestReviewerWithoutRestrictiveModeFails(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("no-mode", "gpt-6.10-terra", trace)}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusFailed || len(v.Reviewers) != 1 || v.Reviewers[0].Status != StatusFailed || !strings.Contains(v.Reviewers[0].Error, "mode=read-only") {
		t.Fatalf("%+v", v)
	}
	data, _ := os.ReadFile(trace)
	if strings.Contains(string(data), "prompt") {
		t.Fatalf("reviewer was prompted: %s", data)
	}
}

// TestFlashSessionOpensThePatchesAsARoot checks that a dsh reviewer, whose
// file tools read only inside its workspace roots, gets the exported patches
// it is told to read as an additional root of its session.
func TestFlashSessionOpensThePatchesAsARoot(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Flash}, Adapters: map[string][]string{"dsh": fakeAdapter("cwd", "deepseek-flash", trace)}}}
	if v := Run(context.Background(), s, c, o); v.Status != StatusClean {
		t.Fatalf("%+v", v)
	}
	data, _ := os.ReadFile(trace)
	var roots []string
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "session-root="); ok {
			roots = append(roots, v)
		}
	}
	if len(roots) != 1 || !strings.Contains(roots[0], "slopcop-patches-") || !strings.HasSuffix(roots[0], " patches=true") {
		t.Fatalf("session roots %q; trace: %s", roots, data)
	}
}

// TestAdapterStartsInAPrivateDirectory checks that the adapter process runs
// in its own directory under the user cache, which neither the repository nor
// another user controls, while its ACP session is still rooted in the
// repository. The directory is gone once the review ends.
func TestAdapterStartsInAPrivateDirectory(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Flash}, Adapters: map[string][]string{"dsh": fakeAdapter("cwd", "deepseek-flash", trace)}}}
	if v := Run(context.Background(), s, c, o); v.Status != StatusClean {
		t.Fatalf("%+v", v)
	}
	data, _ := os.ReadFile(trace)
	var process string
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "process-cwd="); ok {
			process = v
		}
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.EvalSymlinks(filepath.Join(cache, "slopcop", "adapters"))
	if err != nil {
		t.Fatal(err)
	}
	if process == "" || filepath.Dir(process) != parent || !strings.Contains(string(data), "process-manifest={}\n") || !strings.Contains(string(data), "session-cwd="+root+"\n") {
		t.Fatalf("trace: %s", data)
	}
	if _, err := os.Stat(process); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("working directory left behind: %v", err)
	}
}

// useCacheDir points os.UserCacheDir below dir on every platform.
func useCacheDir(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("LocalAppData", filepath.Join(dir, "cache"))
}

// TestAdapterWorkDirRefusesAnUnsafeCache checks that an adapter never starts
// below a directory other users can write to, or below the reviewed
// repository: npm would read their .npmrc, node_modules and workspaces.
func TestAdapterWorkDirRefusesAnUnsafeCache(t *testing.T) {
	t.Run("inside the repository", func(t *testing.T) {
		root := t.TempDir()
		useCacheDir(t, root)
		if _, err := adapterWorkDir(root); err == nil || !strings.Contains(err.Error(), "inside the repository") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("inside the repository under another spelling", func(t *testing.T) {
		parent := t.TempDir()
		root := filepath.Join(parent, "repo")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		respelled := filepath.Join(parent, "REPO")
		if _, err := os.Stat(respelled); err != nil {
			t.Skip("case-sensitive filesystem")
		}
		useCacheDir(t, respelled)
		if _, err := adapterWorkDir(root); err == nil || !strings.Contains(err.Error(), "inside the repository") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("relative", func(t *testing.T) {
		t.Setenv("HOME", "relative-home")
		t.Setenv("XDG_CACHE_HOME", "")
		t.Setenv("LocalAppData", "relative-home")
		if _, err := adapterWorkDir(t.TempDir()); err == nil {
			t.Fatal("accepted a relative cache directory")
		}
		if _, err := os.Stat("relative-home"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created a directory from the relative path: %v", err)
		}
	})
	t.Run("below a directory every user can write to", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not report access in permission bits")
		}
		shared := t.TempDir()
		if err := os.Chmod(shared, 0o777); err != nil {
			t.Fatal(err)
		}
		useCacheDir(t, shared)
		if _, err := adapterWorkDir(t.TempDir()); err == nil || !strings.Contains(err.Error(), "other users can write to") {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestFailedReviewerNamesRefusedRequest checks that a failed reviewer's error
// carries the permission request slopcop refused during the turn.
func TestFailedReviewerNamesRefusedRequest(t *testing.T) {
	root, c, s := reviewRepo(t)
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("denied-then-fail", "gpt-6.10-terra", "")}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusFailed || len(v.Reviewers) != 1 || !strings.Contains(v.Reviewers[0].Error, "reviewer requested execute permission: rm -rf .") {
		t.Fatalf("%+v", v)
	}
}
func TestReuseAndInvalidation(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("findings", "gpt-6.10-terra", trace)}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusFindings {
		t.Fatal(v)
	}
	v = Run(context.Background(), s, c, o)
	if !v.Reused {
		t.Fatal("no reuse")
	}
	o.Intent = "different"
	v = Run(context.Background(), s, c, o)
	if v.Reused {
		t.Fatal("reused different intent")
	}
	o.Settings.Reviewers = []Family{Terra, Flash}
	o.Settings.Adapters["dsh"] = []string{"/missing/slopcop-fake"}
	o.Settings.Adapters["claude"] = []string{"/missing/slopcop-fake"}
	v = Run(context.Background(), s, c, o)
	if v.Status != StatusFindings || !v.Incomplete || v.Reused {
		t.Fatal(v)
	}
	if err := s.Override("false positive", c.Tree); err == nil {
		t.Fatal("old findings override allowed")
	}
	b, err := os.ReadFile(filepath.Join(s.dir, roundsFile))
	if err != nil || !strings.Contains(string(b), "fake defect") {
		t.Fatal(err)
	}
	o.Settings.Reviewers = []Family{Terra}
	o.Settings.Adapters["codex"] = fakeAdapter("clean", "gpt-6.10-terra", trace)
	v = Run(context.Background(), s, c, o)
	if v.Status != StatusClean {
		t.Fatal(v)
	}
	p, _ := os.ReadFile(filepath.Join(v.LogDir, "prompt.txt"))
	if !strings.Contains(string(p), "fake defect") {
		t.Fatal("previous findings omitted")
	}
	if _, err := os.Stat(filepath.Join(s.dir, roundsFile)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
func TestOverrideRules(t *testing.T) {
	root, c, s := reviewRepo(t)
	r := Record{Verdict: Verdict{Status: StatusFindings, Capture: c, Reviewers: []Reviewer{{Text: "bug"}}}}
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := s.Override(" ", c.Tree); err == nil {
		t.Fatal("empty reason")
	}
	if err := s.Override("reason", "wrong"); err == nil {
		t.Fatal("tree mismatch")
	}
	for _, tc := range []struct {
		exit      int
		status    string
		allowed   bool
		blocks    bool
		runFailed bool
	}{
		{2, "incomplete", true, false, false},
		{0, "clean", true, false, false},
		{0, "skipped", true, false, false},
		{2, "failed", false, true, false},
		{3, "pending", false, true, false},
		{1, "findings", false, true, false},
		{1, "findings", true, false, false},
		// A failed analyzer run that blocks with no finding to blame.
		{2, "incomplete", true, true, true},
		{1, "findings", true, true, true},
	} {
		if err := s.SetStatic(tc.exit, tc.status, tc.blocks, notRunIf(tc.runFailed)); err != nil {
			t.Fatal(err)
		}
		err := s.Override("reason", c.Tree)
		if (err == nil) != tc.allowed {
			t.Errorf("override static %d/%s: %v", tc.exit, tc.status, err)
		}
		if !tc.allowed && (err == nil || !strings.Contains(err.Error(), "static")) {
			t.Errorf("override reason missing %s: %v", tc.status, err)
		}
	}
	if err := s.SetStatic(2, "incomplete", false, StaticRan); err != nil {
		t.Fatal(err)
	}
	if err := s.Override("reason", c.Tree); err != nil {
		t.Fatal(err)
	}
	ok, err := Reviewed(root, c.Tree)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	b, err := os.ReadFile(filepath.Join(s.dir, "overrides.jsonl"))
	if err != nil || !strings.Contains(string(b), "reason") || !strings.Contains(string(b), "bug") {
		t.Fatal(err)
	}
	r.Status = StatusClean
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := s.Override("reason", c.Tree); err == nil {
		t.Fatal("clean override")
	}
	// A clean review beside a failed analyzer run: the override accepts the
	// static half alone, and adds no round for reviewers to read.
	if err := s.SetStatic(2, "incomplete", true, StaticRunFailed); err != nil {
		t.Fatal(err)
	}
	if err := Unmark(root, c.Tree); err != nil {
		t.Fatal(err)
	}
	if err := s.Override("the analyzer run times out on every check", c.Tree); err != nil {
		t.Fatalf("clean review, failed run: %v", err)
	}
	if ok, err := Reviewed(root, c.Tree); err != nil || !ok {
		t.Fatal("failed-run override did not approve", ok, err)
	}
	if rounds, err := s.roundsOn(s.branch()); err != nil || slices.ContainsFunc(rounds, func(r Round) bool {
		return strings.Contains(r.Override, "times out")
	}) {
		t.Fatalf("failed-run override added a review round: %v %+v", err, rounds)
	}
	// Run failed but a blocking static finding too: still refused.
	if err := s.SetStatic(1, "findings", true, StaticRan); err != nil {
		t.Fatal(err)
	}
	if err := s.Override("reason", c.Tree); err == nil || !strings.Contains(err.Error(), "static") {
		t.Fatalf("blocking finding beside failed run: %v", err)
	}
	r.Status = StatusFindings
	r.Reviewers = append(r.Reviewers, Reviewer{Error: "timeout"})
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := s.Override("reason", c.Tree); err == nil {
		t.Fatal("incomplete findings override")
	}
}
func TestBusyError(t *testing.T) {
	root, _, _ := reviewRepo(t)
	_, err := OpenStore(root)
	if !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}
func TestTimeoutAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake grandchild uses sh; Windows process tree is covered by cross-OS vet")
	}
	for _, mode := range []string{"timeout", "hang"} {
		t.Run(mode, func(t *testing.T) {
			root, c, s := reviewRepo(t)
			trace := filepath.Join(t.TempDir(), "trace")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			limit := 500 * time.Millisecond
			if mode == "hang" {
				go func() { time.Sleep(150 * time.Millisecond); cancel() }()
				limit = 5 * time.Second
			}
			o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Timeout: limit, Adapters: map[string][]string{"codex": fakeAdapter(mode, "gpt-6.10-terra", trace)}}}
			start := time.Now()
			v := Run(ctx, s, c, o)
			if v.Status != StatusFailed || time.Since(start) > 3*time.Second {
				t.Fatalf("%+v", v)
			}
			if mode == "timeout" {
				traceData, _ := os.ReadFile(trace)
				if !strings.Contains(string(traceData), "grandchild-started") {
					t.Fatal("fake did not spawn grandchild")
				}
				time.Sleep(1100 * time.Millisecond)
				if _, err := os.Stat(trace + ".survived"); !os.IsNotExist(err) {
					t.Fatal("grandchild survived")
				}
			}
		})
	}
}

func TestCancelStopsAllAdapters(t *testing.T) {
	root, capture, store := reviewRepo(t)
	trace1 := filepath.Join(t.TempDir(), "terra")
	trace2 := filepath.Join(t.TempDir(), "flash")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Flash}, Timeout: 5 * time.Second, Adapters: map[string][]string{"codex": fakeAdapter("hang", "gpt-6.10-terra", trace1), "dsh": fakeAdapter("hang", "deepseek-flash", trace2)}}}
	done := make(chan Verdict, 1)
	go func() { done <- Run(ctx, store, capture, opts) }()
	deadline := time.After(3 * time.Second)
	for {
		first, _ := os.ReadFile(trace1)
		second, _ := os.ReadFile(trace2)
		if strings.Contains(string(first), "prompt") && strings.Contains(string(second), "prompt") {
			break
		}
		select {
		case <-deadline:
			t.Fatal("both adapters did not receive prompts")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case v := <-done:
		if v.Status != StatusFailed || len(v.Reviewers) != 2 {
			t.Fatalf("%+v", v)
		}
		assertStopped(t, trace1)
		assertStopped(t, trace2)
		for _, r := range v.Reviewers {
			if !strings.Contains(r.Error, "canceled") {
				t.Fatal(r)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop adapters promptly")
	}
}

// A check can run for minutes, and the checkout may move to another branch
// after the snapshot is taken: while the hosted half's checks run, before the
// review starts, or while the reviewers run. The review's rounds are still
// those of the branch the snapshot was taken on.
func TestRoundsStayOnTheBranchTheReviewStartedOn(t *testing.T) {
	root, capture, store := reviewRepo(t)
	git := func(args ...string) {
		t.Helper()
		if _, err := gitx.Run(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	started := store.branch()
	// The other branch has an unresolved finding of its own.
	git("checkout", "-b", "other")
	if err := store.Save(findingsRecord(capture, "- [P2] Other `change.txt:1-1` point.")); err != nil {
		t.Fatal(err)
	}
	git("checkout", started)
	// review runs a held reviewer and switches to the other branch while it
	// waits, as a person does during a background check.
	review := func(mode string) Verdict {
		t.Helper()
		trace := filepath.Join(t.TempDir(), "trace")
		opts := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Timeout: 10 * time.Second, Adapters: map[string][]string{"codex": fakeAdapter(mode, "gpt-6.10-terra", trace)}}}
		done := make(chan Verdict, 1)
		go func() { done <- Run(context.Background(), store, capture, opts) }()
		for deadline := time.After(5 * time.Second); ; {
			if data, _ := os.ReadFile(trace); strings.Contains(string(data), "prompt") {
				break
			}
			select {
			case v := <-done:
				t.Fatalf("the review ended before its reviewer was prompted: %+v", v)
			case <-deadline:
				t.Fatal("the reviewer did not receive its prompt")
			case <-time.After(10 * time.Millisecond):
			}
		}
		git("checkout", "other")
		if err := os.WriteFile(trace+".release", nil, 0600); err != nil {
			t.Fatal(err)
		}
		v := <-done
		git("checkout", started)
		return v
	}
	otherKeepsItsRound := func() {
		t.Helper()
		git("checkout", "other")
		if rounds, err := store.Rounds(); err != nil || len(rounds) != 1 || rounds[0].Findings[0].Title != "Other" {
			t.Fatalf("the other branch's rounds = %+v, %v", rounds, err)
		}
		git("checkout", started)
	}

	if v := review("held-findings"); v.Status != StatusFindings {
		t.Fatalf("%+v", v)
	}
	if rounds, err := store.Rounds(); err != nil || len(rounds) != 1 || rounds[0].Findings[0].Title != "fake defect" {
		t.Fatalf("rounds of the branch the review started on = %+v, %v", rounds, err)
	}
	otherKeepsItsRound()

	// A clean review clears the rounds of the branch it captured only.
	if v := review("held"); v.Status != StatusClean {
		t.Fatalf("%+v", v)
	}
	if rounds, err := store.Rounds(); err != nil || len(rounds) != 0 {
		t.Fatalf("rounds kept after a clean review = %+v, %v", rounds, err)
	}
	otherKeepsItsRound()

	// The checkout moved before the review of the snapshot began.
	git("checkout", "other")
	opts := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, Timeout: 10 * time.Second, Adapters: map[string][]string{"codex": fakeAdapter("findings", "gpt-6.10-terra", filepath.Join(t.TempDir(), "trace"))}}}
	if v := Run(context.Background(), store, capture, opts); v.Status != StatusFindings {
		t.Fatalf("%+v", v)
	}
	git("checkout", started)
	if rounds, err := store.Rounds(); err != nil || len(rounds) != 1 || rounds[0].Findings[0].Title != "fake defect" {
		t.Fatalf("rounds of the branch the snapshot was taken on = %+v, %v", rounds, err)
	}
	otherKeepsItsRound()
}

func TestSerialInitializeParallelPrompts(t *testing.T) {
	root, capture, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	opts := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Flash}, Timeout: 3 * time.Second, Adapters: map[string][]string{"codex": fakeAdapter("barrier", "gpt-6.10-terra", trace), "dsh": fakeAdapter("barrier", "deepseek-flash", trace)}}}
	v := Run(context.Background(), store, capture, opts)
	if v.Status != StatusClean {
		t.Fatalf("%+v", v)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	events := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(events) < 6 || events[1] != "initialize" || events[3] != "initialize" || events[4] != "prompt" || events[5] != "prompt" {
		t.Fatalf("initialize/prompt order: %q", events)
	}
}

// TestNewIntentReusesAnApprovedCleanReview checks that a user message that
// changes only the intent, such as asking the agent to amend a commit message
// or squash commits, does not review a tree again that a clean review passed
// and that is still approved for push. Without the approval, or after a
// review with findings, the new intent is reviewed.
func TestNewIntentReusesAnApprovedCleanReview(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      string
		approve   bool
		wantReuse bool
	}{
		{"clean and approved", "clean", true, true},
		{"clean, not approved", "clean", false, false},
		{"findings, approved by override", "findings", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, c, s := reviewRepo(t)
			trace := filepath.Join(t.TempDir(), "trace")
			o := Options{Root: root, Intent: "add the feature", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter(tc.mode, "gpt-6.10-terra", trace)}}}
			first := Run(context.Background(), s, c, o)
			if first.Reused || first.Status == StatusFailed {
				t.Fatalf("first review: %+v", first)
			}
			if tc.approve {
				if err := MarkReviewed(root, c.Tree); err != nil {
					t.Fatal(err)
				}
			}
			o.Intent = "now squash the commits into one"
			second := Run(context.Background(), s, c, o)
			if second.Reused != tc.wantReuse || second.Status != first.Status {
				t.Fatalf("second review reused=%v status=%s, want reused=%v status=%s", second.Reused, second.Status, tc.wantReuse, first.Status)
			}
			data, _ := os.ReadFile(trace)
			runs := 2
			if tc.wantReuse {
				runs = 1
			}
			if got := strings.Count(string(data), "prompt"); got != runs {
				t.Fatalf("reviewer prompted %d times, want %d: %s", got, runs, data)
			}
		})
	}
}

// notRunIf is StaticRunFailed when failed, and StaticRan otherwise.
func notRunIf(failed bool) NotRun {
	if failed {
		return StaticRunFailed
	}
	return StaticRan
}
