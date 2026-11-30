package review

import (
	"strings"
	"testing"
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
	// The same review read back is still round 1: its own round is not an
	// earlier one.
	if again := review(first, raised); again.Convergence.Round != 1 || again.Convergence.New != 1 {
		t.Fatalf("first round again: %+v", again.Convergence)
	}
	firstID := v.Findings()[0].ID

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
	v.converge(root, rounds)
	if c := v.Convergence; c.Round != 2 || c.Overridden != 1 || c.New+c.StillOpen+c.Reraised != 0 || v.Status != StatusClean {
		t.Fatalf("overridden repeat: %+v, status %s", c, v.Status)
	}
}
