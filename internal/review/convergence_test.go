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
	// So is one read back from a record from before Convergence.
	legacy := v
	legacy.Convergence = nil
	if again := reuse(legacy); again.Convergence.Round != 1 || again.Convergence.New != 2 {
		t.Fatalf("first round from an older record: %+v", again.Convergence)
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
}

func TestAFreshReviewWithTheSameFindingsIsARoundOfItsOwn(t *testing.T) {
	_, store, commit := roundsRepo(t)
	const raised = "- [P2] Pack provenance should count as certification `code.go:3-4`\nA pack that declares complete provenance for the callable should certify the identity, so the resolver binds the selected declaration."
	first := commit(numbered(40, 0))
	record := func(round int) Record {
		r := findingsRecord(first, raised)
		r.Convergence = &Convergence{Round: round}
		return r
	}
	for _, step := range []struct {
		round, want int
	}{
		{1, 1}, // the first review
		{1, 1}, // reused: still that round
		{2, 2}, // fresh, as after the intent changed: the next round
		{2, 2}, // reused again
	} {
		if err := store.Save(record(step.round)); err != nil {
			t.Fatal(err)
		}
		rounds, err := store.Rounds()
		if err != nil || len(rounds) != step.want || rounds[len(rounds)-1].Number != step.round {
			t.Fatalf("after round %d: %+v, %v", step.round, rounds, err)
		}
	}
	// A record from before Convergence with the same tree and findings is
	// the newest round.
	if err := store.Save(findingsRecord(first, raised)); err != nil {
		t.Fatal(err)
	}
	if rounds, _ := store.Rounds(); len(rounds) != 2 {
		t.Fatalf("legacy record: %+v", rounds)
	}
}

// A review is reused on another branch with the same tree, since the reuse
// key leaves the branch out, but its round is the branch it ran on's: on the
// other branch it is that branch's first round, and stays so when reused
// again.
func TestAReviewReusedOnAnotherBranchIsPlacedInThatBranchsRounds(t *testing.T) {
	root, capture, store := reviewRepo(t)
	run := func(c Capture, intent string) Verdict {
		t.Helper()
		o := Options{Root: root, Intent: intent, Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("findings", "gpt-6.10-terra", "")}}}
		return Run(context.Background(), store, c, o)
	}
	if v := run(capture, "first"); v.Convergence == nil || v.Convergence.Round != 1 {
		t.Fatalf("first review: %+v", v.Convergence)
	}
	// A fresh review of the same tree is the next round.
	if v := run(capture, "second"); v.Reused || v.Convergence.Round != 2 || v.Convergence.StillOpen != 1 {
		t.Fatalf("second review: %+v", v.Convergence)
	}
	if _, err := gitx.Run(root, "checkout", "-b", "other"); err != nil {
		t.Fatal(err)
	}
	moved, err := NewCapture(root, capture.BaseCommit, capture.Tree)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		v := run(moved, "second")
		rounds, err := store.Rounds()
		if !v.Reused || v.Convergence.Round != 1 || err != nil || len(rounds) != 1 || rounds[0].Number != 1 {
			t.Fatalf("reused on another branch: %+v, rounds %+v, %v", v.Convergence, rounds, err)
		}
	}
	// Back on the first branch, the review is its round 2 again, and adds
	// no round.
	if _, err = gitx.Run(root, "checkout", "-"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		v := run(capture, "second")
		rounds, err := store.Rounds()
		if !v.Reused || v.Convergence.Round != 2 || err != nil || len(rounds) != 2 {
			t.Fatalf("reused back on the first branch: %+v, rounds %+v, %v", v.Convergence, rounds, err)
		}
	}
}

// An override's reason goes on the round of the review it accepts: a round
// of another branch with the same tree and number is not that review's.
func TestAnOverrideReasonStaysOnItsOwnBranchsRound(t *testing.T) {
	_, store, commit := roundsRepo(t)
	const (
		mine   = "- [P2] Pack provenance should count as certification `code.go:3-4`\nA pack that declares complete provenance for the callable should certify the identity."
		theirs = "- [P2] Alias lookup panics on an empty pack name `code.go:30-31`\nThe alias table is indexed by the first byte of the pack name."
	)
	first := commit(numbered(40, 0))
	record := func(text string) Record {
		r := findingsRecord(first, text)
		r.Convergence = &Convergence{Round: 1}
		return r
	}
	// This branch's round 1 has a finding of its own.
	if err := store.Save(record(theirs)); err != nil {
		t.Fatal(err)
	}
	// The review overridden ran on another branch, with another finding at
	// round 1 of the same tree.
	accepted := record(mine)
	accepted.Capture.Branch = "elsewhere"
	if err := store.overrideRound(accepted, "by design"); err != nil {
		t.Fatal(err)
	}
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 2 || rounds[0].Override != "" ||
		rounds[1].Override != "by design" || !strings.Contains(rounds[1].Findings[0].Title, "provenance") {
		t.Fatalf("rounds: %+v, %v", rounds, err)
	}
}

// A review reused on another branch takes none of that branch's rounds for
// its own unless they are of the same tree and findings, so an override
// reason given there never covers its findings.
func TestAReviewReusedOnAnotherBranchTakesNoRoundOfOtherFindings(t *testing.T) {
	_, store, commit := roundsRepo(t)
	const (
		accepted = "- [P2] Pack provenance should count as certification `code.go:3-4`\nA pack that declares complete provenance for the callable should certify the identity."
		other    = "- [P2] Alias lookup panics on an empty pack name `code.go:30-31`\nThe alias table is indexed by the first byte of the pack name."
	)
	tree := commit(numbered(40, 0))
	branch := store.branch()
	// This branch's round 1 of the tree, accepted with a reason.
	if err := store.Save(findingsRecord(tree, accepted)); err != nil {
		t.Fatal(err)
	}
	if err := store.Override("by design", tree.Tree); err != nil {
		t.Fatal(err)
	}
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 1 {
		t.Fatalf("rounds: %+v, %v", rounds, err)
	}
	reused := func(text string) Record {
		t.Helper()
		r := findingsRecord(tree, text)
		r.Reviewers[0].Status = StatusFindings
		r.Capture.Branch = "elsewhere"
		r.Convergence = &Convergence{Round: 1}
		r.Reused = true
		store.placeOn(&r.Verdict, "elsewhere", branch, rounds)
		return r
	}
	// Another finding of the same tree is this branch's next round.
	r := reused(other)
	if r.Capture.Branch != branch || r.Convergence.Round != 2 {
		t.Fatalf("placed: branch %q, %+v", r.Capture.Branch, r.Convergence)
	}
	if err = store.Save(r); err != nil {
		t.Fatal(err)
	}
	after, err := store.Rounds()
	if err != nil || len(after) != 2 || after[0].Override != "by design" || !strings.Contains(after[0].Findings[0].Title, "provenance") ||
		after[1].Override != "" || !strings.Contains(after[1].Findings[0].Title, "Alias") {
		t.Fatalf("rounds after reuse: %+v, %v", after, err)
	}
	// The same findings are that round again.
	if r = reused(accepted); r.Convergence.Round != 1 {
		t.Fatalf("placed with the same findings: %+v", r.Convergence)
	}
	// A review of the branch it ran on keeps its round.
	same := findingsRecord(tree, other)
	same.Convergence = &Convergence{Round: 7}
	if store.placeOn(&same.Verdict, branch, branch, rounds); same.Convergence.Round != 7 {
		t.Fatalf("placed on its own branch: %+v", same.Convergence)
	}
}

// A review that is already a round leaves that round's findings, and the
// reason given for them, as they are.
func TestARoundsFindingsAreNeverReplaced(t *testing.T) {
	_, store, commit := roundsRepo(t)
	tree := commit(numbered(40, 0))
	first := findingsRecord(tree, "- [P2] One `code.go:3-4`\nFirst point.\n- [P2] Two `code.go:9-9`\nSecond point.")
	first.Convergence = &Convergence{Round: 1}
	if err := store.Save(first); err != nil {
		t.Fatal(err)
	}
	shorter := findingsRecord(tree, "- [P2] One `code.go:3-4`\nFirst point.")
	shorter.Convergence = &Convergence{Round: 1}
	if err := store.Save(shorter); err != nil {
		t.Fatal(err)
	}
	if rounds, err := store.Rounds(); err != nil || len(rounds) != 1 || len(rounds[0].Findings) != 2 {
		t.Fatalf("rounds: %+v, %v", rounds, err)
	}
}

// A review reused from another branch as an older round of this one is that
// round: saving it adds none, however often it is reused, and an override
// puts its reason there.
func TestAReviewPlacedAsAnOlderRoundAddsNone(t *testing.T) {
	_, store, commit := roundsRepo(t)
	const (
		x = "- [P2] Pack provenance should count as certification `code.go:3-4`\nA pack that declares complete provenance for the callable should certify the identity."
		y = "- [P2] Alias lookup panics on an empty pack name `code.go:30-31`\nThe alias table is indexed by the first byte of the pack name."
	)
	tree := commit(numbered(40, 0))
	branch := store.branch()
	for i, text := range []string{x, y} {
		r := findingsRecord(tree, text)
		r.Convergence = &Convergence{Round: i + 1}
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 2 {
		t.Fatalf("rounds: %+v, %v", rounds, err)
	}
	r := findingsRecord(tree, x)
	r.Reviewers[0].Status = StatusFindings
	r.Capture.Branch = "elsewhere"
	r.Convergence = &Convergence{Round: 5}
	store.placeOn(&r.Verdict, "elsewhere", branch, rounds)
	if r.Convergence.Round != 1 {
		t.Fatalf("placed: %+v", r.Convergence)
	}
	for range 2 {
		if err = store.Save(r); err != nil {
			t.Fatal(err)
		}
		if rounds, err = store.Rounds(); err != nil || len(rounds) != 2 {
			t.Fatalf("rounds after reuse: %+v, %v", rounds, err)
		}
	}
	if err = store.overrideRound(r, "by design"); err != nil {
		t.Fatal(err)
	}
	if rounds, err = store.Rounds(); err != nil || len(rounds) != 2 || rounds[0].Override != "by design" || rounds[1].Override != "" {
		t.Fatalf("rounds after the override: %+v, %v", rounds, err)
	}
}
