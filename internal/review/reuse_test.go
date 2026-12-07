package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// reusable is a finished review with two findings, one by each reviewer, and
// what it takes to check the same change again.
type reusable struct {
	root    string
	capture Capture
	store   *Store
	opts    Options
	trace   string
	ids     []string
}

func reviewWithTwoFindings(t *testing.T) *reusable {
	t.Helper()
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	r := &reusable{root: root, capture: c, store: s, trace: trace, opts: Options{Root: root, Intent: "add the feature", Settings: Settings{Reviewers: []Family{Terra, Flash}, Adapters: map[string][]string{
		"codex": fakeAdapter("release-race", "gpt-6.10-terra", trace),
		"dsh":   fakeAdapter("findings", "deepseek-flash", trace),
	}}}}
	v := r.run()
	if v.Status != StatusFindings || len(v.Findings()) != 2 {
		t.Fatalf("first review: %+v", v)
	}
	for _, f := range v.Findings() {
		r.ids = append(r.ids, f.ID)
	}
	return r
}

func (r *reusable) run() Verdict { return Run(context.Background(), r.store, r.capture, r.opts) }

func (r *reusable) override(t *testing.T, id string) {
	t.Helper()
	if _, _, err := OverrideFinding(r.root, id, "it does not hold", ""); err != nil {
		t.Fatal(err)
	}
}

// prompts counts the reviewers started so far.
func (r *reusable) prompts(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(r.trace)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "prompt")
}

// bumpRevision stands for an upgrade to a release that changed the review.
func bumpRevision(t *testing.T) {
	t.Helper()
	before := reviewRevision
	t.Cleanup(func() { reviewRevision = before })
	reviewRevision++
}

// TestNewFindingOverrideReusesTheReviewUnderANewIntent checks that the check
// after `slopcop override <rv-id>` reuses the review even when the user said
// something since, and that this holds for that check only.
func TestNewFindingOverrideReusesTheReviewUnderANewIntent(t *testing.T) {
	r := reviewWithTwoFindings(t)
	r.override(t, r.ids[0])
	r.opts.Intent = "defer that one"
	v := r.run()
	if !v.Reused || v.Status != StatusFindings || len(v.Findings()) != 1 || len(v.Overridden) != 1 || v.Overridden[0].OverrideID != r.ids[0] {
		t.Fatalf("after the first override: %+v", v)
	}
	r.override(t, r.ids[1])
	r.opts.Intent = "and that one too"
	v = r.run()
	if !v.Reused || v.Status != StatusClean || len(v.Findings()) != 0 || len(v.Overridden) != 2 {
		t.Fatalf("after the second override: %+v", v)
	}
	if got := r.prompts(t); got != 2 {
		t.Fatalf("reviewers prompted %d times, want 2", got)
	}
	// The same intent again still matches.
	if v = r.run(); !v.Reused {
		t.Fatalf("same intent: %+v", v)
	}
	// No override is new to the saved review now, so a new intent reviews.
	r.opts.Intent = "something else"
	if v = r.run(); v.Reused || r.prompts(t) != 4 {
		t.Fatalf("a new intent without a new override: %+v", v)
	}
}

// TestOverrideTheReviewersHeedIsNotListedAsOverridden checks what a check
// that reviews again after `slopcop override <rv-id>` reports: the reviewers
// are shown the override, and when they heed it and leave the finding out,
// nothing was reported for review.overridden to list. Only a reused review, or
// a reviewer that reports the point anyway, lists it there.
func TestOverrideTheReviewersHeedIsNotListedAsOverridden(t *testing.T) {
	r := reviewWithTwoFindings(t)
	r.override(t, r.ids[0])
	r.override(t, r.ids[1])
	// Reviewers that leave the overridden findings out, as told: a changed
	// reviewer command also keeps the saved review from being reused.
	r.opts.Settings.Adapters = map[string][]string{
		"codex": fakeAdapter("clean", "gpt-6.10-terra", r.trace),
		"dsh":   fakeAdapter("clean", "deepseek-flash", r.trace),
	}
	v := r.run()
	if v.Reused || v.Status != StatusClean || len(v.Findings()) != 0 {
		t.Fatalf("review again: %+v", v)
	}
	if len(v.Overridden) != 0 {
		t.Fatalf("nothing was reported to leave out, yet overridden lists %+v", v.Overridden)
	}
	for _, id := range r.ids {
		if !slices.Contains(v.PromptOverrides, id) {
			t.Fatalf("reviewers were not shown override %s: %v", id, v.PromptOverrides)
		}
	}
}

// TestNewFindingOverrideStillRerunsAChangedReview checks what a new finding
// override does not carry a saved review across.
func TestNewFindingOverrideStillRerunsAChangedReview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, r *reusable)
	}{
		{"bumped review revision", func(t *testing.T, _ *reusable) { bumpRevision(t) }},
		{"changed content", func(t *testing.T, r *reusable) {
			if err := os.WriteFile(filepath.Join(r.root, "change.txt"), []byte("changed again"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := gitx.Run(r.root, "add", "change.txt"); err != nil {
				t.Fatal(err)
			}
			tree, err := gitx.Run(r.root, "write-tree")
			if err != nil {
				t.Fatal(err)
			}
			if r.capture, err = NewCapture(r.root, r.capture.BaseCommit, tree); err != nil {
				t.Fatal(err)
			}
		}},
		{"changed reviewer command", func(_ *testing.T, r *reusable) {
			r.opts.Settings.Adapters["dsh"] = fakeAdapter("clean", "deepseek-flash", r.trace)
		}},
		{"changed reviewers", func(_ *testing.T, r *reusable) { r.opts.Settings.Reviewers = []Family{Terra} }},
		{"undone override the reviewers were told about", func(t *testing.T, r *reusable) {
			// A fresh review is told of the first override; then a second
			// one is new to it, and the first is undone.
			r.override(t, r.ids[0])
			if v := r.run(); !v.Reused {
				t.Fatalf("reuse: %+v", v)
			}
			r.opts.Intent = "review once more"
			if v := r.run(); v.Reused || len(v.PromptOverrides) != 1 {
				t.Fatalf("told: %+v", v)
			}
			r.override(t, r.ids[1])
			if _, found, err := UndoFindingOverride(r.root, r.ids[0]); err != nil || !found {
				t.Fatalf("undo: %v %v", found, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := reviewWithTwoFindings(t)
			if tc.name != "undone override the reviewers were told about" {
				r.override(t, r.ids[0])
			}
			tc.change(t, r)
			r.opts.Intent = "defer that one"
			before := r.prompts(t)
			if v := r.run(); v.Reused || r.prompts(t) == before {
				t.Fatalf("reused: %+v", v)
			}
		})
	}
}

// TestOverrideOfAnotherFindingDoesNotReuseTheReview checks that an override
// that leaves nothing out of the saved review does not carry it across a new
// intent.
func TestOverrideOfAnotherFindingDoesNotReuseTheReview(t *testing.T) {
	root, c, s := reviewRepo(t)
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("findings", "gpt-6.10-terra", "")}}}
	earlier := Run(context.Background(), s, c, o)
	if len(earlier.Findings()) != 1 {
		t.Fatalf("%+v", earlier)
	}
	o.Settings.Adapters["codex"] = fakeAdapter("release-race", "gpt-6.10-terra", "")
	if v := Run(context.Background(), s, c, o); v.Reused || v.Status != StatusFindings {
		t.Fatalf("%+v", v)
	}
	if _, _, err := OverrideFinding(root, earlier.Findings()[0].ID, "it does not hold", ""); err != nil {
		t.Fatal(err)
	}
	o.Intent = "another request"
	if v := Run(context.Background(), s, c, o); v.Reused {
		t.Fatalf("reused: %+v", v)
	}
}

// TestBumpedReviewRevisionRunsTheReviewAgain checks that a release that
// changes the review reviews unchanged content again, whether the saved review
// had findings or approved the tree.
func TestBumpedReviewRevisionRunsTheReviewAgain(t *testing.T) {
	for _, tc := range []struct{ name, mode, intent string }{
		{"findings, same intent", "findings", "request"},
		{"approved tree, same intent", "clean", "request"},
		{"approved tree, new intent", "clean", "squash the commits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, c, s := reviewRepo(t)
			o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter(tc.mode, "gpt-6.10-terra", "")}}}
			first := Run(context.Background(), s, c, o)
			if first.Reused || first.Status == StatusFailed {
				t.Fatalf("%+v", first)
			}
			if first.Status == StatusClean {
				if err := MarkReviewed(root, c.Tree); err != nil {
					t.Fatal(err)
				}
			}
			o.Intent = tc.intent
			if v := Run(context.Background(), s, c, o); !v.Reused {
				t.Fatalf("same revision: %+v", v)
			}
			bumpRevision(t)
			if v := Run(context.Background(), s, c, o); v.Reused {
				t.Fatalf("bumped revision: %+v", v)
			}
		})
	}
}

// TestStartingIsCalledOnlyBeforeReviewersStart checks that Run calls Starting
// once before it starts the first reviewer, and not when it reuses the saved
// review or ends with no reviewer to start.
func TestStartingIsCalledOnlyBeforeReviewersStart(t *testing.T) {
	r := reviewWithTwoFindings(t)
	// Another intent is another review, so the reviewers run again.
	r.opts.Intent = "add the feature differently"
	calls, promptedBefore := 0, 0
	r.opts.Starting = func() {
		calls++
		promptedBefore = r.prompts(t)
	}
	if v := r.run(); v.Reused || v.Status != StatusFindings {
		t.Fatalf("a review under a new intent: %+v", v)
	}
	// The helper's first review prompted both reviewers, and this one had
	// prompted neither of its own when Starting was called.
	if calls != 1 || promptedBefore != 2 || r.prompts(t) != 4 {
		t.Fatalf("Starting was called %d times with %d reviewers prompted before it and %d after, want 1, 2 and 4", calls, promptedBefore, r.prompts(t))
	}
	if v := r.run(); !v.Reused {
		t.Fatalf("the same review again was not reused: %+v", v)
	}
	if calls != 1 || r.prompts(t) != 4 {
		t.Fatalf("a reused review called Starting: %d calls, %d reviewers prompted", calls, r.prompts(t))
	}
	r.opts.Settings.Reviewers = nil
	if v := r.run(); v.Status != StatusFailed || calls != 1 {
		t.Fatalf("a review with no reviewers: %d calls of Starting, %+v", calls, v)
	}
}
