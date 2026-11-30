package review

import (
	"context"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

func TestConvergenceSortsFindingsByWhatTheyRepeat(t *testing.T) {
	root, store, commit := roundsRepo(t)
	const (
		raised   = "- [P2] Pack provenance should count as certification `code.go:3-4`\nA pack that declares complete provenance for the callable should certify the identity, so the resolver binds the selected declaration."
		reworded = "- [P2] Treat complete pack provenance as certification `code.go:5-6`\nWhen the pack declares complete provenance for the callable, the resolver should bind the selected declaration as certified."
		other    = "- [P1] Alias lookup panics on an empty pack name `code.go:30-31`\nThe alias table is indexed by the first byte of the pack name, which an empty name does not have, so the lookup panics before resolving."
		unplaced = "- [P3] Missing changelog entry\nThe change adds a policy lever token but the changelog does not mention it anywhere."
	)
	review := func(capture Capture, text string) Verdict {
		t.Helper()
		rounds, err := store.Rounds()
		if err != nil {
			t.Fatal(err)
		}
		v := findingsRecord(capture, text).Verdict
		v.Reviewers[0].Status = StatusFindings
		v.applyOverrides(nil, acceptedFindings(root, rounds, capture))
		v.Convergence = &Convergence{Round: nextRound(rounds)}
		v.converge(root, rounds)
		return v
	}
	// reuse is the review v again, as a reuse or a read back computes it.
	reuse := func(v Verdict) Verdict {
		t.Helper()
		rounds, err := store.Rounds()
		if err != nil {
			t.Fatal(err)
		}
		v.converge(root, rounds)
		return v
	}
	save := func(v Verdict) {
		t.Helper()
		if err := store.Save(Record{Verdict: v}); err != nil {
			t.Fatal(err)
		}
	}

	first := commit(numbered(40, 0))
	v := review(first, raised+"\n"+unplaced)
	if c := v.Convergence; c == nil || c.Round != 1 || c.New != 2 || c.StillOpen+c.Reraised+c.Overridden != 0 || len(c.Repeats) != 0 {
		t.Fatalf("first round: %+v", c)
	}
	save(v)
	// The same review reused is still round 1: its own round is not an
	// earlier one.
	if again := reuse(v); again.Convergence.Round != 1 || again.Convergence.New != 2 {
		t.Fatalf("first round reused: %+v", again.Convergence)
	}
	// Recounted without the rounds, as when reused on another branch, it
	// keeps what each finding repeats and drops what an override left out.
	recounted := v
	recounted.recount()
	if c := recounted.Convergence; c.Round != 1 || c.New != 2 || c.Overridden != 0 {
		t.Fatalf("recount: %+v", c)
	}
	// A review saved before Convergence gets none.
	legacy := v
	legacy.Convergence = nil
	if again := reuse(legacy); again.Convergence != nil {
		t.Fatalf("convergence for an older record: %+v", again.Convergence)
	}
	firstID := v.Findings()[0].ID
	// A fresh review of the same tree, as after the intent changed, is the
	// next round, and its repeats of the first are still open.
	if fresh := review(first, raised); fresh.Convergence.Round != 2 || fresh.Convergence.StillOpen != 1 || fresh.Convergence.New != 0 {
		t.Fatalf("fresh review of the same tree: %+v", fresh.Convergence)
	}

	// A fix elsewhere leaves the cited lines alone: the reworded point is
	// still open, the alias point is new, and the finding without lines
	// repeats by its text.
	second := commit(numbered(40, 20))
	v = review(second, reworded+"\n"+other+"\n"+unplaced)
	c := v.Convergence
	if c.Round != 2 || c.New != 1 || c.StillOpen != 2 || c.Reraised != 0 || len(c.Repeats) != 2 {
		t.Fatalf("second round: %+v", c)
	}
	if r := c.Repeats[0]; r.Round != 1 || r.Of != firstID || r.Fixed || r.ID != v.Findings()[0].ID {
		t.Fatalf("second round repeat: %+v", r)
	}
	save(v)

	// Once the cited lines change, the same point again is raised after a
	// fix, against the newest round that made it.
	third := commit(numbered(40, 5))
	v = review(third, reworded)
	c = v.Convergence
	if c.Round != 3 || c.New != 0 || c.StillOpen != 0 || c.Reraised != 1 || !c.Repeats[0].Fixed || c.Repeats[0].Round != 2 {
		t.Fatalf("third round: %+v", c)
	}
	// A different point at the same lines is new.
	v = review(third, "- [P2] Resolver ignores arity when scoping overloads `code.go:5-6`\nTwo callables of one name but different parameter counts resolve to the first declaration, whatever the call site passes.")
	if c = v.Convergence; c.New != 1 || c.Reraised+c.StillOpen != 0 {
		t.Fatalf("a distinct point: %+v", c)
	}

	// A clean review ends the loop at its round and clears the rounds; it
	// stays that round when reused.
	clean := Verdict{Status: StatusClean, Capture: third, Reviewers: []Reviewer{{Text: CleanReply}}}
	rounds, err := store.Rounds()
	if err != nil {
		t.Fatal(err)
	}
	clean.Convergence = &Convergence{Round: nextRound(rounds)}
	clean.converge(root, rounds)
	save(clean)
	if rounds, _ = store.Rounds(); len(rounds) != 0 {
		t.Fatalf("rounds after a clean review: %+v", rounds)
	}
	if again := reuse(clean); again.Convergence.Round != 3 || again.Convergence.New != 0 {
		t.Fatalf("clean review reused: %+v", again.Convergence)
	}
}

func TestConvergenceCountsOverriddenRepeats(t *testing.T) {
	root, store, commit := roundsRepo(t)
	const raised = "- [P2] Pack provenance should count as certification `code.go:3-4`\nA pack that declares complete provenance for the callable should certify the identity, so the resolver binds the selected declaration."
	first := commit(numbered(40, 0))
	if err := store.Save(findingsRecord(first, raised)); err != nil {
		t.Fatal(err)
	}
	if err := store.Override("provenance is per callable by design", first.Tree); err != nil {
		t.Fatal(err)
	}
	rounds, err := store.Rounds()
	if err != nil {
		t.Fatal(err)
	}
	second := commit(numbered(40, 20))
	v := findingsRecord(second, strings.Replace(raised, "3-4", "4-5", 1)).Verdict
	v.Reviewers[0].Status = StatusFindings
	v.applyOverrides(nil, acceptedFindings(root, rounds, second))
	v.Convergence = &Convergence{Round: nextRound(rounds)}
	v.converge(root, rounds)
	if c := v.Convergence; c.Round != 2 || c.Overridden != 1 || c.New+c.StillOpen+c.Reraised != 0 || v.Status != StatusClean {
		t.Fatalf("overridden repeat: %+v, status %s", c, v.Status)
	}
	// Recounting after an override left a finding out moves it from its
	// count to overridden.
	before := findingsRecord(second, strings.Replace(raised, "3-4", "4-5", 1)).Verdict
	before.Reviewers[0].Status = StatusFindings
	before.Convergence = &Convergence{Round: 2, New: 1}
	before.applyOverrides(nil, acceptedFindings(root, rounds, second))
	before.recount()
	if c := before.Convergence; c.New != 0 || c.Overridden != 1 || c.Round != 2 {
		t.Fatalf("recount after an override: %+v", c)
	}
}

// Every review that runs is a round of the branch, even one of an unchanged
// tree with the same findings, as after the intent changed; a reused review
// keeps its round and adds none.
func TestFreshReviewsAreRoundsAndReusedOnesAreNot(t *testing.T) {
	root, capture, store := reviewRepo(t)
	run := func(intent string) Verdict {
		t.Helper()
		o := Options{Root: root, Intent: intent, Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("findings", "gpt-6.10-terra", "")}}}
		return Run(context.Background(), store, capture, o)
	}
	for _, step := range []struct {
		intent       string
		reused       bool
		round, total int
	}{
		{"first", false, 1, 1},
		{"second", false, 2, 2},
		{"second", true, 2, 2},
		{"second", true, 2, 2},
	} {
		v := run(step.intent)
		rounds, err := store.Rounds()
		if v.Reused != step.reused || v.Convergence == nil || v.Convergence.Round != step.round || err != nil || len(rounds) != step.total {
			t.Fatalf("%+v: reused %v, %+v, rounds %d, %v", step, v.Reused, v.Convergence, len(rounds), err)
		}
		if step.round == 2 && (v.Convergence.StillOpen != 1 || v.Convergence.New != 0) {
			t.Fatalf("round 2 repeats round 1: %+v", v.Convergence)
		}
	}
	// Reused on another branch, with no rounds of its own, the review keeps
	// the convergence it had and adds no round there.
	if _, err := gitx.Run(root, "checkout", "-b", "other"); err != nil {
		t.Fatal(err)
	}
	moved, err := NewCapture(root, capture.BaseCommit, capture.Tree)
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Root: root, Intent: "second", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("findings", "gpt-6.10-terra", "")}}}
	v := Run(context.Background(), store, moved, o)
	rounds, err := store.Rounds()
	if !v.Reused || v.Convergence.Round != 2 || v.Convergence.StillOpen != 1 || err != nil || len(rounds) != 0 {
		t.Fatalf("reused on another branch: %+v, rounds %+v, %v", v.Convergence, rounds, err)
	}
}

// A fix that inserts lines inside a cited range grows the range, so the
// same point cited at the range's moved end is a repeat, not a new finding.
func TestARangeAChangeGrewStillMatches(t *testing.T) {
	root, store, commit := roundsRepo(t)
	const raised = "- [P2] Pack provenance should count as certification `code.go:%s`\nA pack that declares complete provenance for the callable should certify the identity, so the resolver binds the selected declaration."
	first := commit(numbered(200, 0))
	if err := store.Save(findingsRecord(first, strings.Replace(raised, "%s", "100-104", 1))); err != nil {
		t.Fatal(err)
	}
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 1 {
		t.Fatalf("rounds: %+v, %v", rounds, err)
	}
	lines := strings.SplitAfter(numbered(200, 0), "\n")
	grown := strings.Join(lines[:101], "") + strings.Repeat("inserted\n", 50) + strings.Join(lines[101:], "")
	second := commit(grown)
	v := findingsRecord(second, strings.Replace(raised, "%s", "151-154", 1)).Verdict
	v.Reviewers[0].Status = StatusFindings
	v.Convergence = &Convergence{Round: nextRound(rounds)}
	v.converge(root, rounds)
	if c := v.Convergence; c.Reraised != 1 || c.New != 0 {
		t.Fatalf("a repeat at a grown range: %+v", c)
	}
}

// A deletion that starts before a cited range and ends inside it moves the
// range's surviving lines to where the deletion was.
func TestARangeADeletionOverlapsStillMatches(t *testing.T) {
	root, store, commit := roundsRepo(t)
	const raised = "- [P2] Pack provenance should count as certification `code.go:%s`\nA pack that declares complete provenance for the callable should certify the identity, so the resolver binds the selected declaration."
	first := commit(numbered(200, 0))
	if err := store.Save(findingsRecord(first, strings.Replace(raised, "%s", "100-104", 1))); err != nil {
		t.Fatal(err)
	}
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 1 {
		t.Fatalf("rounds: %+v, %v", rounds, err)
	}
	lines := strings.SplitAfter(numbered(200, 0), "\n")
	// Delete old lines 50-103: old line 104 is now line 50.
	second := commit(strings.Join(lines[:49], "") + strings.Join(lines[103:], ""))
	v := findingsRecord(second, strings.Replace(raised, "%s", "50-50", 1)).Verdict
	v.Reviewers[0].Status = StatusFindings
	v.Convergence = &Convergence{Round: nextRound(rounds)}
	v.converge(root, rounds)
	if c := v.Convergence; c.Reraised != 1 || c.New != 0 {
		t.Fatalf("a repeat after an overlapping deletion: %+v", c)
	}
}
