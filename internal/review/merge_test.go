package review

import (
	"slices"
	"strings"
	"testing"
)

// sameRace is releaseRace as another reviewer put it, at lines that overlap
// releaseRace's and with a more urgent priority.
var sameRace = strings.NewReplacer("[P2]", "[P1]", "setup.sh:44-45", "setup.sh:41-45").Replace(releaseRaceReworded)

// reviewOf is a review whose reviewers replied texts, in order.
func reviewOf(names []string, texts ...string) Verdict {
	v := Verdict{Status: StatusFindings}
	for i, text := range texts {
		v.Reviewers = append(v.Reviewers, Reviewer{Name: names[i], Status: StatusFindings, Text: text})
	}
	return v
}

func TestReviewersMakingTheSamePointGiveOneFinding(t *testing.T) {
	first := parsedOne(t, "1-terra", releaseRace)
	v := reviewOf([]string{"1-terra", "2-sol"}, releaseRace, sameRace)
	findings := v.Findings()
	if len(findings) != 1 {
		t.Fatalf("findings = %s", describe(findings))
	}
	f := findings[0]
	if f.ID != first.ID || f.Reviewer != "1-terra" || !slices.Equal(f.Reviewers, []string{"1-terra", "2-sol"}) || f.Title != first.Title {
		t.Fatalf("merged = %+v", f)
	}
	if f.Priority != "P1" {
		t.Fatalf("merged priority = %q, want the more urgent P1", f.Priority)
	}
	// The more urgent priority wins whichever reviewer gave it.
	urgentFirst := strings.Replace(releaseRace, "[P2]", "[P0]", 1)
	if got := reviewOf([]string{"1-terra", "2-sol"}, urgentFirst, sameRace).Findings(); len(got) != 1 || got[0].Priority != "P0" {
		t.Fatalf("findings = %+v", got)
	}
	for _, test := range []struct {
		a, b string
		want bool
	}{{"P0", "P1", true}, {"P1", "P0", false}, {"P2", "P2", false}, {"P3", "", true}, {"", "P3", false}} {
		if got := moreUrgent(test.a, test.b); got != test.want {
			t.Errorf("moreUrgent(%q, %q) = %v", test.a, test.b, got)
		}
	}
}

func TestOnlyTheSamePointAtTheSamePlaceIsMerged(t *testing.T) {
	for _, test := range []struct {
		name   string
		names  []string
		texts  []string
		merged bool
	}{
		{"same point by two reviewers", []string{"1-terra", "2-sol"}, []string{releaseRace, sameRace}, true},
		{"same reviewer twice", []string{"1-terra"}, []string{releaseRace + "\n" + sameRace}, false},
		{"another file", []string{"1-terra", "2-sol"}, []string{releaseRace, strings.ReplaceAll(sameRace, "setup.sh", "install.sh")}, false},
		// Within nearLines, so an override would cover it, but the ranges do
		// not overlap: one review's findings must share lines to merge.
		{"disjoint ranges", []string{"1-terra", "2-sol"}, []string{releaseRace, releaseRaceReworded}, false},
		{"another point at the same lines", []string{"1-terra", "2-sol"}, []string{releaseRace, strings.Replace(unrelated, "setup.sh:43", "setup.sh:41", 1)}, false},
		{"no lines", []string{"1-terra", "2-sol"}, []string{
			strings.Replace(releaseRace, "`setup.sh:40-42`", "`setup.sh`", 1),
			strings.Replace(sameRace, "`setup.sh:41-45`", "`setup.sh`", 1),
		}, false},
		{"malformed", []string{"1-terra", "2-sol"}, []string{"Looks wrong to me.", "Looks wrong to me."}, false},
	} {
		findings := reviewOf(test.names, test.texts...).Findings()
		if test.merged != (len(findings) == 1) {
			t.Errorf("%s: findings = %s", test.name, describe(findings))
		}
		for _, f := range findings {
			if !test.merged && len(f.Reviewers) > 0 {
				t.Errorf("%s: %+v lists reviewers", test.name, f)
			}
		}
	}
}

func TestAGroupHoldsOneFindingPerReviewer(t *testing.T) {
	// The second reviewer makes the point twice; only one joins the first
	// reviewer's finding.
	again := strings.Replace(sameRace, "setup.sh:41-45", "setup.sh:40-41", 1)
	v := reviewOf([]string{"1-terra", "2-sol"}, releaseRace, sameRace+"\n"+again)
	findings := v.Findings()
	if len(findings) != 2 {
		t.Fatalf("findings = %s", describe(findings))
	}
	if !slices.Equal(findings[0].Reviewers, []string{"1-terra", "2-sol"}) || findings[1].Reviewer != "2-sol" || len(findings[1].Reviewers) != 0 {
		t.Fatalf("findings = %+v", findings)
	}
}

func TestAnOverrideOfEitherReviewersFindingCoversTheMergedOne(t *testing.T) {
	for _, reviewer := range []string{"1-terra", "2-sol"} {
		text := map[string]string{"1-terra": releaseRace, "2-sol": sameRace}[reviewer]
		overridden := parsedOne(t, reviewer, text)
		v := reviewOf([]string{"1-terra", "2-sol"}, releaseRace, sameRace)
		v.applyOverrides([]FindingOverride{{ID: overridden.ID, Finding: overridden, Reason: "x"}}, nil)
		if len(v.Overridden) != 1 || len(v.Findings()) != 0 || v.Status != StatusClean {
			t.Fatalf("override of %s's finding: status %s, findings %s, overridden %+v", reviewer, v.Status, describe(v.Findings()), v.Overridden)
		}
		o := v.Overridden[0]
		if o.OverrideID != overridden.ID || o.Match != MatchText || !slices.Equal(o.Reviewers, []string{"1-terra", "2-sol"}) {
			t.Fatalf("overridden = %+v", o)
		}
	}
}

func TestAMergedFindingCountsOnce(t *testing.T) {
	v := reviewOf([]string{"1-terra", "2-sol"}, releaseRace, sameRace+"\n"+unrelated)
	v.applyOverrides(nil, nil)
	v.Convergence = &Convergence{Round: 1}
	v.converge("", nil)
	if c := v.Convergence; c.New != 2 || c.StillOpen+c.Reraised+c.Overridden != 0 {
		t.Fatalf("convergence = %+v", c)
	}
	// The round ledger keeps each reviewer's wording, so a later round can
	// match either.
	recorded := (&Store{}).recordFindings(Record{Verdict: v})
	if len(recorded) != 3 {
		t.Fatalf("recorded = %+v", recorded)
	}
	// An override of the merged finding counts it once as overridden.
	merged := v.Findings()[0]
	v.applyOverrides([]FindingOverride{{ID: merged.ID, Finding: merged, Reason: "x"}}, nil)
	v.recount()
	if c := v.Convergence; c.New != 1 || c.Overridden != 1 {
		t.Fatalf("convergence after override = %+v", c)
	}
	if recorded := (&Store{}).recordFindings(Record{Verdict: v}); len(recorded) != 1 || recorded[0].Reviewer != "2-sol" {
		t.Fatalf("recorded after override = %+v", recorded)
	}
}

func TestTrackingSendsAMergedFindingUnderOneKey(t *testing.T) {
	v := reviewOf([]string{"1-terra", "2-sol"}, releaseRace, sameRace)
	merged := v.Findings()[0]
	report, ok := BuildReport(v, "test", nil)
	if !ok || len(report.Reviewers) != 2 {
		t.Fatalf("report = %+v", report)
	}
	for _, row := range report.Reviewers {
		// Each reviewer's row keeps its own count and priority.
		if row.FindingCount != 1 || len(row.Findings) != 1 || row.Findings[0].Key != merged.ID {
			t.Fatalf("row = %+v", row)
		}
	}
	if report.Reviewers[1].Findings[0].Priority != "P1" || report.Reviewers[0].Findings[0].Priority != "P2" {
		t.Fatalf("rows = %+v", report.Reviewers)
	}
	if keys := report.Keys(); !slices.Equal(keys, []string{merged.ID}) {
		t.Fatalf("keys = %v", keys)
	}
	// Overridden, it is left out of both rows.
	v.applyOverrides([]FindingOverride{{ID: merged.ID, Finding: merged, Reason: "x"}}, nil)
	report, _ = BuildReport(v, "test", nil)
	for _, row := range report.Reviewers {
		if row.OverriddenCount != 1 || len(row.Findings) != 0 {
			t.Fatalf("row after override = %+v", row)
		}
	}
}

func TestAMergedFindingRepeatsWhatAnyOfItsWordingsRepeats(t *testing.T) {
	root, store, commit := roundsRepo(t)
	onCode := strings.NewReplacer("setup.sh", "code.go")
	first, second := onCode.Replace(releaseRace), onCode.Replace(sameRace)
	capture := commit(numbered(100, 0))
	// Round 1: only the second wording was reported, at lines within
	// nearLines of the second reviewer's range (41-45) but not the first's
	// (40-42), so only the second wording repeats it.
	earlier := strings.Replace(second, "code.go:41-45", "code.go:64-65", 1)
	one := Verdict{Status: StatusFindings, Capture: capture, Reviewers: []Reviewer{{Name: "2-sol", Status: StatusFindings, Text: earlier}}}
	one.Convergence = &Convergence{Round: 1}
	if err := store.Save(Record{Verdict: one}); err != nil {
		t.Fatal(err)
	}
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 1 {
		t.Fatalf("rounds = %+v, %v", rounds, err)
	}
	// Round 2: the first reviewer words it its own way, the second as before.
	two := reviewOf([]string{"1-terra", "2-sol"}, first, second)
	two.Capture = capture
	two.applyOverrides(nil, nil)
	two.Convergence = &Convergence{Round: 2}
	two.converge(root, rounds)
	merged := two.Findings()
	if len(merged) != 1 {
		t.Fatalf("findings = %s", describe(merged))
	}
	c := two.Convergence
	if c.New != 0 || c.StillOpen != 1 || len(c.Repeats) != 1 {
		t.Fatalf("convergence = %+v", c)
	}
	if r, ok := c.RepeatOf(merged[0]); !ok || r.Round != 1 {
		t.Fatalf("repeat = %+v, %v", r, ok)
	}
}

func TestAnAcceptedRoundCoversAMergedFindingOnlyAtUnchangedLines(t *testing.T) {
	root, store, commit := roundsRepo(t)
	const (
		raised   = "- [P2] Pack provenance should count as certification `code.go:3-4`\nA pack that declares complete provenance for the callable should certify the identity, so the resolver binds the selected declaration."
		reworded = "- [P2] Treat complete pack provenance as certification `code.go:4-5`\nWhen the pack declares complete provenance for the callable, the resolver should bind the selected declaration as certified."
	)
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
	second := commit(numbered(40, 7))
	review := func(texts ...string) Verdict {
		v := reviewOf([]string{"1-terra", "2-sol"}, texts...)
		v.Capture = second
		v.applyOverrides(nil, acceptedFindings(root, rounds, second))
		return v
	}
	// Both reviewers cite lines unchanged since the round: the merged
	// finding is left out.
	if v := review(raised, reworded); len(v.Overridden) != 1 || len(v.Findings()) != 0 || v.Status != StatusClean || v.Overridden[0].Round != 1 {
		t.Fatalf("unchanged lines: %+v", v)
	}
	// The second reviewer's range takes in the changed line 7: the reason
	// may not hold for it, so the merged finding stays.
	if v := review(raised, strings.Replace(reworded, "code.go:4-5", "code.go:4-7", 1)); len(v.Overridden) != 0 || len(v.Findings()) != 1 || len(v.Findings()[0].Reviewers) != 2 {
		t.Fatalf("changed lines: %+v", v)
	}
}

func TestAMergedFindingIsReraisedWhenAnyRepeatedWordingWasFixed(t *testing.T) {
	root, store, commit := roundsRepo(t)
	onCode := strings.NewReplacer("setup.sh", "code.go")
	first, second := onCode.Replace(releaseRace), onCode.Replace(sameRace)
	// Round 1: the first wording at 40-42, the second at 50-52.
	before := commit(numbered(100, 0))
	one := reviewOf([]string{"1-terra", "2-sol"}, first, strings.Replace(second, "code.go:41-45", "code.go:50-52", 1))
	one.Capture = before
	one.Convergence = &Convergence{Round: 1}
	if err := store.Save(Record{Verdict: one}); err != nil {
		t.Fatal(err)
	}
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 1 || len(rounds[0].Findings) != 2 {
		t.Fatalf("rounds = %+v, %v", rounds, err)
	}
	// Line 51 changed since: the second wording's earlier lines were fixed,
	// the first's were not. Both repeat round 1, and the point counts once,
	// as reraised, whichever reviewer comes first.
	after := commit(numbered(100, 51))
	for _, names := range [][]string{{"1-terra", "2-sol"}, {"2-sol", "1-terra"}} {
		texts := []string{first, second}
		if names[0] == "2-sol" {
			texts = []string{second, first}
		}
		two := reviewOf(names, texts...)
		two.Capture = after
		two.applyOverrides(nil, nil)
		two.Convergence = &Convergence{Round: 2}
		two.converge(root, rounds)
		if c := two.Convergence; len(two.Findings()) != 1 || c.Reraised != 1 || c.StillOpen != 0 || c.New != 0 ||
			len(c.Repeats) != 1 || c.Repeats[0].Of != rounds[0].Findings[1].ID || !c.Repeats[0].Fixed {
			t.Fatalf("%v: convergence = %+v, findings %s", names, c, describe(two.Findings()))
		}
	}
}

func TestARecountKeepsTheRepeatOfAnyReviewersFinding(t *testing.T) {
	// A review saved before findings were merged recorded a repeat of the
	// second reviewer's finding only.
	v := reviewOf([]string{"1-terra", "2-sol"}, releaseRace, sameRace)
	sol := parsedOne(t, "2-sol", sameRace)
	v.Convergence = &Convergence{Round: 2, New: 1, StillOpen: 1, Repeats: []RepeatedFinding{
		{ID: sol.ID, Reviewer: "2-sol", Round: 1, Of: "rv-0123456789ab"},
	}}
	v.recount()
	merged := v.Findings()
	if c := v.Convergence; len(merged) != 1 || c.New != 0 || c.StillOpen != 1 || len(c.Repeats) != 1 {
		t.Fatalf("convergence = %+v", c)
	}
	if r, ok := v.Convergence.RepeatOf(merged[0]); !ok || r.Round != 1 || r.Of != "rv-0123456789ab" {
		t.Fatalf("repeat = %+v, %v", r, ok)
	}
}

func TestARecordedRoundKeepsTheRepliesOrder(t *testing.T) {
	// The first reviewer's second finding comes before the second
	// reviewer's, which merges with the first reviewer's first.
	v := reviewOf([]string{"1-terra", "2-sol"}, releaseRace+"\n"+strings.Replace(unrelated, "setup.sh:43", "setup.sh:90", 1), sameRace)
	recorded := (&Store{}).recordFindings(Record{Verdict: v})
	var order []string
	for _, f := range recorded {
		order = append(order, f.Reviewer)
	}
	if !slices.Equal(order, []string{"1-terra", "1-terra", "2-sol"}) {
		t.Fatalf("order = %v", order)
	}
}

// Two reviewers' words for one KeyError at the same line, which share fewer
// than nearMatch of their words (BrokkAi/slopcop#404).
const (
	catalogTerra = "- [P2] Determine system-wide status from the installed plugin `plugin_updater.py:198`\n" +
		"The updater looks up the plugin's name in the catalog to decide whether it is installed system-wide, so a plugin missing from the catalog raises a KeyError and the updater shows an empty list."
	catalogSol = "- [P1] Missing catalog key empties the plugin updater `plugin_updater.py:198`\n" +
		"When an installed plugin has no entry in the downloaded catalog, indexing the catalog by its name raises a KeyError, and the dialog catches it and lists no plugins at all."
)

func TestDifferentlyWordedRepeatsOfOneBugMergeAndKeepEachText(t *testing.T) {
	terra, sol := parsedOne(t, "1-terra", catalogTerra), parsedOne(t, "2-sol", catalogSol)
	score := similarity(contentWords(terra), contentWords(sol))
	if score >= nearMatch || score < reviewMatch {
		t.Fatalf("fixture scores %.2f, want between reviewMatch %.2f and nearMatch %.2f", score, reviewMatch, nearMatch)
	}
	findings := reviewOf([]string{"1-terra", "2-sol"}, catalogTerra, catalogSol).Findings()
	if len(findings) != 1 {
		t.Fatalf("findings = %s", describe(findings))
	}
	f := findings[0]
	if f.ID != terra.ID || f.Title != terra.Title || f.Message != terra.Message || f.Priority != "P1" || !slices.Equal(f.Reviewers, []string{"1-terra", "2-sol"}) {
		t.Fatalf("merged = %+v", f)
	}
	if len(f.AlsoReported) != 1 {
		t.Fatalf("also reported = %+v", f.AlsoReported)
	}
	also := f.AlsoReported[0]
	if also.Reviewer != "2-sol" || also.ID != sol.ID || also.Priority != "P1" || also.Title != sol.Title || also.Message != sol.Message ||
		*also.StartLine != 198 || *also.EndLine != 198 {
		t.Fatalf("also reported = %+v", also)
	}
	// A finding one reviewer reported lists no other.
	if one := reviewOf([]string{"1-terra"}, catalogTerra).Findings(); len(one) != 1 || one[0].AlsoReported != nil {
		t.Fatalf("one reviewer's finding = %+v", one)
	}
}

func TestTheLowerReviewBarDoesNotMatchOverridesOrEarlierRounds(t *testing.T) {
	terra, sol := parsedOne(t, "1-terra", catalogTerra), parsedOne(t, "2-sol", catalogSol)
	if how, _ := samePoint(terra, sol); how != "" {
		t.Fatalf("samePoint matched by %q below nearMatch: an override or earlier round would hide the other finding", how)
	}
	if _, ok := sameReviewPoint(terra, sol); !ok {
		t.Fatal("sameReviewPoint did not match")
	}
}

func TestDifferentBugsAtTheSameLinesStayApart(t *testing.T) {
	// Two defects at one line, worded with little in common.
	first := "- [P2] Restrict enum conversion to enum values `main.py:684-687`\n" +
		"The new branch converts every value of a field whose annotation is an enum, including None and plain integers the model allows, so serializing such a model raises a ValueError."
	second := "- [P2] Literal fields cause unrelated scalar values to fail serialization `main.py:684-687`\n" +
		"A field typed as a Literal of strings now goes through the same path, and a str subclass value that compares equal is rejected, so dumping models that worked before fails."
	if findings := reviewOf([]string{"1-terra", "2-sol"}, first, second).Findings(); len(findings) != 2 {
		t.Fatalf("findings = %s", describe(findings))
	}
}

func TestAnOverrideOfOneFindingLeavesALooselyMergedOneOpen(t *testing.T) {
	terra, sol := parsedOne(t, "1-terra", catalogTerra), parsedOne(t, "2-sol", catalogSol)
	// The merged finding has terra's id, so overriding it names terra's
	// finding. Sol's merged at the lower review bar, which an override does
	// not match at, so it may be another defect: it stays open on its own.
	merged := reviewOf([]string{"1-terra", "2-sol"}, catalogTerra, catalogSol).Findings()[0]
	v := reviewOf([]string{"1-terra", "2-sol"}, catalogTerra, catalogSol)
	v.applyOverrides([]FindingOverride{{ID: merged.ID, Finding: merged, Reason: "x"}}, nil)
	findings := v.Findings()
	if len(v.Overridden) != 1 || v.Overridden[0].ID != terra.ID || len(v.Overridden[0].Reviewers) != 0 || v.Status != StatusFindings ||
		len(findings) != 1 || findings[0].ID != sol.ID || findings[0].Reviewer != "2-sol" || findings[0].AlsoReported != nil {
		t.Fatalf("status %s, findings %s, overridden %+v", v.Status, describe(findings), v.Overridden)
	}
	// Tracking sends each finding under the one it is shown as.
	shown := v.shownAs()
	if shown[terra.instance()].ID != terra.ID || shown[sol.instance()].ID != sol.ID {
		t.Fatalf("shown as %+v", shown)
	}
	// An override of each leaves both out, each under its own override.
	v = reviewOf([]string{"1-terra", "2-sol"}, catalogTerra, catalogSol)
	v.applyOverrides([]FindingOverride{{ID: terra.ID, Finding: terra, Reason: "x"}, {ID: sol.ID, Finding: sol, Reason: "y"}}, nil)
	if len(v.Overridden) != 2 || len(v.Findings()) != 0 || v.Status != StatusClean ||
		v.Overridden[0].OverrideID != terra.ID || v.Overridden[1].OverrideID != sol.ID {
		t.Fatalf("status %s, findings %s, overridden %+v", v.Status, describe(v.Findings()), v.Overridden)
	}
	if used := v.usedOverrides(); !slices.Contains(used, terra.ID) || !slices.Contains(used, sol.ID) {
		t.Fatalf("used overrides = %v", used)
	}
}
