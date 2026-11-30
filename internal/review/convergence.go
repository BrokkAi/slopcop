package review

import "reflect"

// A fix-and-check loop on one change converges when each round raises fewer
// new points, and churns when reviewers keep finding new objections to the
// same lines or raise again what the author already fixed. Convergence says
// which, from the branch's round ledger, so an agent can tell.

// Convergence places a review in the rounds of its branch since the last
// clean review, and sorts its findings by what they repeat.
type Convergence struct {
	// Round is this review's round on its branch: the round after the
	// newest one on record, as the reviewers' prompt numbers them. A clean
	// review closes the loop at its round and clears the rounds, so the next
	// review is round 1 again, unless a round whose override still holds was
	// kept; then the numbering goes on from it.
	Round int `json:"round"`
	// New counts the findings that repeat no earlier round's finding.
	New int `json:"new"`
	// StillOpen counts the findings that repeat an earlier round's finding
	// whose cited lines are unchanged: a point the author has not acted on.
	StillOpen int `json:"stillOpen"`
	// Reraised counts the findings that repeat an earlier round's finding
	// whose cited lines changed since: a point the author already acted on.
	// Read each: either the fix missed or the reviewers are churning.
	Reraised int `json:"reraised"`
	// Overridden counts the findings left out because they repeat a finding
	// the author overrode; Verdict.Overridden lists them.
	Overridden int `json:"overridden"`
	// Repeats lists the StillOpen and Reraised findings, each with the
	// earlier finding it repeats.
	Repeats []RepeatedFinding `json:"repeats,omitempty"`
}

// RepeatedFinding is a reported finding that repeats an earlier round's.
type RepeatedFinding struct {
	// ID is the reported finding's id.
	ID string `json:"id"`
	// Round and Of name the earlier round and the id of its finding.
	Round int    `json:"round"`
	Of    string `json:"of"`
	// Fixed is set when the earlier finding's cited lines changed since its
	// round, so the finding counts as Reraised.
	Fixed bool `json:"fixed,omitempty"`
}

// converge sets v.Convergence from the branch's rounds. A review that runs
// is set to nextRound before it, and keeps that round when it is reused or
// read back: the earlier rounds are those numbered before it,
// even once a clean review has cleared them or it was recorded as a round of
// its own. A record from before Convergence counts a round of its own tree
// as itself. A finding repeats an earlier one when it is in the same file,
// within nearLines of where the earlier one's lines are now, and makes the
// same point as samePoint judges; the newest such round counts. A finding
// without lines repeats one only with the same text.
func (v *Verdict) converge(root string, rounds []Round) {
	c := &Convergence{Overridden: len(v.Overridden)}
	if v.Convergence != nil {
		c.Round = v.Convergence.Round
	} else {
		for _, r := range rounds {
			if sameTree(r.Capture, v.Capture) {
				c.Round = r.Number
			}
		}
	}
	if c.Round == 0 {
		c.Round = nextRound(rounds)
	}
	var earlier []Round
	for _, r := range rounds {
		if r.Number < c.Round {
			earlier = append(earlier, r)
		}
	}
	findings := v.Findings()
	var placed [][]acceptedFinding
	for i := len(earlier) - 1; i >= 0 && len(findings) > 0; i-- {
		placed = append(placed, placedIn(root, earlier[i], v.Capture))
	}
	for _, f := range findings {
		repeat, found := repeatOf(earlier, placed, f)
		switch {
		case !found:
			c.New++
		case repeat.Fixed:
			c.Reraised++
		default:
			c.StillOpen++
		}
		if found {
			c.Repeats = append(c.Repeats, repeat)
		}
	}
	v.Convergence = c
}

// placeOn makes a reused review v, which ran on branch from, a review of
// branch, whose rounds are rounds. The reuse key leaves the branch out, and a
// round is its branch's: on another branch, v is that branch's round of the
// same tree and findings when it has one, and otherwise its next round, so
// no round of that branch, or its override reason, is taken for v's.
func (s *Store) placeOn(v *Verdict, from, branch string, rounds []Round) {
	if from == branch {
		return
	}
	v.Capture.Branch = branch
	v.Convergence = &Convergence{Round: nextRound(rounds)}
	findings := s.recordFindings(Record{Verdict: *v})
	for _, r := range rounds {
		if len(findings) > 0 && sameTree(r.Capture, v.Capture) && reflect.DeepEqual(r.Findings, findings) {
			v.Convergence.Round = r.Number
		}
	}
}

// nextRound is the number of a review that runs after rounds.
func nextRound(rounds []Round) int {
	if n := len(rounds); n > 0 {
		return rounds[n-1].Number + 1
	}
	return 1
}

// repeatOf finds the earlier finding f repeats. placed holds placedIn for
// each of earlier's rounds, newest first.
func repeatOf(earlier []Round, placed [][]acceptedFinding, f Finding) (RepeatedFinding, bool) {
	if f.Malformed {
		return RepeatedFinding{}, false
	}
	if f.StartLine == nil || f.EndLine == nil {
		text := findingID(f, 0)
		for i := len(earlier) - 1; i >= 0; i-- {
			for _, e := range earlier[i].Findings {
				if findingID(e, 0) == text {
					return RepeatedFinding{ID: f.ID, Round: earlier[i].Number, Of: e.ID}, true
				}
			}
		}
		return RepeatedFinding{}, false
	}
	for _, round := range placed {
		var best *acceptedFinding
		bestScore := 0.0
		for i, p := range round {
			if !samePath(p.finding.Path, f.Path) || !nearEachOther(p.now, f) {
				continue
			}
			if how, score := samePoint(p.finding, f); how != "" && score > bestScore {
				best, bestScore = &round[i], score
			}
		}
		if best != nil {
			return RepeatedFinding{ID: f.ID, Round: best.round, Of: best.finding.ID, Fixed: best.changed}, true
		}
	}
	return RepeatedFinding{}, false
}
