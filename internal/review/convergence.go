package review

// A fix-and-check loop on one change converges when each round raises fewer
// new points, and churns when reviewers keep finding new objections to the
// same lines or raise again what the author already fixed. Convergence says
// which, from the branch's round ledger, so an agent can tell.

// Convergence places a review in the rounds of its branch since the last
// clean review, and sorts its findings by what they repeat.
type Convergence struct {
	// Round is this review's round on the branch it ran on: the round after
	// the newest one on record when it ran, as the reviewers' prompt numbers
	// them. A reused review keeps its round and adds none. A clean review
	// closes the loop and clears the rounds, so the next review is round 1
	// again, unless a round whose override still holds was kept; then the
	// numbering goes on from it.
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
	// ID and Reviewer name the reported finding: two reviewers can report
	// the same text, which has one id.
	ID       string `json:"id"`
	Reviewer string `json:"reviewer"`
	// Round and Of name the earlier round and the id of its finding.
	Round int    `json:"round"`
	Of    string `json:"of"`
	// Fixed is set when the earlier finding's cited lines changed since its
	// round, so the finding counts as Reraised.
	Fixed bool `json:"fixed,omitempty"`
}

// converge sorts v's findings by what they repeat, at the round
// v.Convergence already names: the round a review was given when it ran,
// which a reuse or read back keeps, comparing it with the rounds numbered
// before it. A review saved before Convergence has none, and gets none. A
// finding repeats an earlier one when it is in the same file, within
// nearLines of where the earlier one's lines are now, and makes the same
// point as samePoint judges; the newest such round counts. A finding without
// lines repeats one only with the same text.
func (v *Verdict) converge(root string, rounds []Round) {
	if v.Convergence == nil {
		return
	}
	c := &Convergence{Round: v.Convergence.Round, Overridden: len(v.Overridden)}
	var earlier []Round
	for _, r := range rounds {
		if r.Number < c.Round {
			earlier = append(earlier, r)
		}
	}
	groups := v.openGroups()
	var placed [][]acceptedFinding
	for i := len(earlier) - 1; i >= 0 && len(groups) > 0; i-- {
		placed = append(placed, placedIn(root, earlier[i], v.Capture))
	}
	for _, group := range groups {
		repeat, found := groupRepeat(group, func(f Finding) (RepeatedFinding, bool) { return repeatOf(earlier, placed, f) })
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

// recount counts v's findings again by what Convergence says each repeats,
// without comparing them with any rounds: an override may have left some
// out since.
func (v *Verdict) recount() {
	if v.Convergence == nil {
		return
	}
	c := &Convergence{Round: v.Convergence.Round, Overridden: len(v.Overridden)}
	for _, group := range v.openGroups() {
		// A saved review's repeats may name any reviewer's finding of a
		// group, as one saved before findings were merged does.
		r, found := groupRepeat(group, v.Convergence.RepeatOf)
		switch {
		case !found:
			c.New++
		case r.Fixed:
			c.Reraised++
		default:
			c.StillOpen++
		}
		if found {
			c.Repeats = append(c.Repeats, r)
		}
	}
	v.Convergence = c
}

// groupRepeat is the repeat a group's merged finding is, from what repeatOf
// says of each reviewer's finding in it: the newest round any repeats, and,
// when several repeat that round, reraised, as a repeat of the finding whose
// lines changed since, if any did: the author acted on the point. It is named by
// the merged finding's id and reviewer, so it counts once.
func groupRepeat(group []Finding, repeatOf func(Finding) (RepeatedFinding, bool)) (RepeatedFinding, bool) {
	var repeat RepeatedFinding
	found := false
	for _, f := range group {
		r, ok := repeatOf(f)
		switch {
		case !ok:
		case !found || r.Round > repeat.Round:
			repeat, found = r, true
		case r.Round == repeat.Round && r.Fixed && !repeat.Fixed:
			// Of then names the finding whose lines changed.
			repeat = r
		}
	}
	merged := mergeGroup(group)
	repeat.ID, repeat.Reviewer = merged.ID, merged.Reviewer
	return repeat, found
}

// RepeatOf returns the repeat that is reported finding f, if f is one.
func (c *Convergence) RepeatOf(f Finding) (RepeatedFinding, bool) {
	if c == nil {
		return RepeatedFinding{}, false
	}
	for _, r := range c.Repeats {
		if r.ID == f.ID && r.Reviewer == f.Reviewer {
			return r, true
		}
	}
	return RepeatedFinding{}, false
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
					return RepeatedFinding{ID: f.ID, Reviewer: f.Reviewer, Round: earlier[i].Number, Of: e.ID}, true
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
			return RepeatedFinding{ID: f.ID, Reviewer: f.Reviewer, Round: best.round, Of: best.finding.ID, Fixed: best.changed}, true
		}
	}
	return RepeatedFinding{}, false
}
