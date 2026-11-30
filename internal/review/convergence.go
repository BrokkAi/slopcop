package review

// A fix-and-check loop on one change converges when each round raises fewer
// new points, and churns when reviewers keep finding new objections to the
// same lines or raise again what the author already fixed. Convergence says
// which, from the branch's round ledger, so an agent can tell.

// Convergence places a review in the rounds of its branch since the last
// clean review, and sorts its findings by what they repeat.
type Convergence struct {
	// Round is this review's round: 1 for the first review since the last
	// clean one. A clean review closes the loop at its round; the next
	// review is round 1 again.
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

// converge sets v.Convergence from the branch's rounds. A round of the
// verdict's own tree is this review, recorded when it was saved, and is not
// an earlier round. A finding repeats an earlier one when it is in the same
// file, within nearLines of where the earlier one's lines are now, and makes
// the same point as samePoint judges; the newest such round counts. A
// finding without lines repeats one only with the same text.
func (v *Verdict) converge(root string, rounds []Round) {
	c := &Convergence{Round: 1, Overridden: len(v.Overridden)}
	var earlier []Round
	for _, r := range rounds {
		if sameTree(r.Capture, v.Capture) {
			c.Round = r.Number
			continue
		}
		earlier = append(earlier, r)
		c.Round = r.Number + 1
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
