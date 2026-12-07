package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

func numberedLines(prefix string, from, to int) []string {
	var lines []string
	for n := from; n <= to; n++ {
		lines = append(lines, fmt.Sprintf("%s %d", prefix, n))
	}
	return lines
}

func TestLineFingerprintsAreOfTheTrimmedNonblankLines(t *testing.T) {
	sum := sha256.Sum256([]byte("return nil"))
	want := hex.EncodeToString(sum[:4])
	lines := []string{"first", "\t  return nil  ", "", "   ", "last"}
	prints := fingerprintLines(lines, 2, 5)
	if len(prints) != 2 || prints[0] != want || prints[1] != lineFingerprint("last") || len(prints[0]) != 8 {
		t.Fatalf("prints = %v, want first %s", prints, want)
	}
	// A range past the end of the file stops at its last line.
	if prints = fingerprintLines(lines, 5, 50); len(prints) != 1 {
		t.Fatalf("past the end: %v", prints)
	}
	// Only the first 64 nonblank lines of the cited range.
	if prints = fingerprintLines(numberedLines("line", 1, 200), 10, 190); len(prints) != MaxLineFingerprints || prints[0] != lineFingerprint("line 10") {
		t.Fatalf("long range: %d prints", len(prints))
	}
}

// Fingerprints are of the lines the reviewers read, not of whatever is at
// the cited range once the file has changed.
func TestLineFingerprintsAreOfTheReviewedLines(t *testing.T) {
	root, c, s := reviewRepoWith(t, "one\r\ntwo\r\nthree\r\n\r\nfour\r\nfive\r\n")
	o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("release-race", "gpt-6.10-terra", filepath.Join(t.TempDir(), "trace"))}}}
	finding := Run(context.Background(), s, c, o).Findings()[0]
	want := fingerprintLines(splitLines([]byte("one\ntwo\nthree\n\nfour\nfive\n")), *finding.StartLine, *finding.EndLine)
	if len(want) == 0 {
		t.Fatalf("the finding cites no lines: %+v", finding)
	}
	// Other code now sits at the cited range.
	if err := os.WriteFile(filepath.Join(root, finding.Path), []byte("new\nnew too\nunrelated\nalso unrelated\nmore\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if prints := LineFingerprints(root, finding); !slices.Equal(prints, want) {
		t.Fatalf("prints = %v, want %v", prints, want)
	}
	override, _, err := OverrideFinding(root, finding.ID, "wrong", "")
	if err != nil || !slices.Equal(override.LineFingerprints, want) {
		t.Fatalf("%+v %v", override, err)
	}
	line := func(n int) *int { return &n }
	moved, unknown, uncited := finding, finding, finding
	moved.StartLine, moved.EndLine = line(*finding.StartLine+1), line(*finding.EndLine+1)
	unknown.ID = "rv-0123456789ab"
	uncited.StartLine, uncited.EndLine = nil, nil
	// A range no review on record reported, or a finding none did, has no
	// lines known to be its own.
	for _, f := range []Finding{moved, unknown, uncited} {
		if prints := LineFingerprints(root, f); prints == nil || len(prints) != 0 {
			t.Errorf("%+v: prints = %v, want empty and not nil", f, prints)
		}
	}
}

func TestRelocateFollowsTheFingerprintedLines(t *testing.T) {
	body := numberedLines("stmt", 1, 6)
	file := slices.Concat(numberedLines("head", 1, 10), body, numberedLines("tail", 1, 10))
	prints := fingerprintLines(file, 11, 16)

	// Unmoved lines stay where they are.
	if start, end, ok := relocate(prints, file, 11); !ok || start != 11 || end != 16 {
		t.Fatalf("unmoved: %d-%d %v", start, end, ok)
	}
	// A hundred lines and a blank one inserted above move the range with them.
	moved := slices.Concat(numberedLines("new", 1, 100), []string{""}, file)
	if start, end, ok := relocate(prints, moved, 11); !ok || start != 112 || end != 117 {
		t.Fatalf("moved: %d-%d %v", start, end, ok)
	}
	// Half the lines rewritten, and a line added among them, is still found.
	edited := slices.Concat(numberedLines("new", 1, 40), []string{"stmt 1", "stmt 2", "added", "stmt 3", "rewritten", "other", "again"}, numberedLines("tail", 1, 5))
	if start, end, ok := relocate(prints, edited, 11); !ok || start != 41 || end != 44 {
		t.Fatalf("edited: %d-%d %v", start, end, ok)
	}
	// Fewer than half found is not found: the stored range stands.
	gone := slices.Concat(numberedLines("new", 1, 40), []string{"stmt 1", "stmt 2"}, numberedLines("tail", 1, 5))
	if _, _, ok := relocate(prints, gone, 11); ok {
		t.Fatal("relocated to lines that are mostly gone")
	}
	if _, _, ok := relocate(prints, nil, 11); ok {
		t.Fatal("relocated in an empty file")
	}
	if _, _, ok := relocate(nil, file, 11); ok {
		t.Fatal("relocated without fingerprints")
	}
	// One surviving line never moves an override, even one the file has
	// once: the cited line may be gone and this one another.
	braces := fingerprintLines([]string{"release := build()", "}"}, 1, 2)
	for _, file := range [][]string{{"func a() {", "}", "", "func b() {", "}"}, {"func a() {", "}"}} {
		if start, end, ok := relocate(braces, file, 9); ok {
			t.Fatalf("relocated on one line: %d-%d", start, end)
		}
	}
	if start, end, ok := relocate(fingerprintLines([]string{"release := build()"}, 1, 1), slices.Concat(numberedLines("new", 1, 30), []string{"release := build()"}), 1); ok {
		t.Fatalf("an override of one line relocated: %d-%d", start, end)
	}
	// Of two equal copies, the one nearest the stored lines.
	twice := slices.Concat(body, numberedLines("gap", 1, 50), body)
	if start, _, ok := relocate(fingerprintLines(body, 1, 6), twice, 55); !ok || start != 57 {
		t.Fatalf("nearest copy: start %d %v", start, ok)
	}
}

// An override follows its lines past the 20 lines a stored range reaches,
// and the stored finding is not rewritten.
func TestALocatedOverrideMatchesWhereItsLinesMovedTo(t *testing.T) {
	root, _, _ := reviewRepoWith(t, strings.Join(slices.Concat(numberedLines("new", 1, 100), numberedLines("stmt", 1, 6)), "\n")+"\n")
	tree, err := gitx.Run(root, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	line := func(n int) *int { return &n }
	stored := Finding{ID: "rv-000000000001", Path: "change.txt", StartLine: line(3), EndLine: line(4), Title: "npm can publish a newer version", Message: "The setup script compares versions."}
	override := FindingOverride{ID: stored.ID, Finding: stored, Reason: "r", LineFingerprints: []string{lineFingerprint("stmt 3"), lineFingerprint("stmt 4")}}
	now := stored
	now.StartLine, now.EndLine = line(103), line(104)

	if id, _ := matchOverride([]FindingOverride{override}, now); id != "" {
		t.Fatal("the stored range matched 100 lines away")
	}
	located := locateOverrides(root, tree, []FindingOverride{override}, map[string]bool{"change.txt": true})
	if *located[0].Finding.StartLine != 103 || *located[0].Finding.EndLine != 104 {
		t.Fatalf("located at %d-%d", *located[0].Finding.StartLine, *located[0].Finding.EndLine)
	}
	if id, how := matchOverride(located, now); id != stored.ID || how != MatchText {
		t.Fatalf("located override: %q %q", id, how)
	}
	if *override.Finding.StartLine != 3 || *stored.StartLine != 3 {
		t.Fatal("the stored finding was rewritten")
	}
	// A file that is not asked about is not read, and keeps its range.
	if kept := locateOverrides(root, tree, []FindingOverride{override}, map[string]bool{}); *kept[0].Finding.StartLine != 3 {
		t.Fatal("relocated an override of a file outside the review")
	}
	// The prompt shows the reviewers where the lines are now.
	section, _ := overriddenSection(located, Capture{Numstat: "1\t1\tchange.txt"})
	if !strings.Contains(section, "`change.txt:103-104`") {
		t.Fatal(section)
	}
}

// testPlace is where the lists these tests merge were read.
var testPlace = SharedPlace{Service: "https://example.test", Workspace: "w1", RepoURL: "https://github.com/acme/widgets"}

func syncedFrom(f Finding, reason string) FindingOverride {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return FindingOverride{ID: f.ID, Finding: f, Reason: reason, OverriddenAt: at, Shared: &SharedOverride{
		Origin: OriginSynced, CreatedBy: &OverrideAuthor{Username: "ada", DisplayName: "Ada L"},
		Actor: OverrideActor{Kind: ActorAgent, Harness: "claude-code"}, CreatedAt: at,
	}}
}

// A shared override another member made leaves the finding out of this
// clone's review; once a member undoes it, it goes and the approval with it.
func TestASyncedOverrideActsAsALocalOneUntilItIsUndone(t *testing.T) {
	root, c, s := reviewRepo(t)
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("release-race", "gpt-6.10-terra", filepath.Join(t.TempDir(), "trace"))}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusFindings || len(v.Findings()) != 1 {
		t.Fatalf("%+v", v)
	}
	finding := v.Findings()[0]
	list := SharedList{Sharing: true, Overrides: []FindingOverride{syncedFrom(finding, "the npm job needs goreleaser")}}
	merge, err := MergeSharedOverrides(root, testPlace, list)
	if err != nil || !slices.Equal(merge.Added, []string{finding.ID}) || merge.Removed != nil {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	// The same list again changes nothing.
	if merge, err = MergeSharedOverrides(root, testPlace, list); err != nil || merge.Added != nil || merge.Removed != nil {
		t.Fatalf("second merge = %+v, %v", merge, err)
	}

	v = Run(context.Background(), s, c, o)
	if v.Status != StatusClean || len(v.Overridden) != 1 || v.Overridden[0].OverrideID != finding.ID {
		t.Fatalf("%+v", v)
	}
	if left := v.Overridden[0]; left.SharedBy != "Ada L" || left.Actor != "agent (claude-code)" || left.Reason != "the npm job needs goreleaser" {
		t.Fatalf("attribution = %+v", left)
	}
	overrides, err := LoadFindingOverrides(root)
	if err != nil || len(overrides) != 1 || !slices.Equal(overrides[0].Trees, []string{c.Tree}) || overrides[0].Shared.Origin != OriginSynced {
		t.Fatalf("overrides = %+v, %v", overrides, err)
	}
	if hold, err := OverridesHold(root, v); err != nil || !hold {
		t.Fatalf("hold = %v, %v", hold, err)
	}
	if err = MarkReviewed(root, c.Tree); err != nil {
		t.Fatal(err)
	}

	// A new reason from the workspace replaces the old, and keeps the trees.
	list.Overrides[0] = syncedFrom(finding, "a better reason")
	if _, err = MergeSharedOverrides(root, testPlace, list); err != nil {
		t.Fatal(err)
	}
	if overrides, _ = LoadFindingOverrides(root); overrides[0].Reason != "a better reason" || len(overrides[0].Trees) != 1 {
		t.Fatalf("overrides = %+v", overrides)
	}

	// A reason given here that still waits to be sent is not replaced by the list's.
	held := SharedSend{Kind: SendShare, Key: finding.ID, Service: testPlace.Service, Workspace: testPlace.Workspace, RepoURL: testPlace.RepoURL, Body: []byte(`{}`)}
	if err = QueueSharedSend(root, held); err != nil {
		t.Fatal(err)
	}
	list.Overrides[0] = syncedFrom(finding, "the list's older reason")
	if _, err = MergeSharedOverrides(root, testPlace, list); err != nil {
		t.Fatal(err)
	}
	if overrides, _ = LoadFindingOverrides(root); overrides[0].Reason != "a better reason" {
		t.Fatalf("overrides = %+v", overrides)
	}
	if err = DropSharedSend(root, held); err != nil {
		t.Fatal(err)
	}

	undone := SharedList{Sharing: true, Undone: []SharedUndone{{Key: finding.ID, By: &OverrideAuthor{Username: "grace"}, At: time.Now()}}}
	merge, err = MergeSharedOverrides(root, testPlace, undone)
	if err != nil || !slices.Equal(merge.Removed, []string{finding.ID}) {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	if overrides, _ = LoadFindingOverrides(root); len(overrides) != 0 {
		t.Fatalf("overrides = %+v", overrides)
	}
	if approved, err := Reviewed(root, c.Tree); err != nil || approved {
		t.Fatalf("the tree kept its approval after the override was undone: %v", err)
	}
	if hold, err := OverridesHold(root, v); err != nil || hold {
		t.Fatalf("hold = %v, %v", hold, err)
	}
	v = Run(context.Background(), s, c, o)
	if v.Status != StatusFindings || len(v.Overridden) != 0 {
		t.Fatalf("after the undo: %+v", v)
	}
}

func TestAnOverrideMadeHereStaysWhenTheWorkspaceUndoesIt(t *testing.T) {
	root, c, s := reviewRepo(t)
	o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("release-race", "gpt-6.10-terra", filepath.Join(t.TempDir(), "trace"))}}}
	id := Run(context.Background(), s, c, o).Findings()[0].ID
	if _, _, err := OverrideFinding(root, id, "mine", ""); err != nil {
		t.Fatal(err)
	}
	// Never shared: the list does not touch it, whatever it says.
	for _, list := range []SharedList{{Sharing: true}, {Sharing: true, Undone: []SharedUndone{{Key: id}}}, {}} {
		if merge, err := MergeSharedOverrides(root, testPlace, list); err != nil || merge.Removed != nil || merge.Undone != nil {
			t.Fatalf("merge = %+v, %v", merge, err)
		}
	}
	if found, err := MarkOverrideShared(root, id, SharedOverride{Actor: OverrideActor{Kind: ActorPerson}, CreatedAt: time.Now().UTC()}, nil); err != nil || !found {
		t.Fatalf("mark: %v %v", found, err)
	}
	// Missing from the active list alone is not an undo: the list is capped.
	if merge, err := MergeSharedOverrides(root, testPlace, SharedList{Sharing: true}); err != nil || merge.Undone != nil {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	when := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	undone := SharedList{Sharing: true, Undone: []SharedUndone{{Key: id, By: &OverrideAuthor{Username: "grace", DisplayName: "Grace H"}, At: when}}}
	merge, err := MergeSharedOverrides(root, testPlace, undone)
	if err != nil || !slices.Equal(merge.Undone, []string{id}) || merge.Removed != nil {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	overrides, err := LoadFindingOverrides(root)
	if err != nil || len(overrides) != 1 || overrides[0].Shared == nil || !overrides[0].Shared.Undone ||
		overrides[0].Shared.UndoneBy.Name() != "Grace H" || !overrides[0].Shared.UndoneAt.Equal(when) || overrides[0].Shared.Origin != OriginLocal {
		t.Fatalf("overrides = %+v, %v", overrides, err)
	}
	// Told once.
	if merge, err = MergeSharedOverrides(root, testPlace, undone); err != nil || merge.Undone != nil {
		t.Fatalf("second merge = %+v, %v", merge, err)
	}
	// It still holds in this clone, and is not put down to the workspace.
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusClean || len(v.Overridden) != 1 || v.Overridden[0].Reason != "" || v.Overridden[0].SharedBy != "" {
		t.Fatalf("%+v", v)
	}
	// Shared again, by anyone, clears the mark, and the workspace's reason
	// and author replace the ones this clone had.
	again := syncedFrom(overrides[0].Finding, "theirs")
	// While this clone's own new reason still waits to be sent, the list's
	// older one does not replace it.
	waiting := SharedSend{Kind: SendShare, Key: id, Service: testPlace.Service, Workspace: testPlace.Workspace, RepoURL: testPlace.RepoURL, Body: []byte(`{}`)}
	if err = QueueSharedSend(root, waiting); err != nil {
		t.Fatal(err)
	}
	if _, err = MergeSharedOverrides(root, testPlace, SharedList{Sharing: true, Overrides: []FindingOverride{again}}); err != nil {
		t.Fatal(err)
	}
	if overrides, _ = LoadFindingOverrides(root); overrides[0].Reason != "mine" {
		t.Fatalf("a waiting reason was replaced: %+v", overrides[0])
	}
	if _, err = DropSharedSends(root, testPlace, id); err != nil {
		t.Fatal(err)
	}
	if _, err = MergeSharedOverrides(root, testPlace, SharedList{Sharing: true, Overrides: []FindingOverride{again}, Undone: undone.Undone}); err != nil {
		t.Fatal(err)
	}
	if overrides, _ = LoadFindingOverrides(root); overrides[0].Shared.Undone || overrides[0].Shared.UndoneBy != nil || overrides[0].Reason != "theirs" ||
		overrides[0].Shared.CreatedBy.Name() != "Ada L" || overrides[0].Shared.Origin != OriginLocal {
		t.Fatalf("overrides = %+v", overrides[0])
	}
}

func TestSharingOffRemovesSyncedOverridesAndKeepsTheClonesOwn(t *testing.T) {
	root, c, s := reviewRepo(t)
	o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("release-race", "gpt-6.10-terra", filepath.Join(t.TempDir(), "trace"))}}}
	finding := Run(context.Background(), s, c, o).Findings()[0]
	line := func(n int) *int { return &n }
	other := Finding{ID: "rv-0123456789ab", Path: "other.go", StartLine: line(1), EndLine: line(2), Title: "another point"}
	if _, _, err := OverrideFinding(root, finding.ID, "mine", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := MarkOverrideShared(root, finding.ID, SharedOverride{Actor: OverrideActor{Kind: ActorPerson}}, nil); err != nil {
		t.Fatal(err)
	}
	// The clone's own override of the same finding stays the clone's own,
	// with the reason the workspace now has for it.
	list := SharedList{Sharing: true, Overrides: []FindingOverride{syncedFrom(other, "theirs"), syncedFrom(finding, "theirs too")}}
	if merge, err := MergeSharedOverrides(root, testPlace, list); err != nil || !slices.Equal(merge.Added, []string{other.ID}) {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	// With sharing off the list is empty whatever the answer carried.
	off := SharedList{Sharing: false, Overrides: list.Overrides}
	merge, err := MergeSharedOverrides(root, testPlace, off)
	if err != nil || !slices.Equal(merge.Removed, []string{other.ID}) || merge.Added != nil || merge.Undone != nil {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	overrides, err := LoadFindingOverrides(root)
	if err != nil || len(overrides) != 1 || overrides[0].ID != finding.ID || overrides[0].Reason != "theirs too" || overrides[0].Shared.Origin != OriginLocal {
		t.Fatalf("overrides = %+v, %v", overrides, err)
	}
}

func TestQueuedSendsAreReplacedDroppedAndBounded(t *testing.T) {
	root, _, _ := reviewRepo(t)
	send := func(kind, key, workspace string) SharedSend {
		return SharedSend{Kind: kind, Key: key, Service: "https://example.test", Workspace: workspace, Body: []byte(`{"key":"` + key + `"}`)}
	}
	for _, s := range []SharedSend{send(SendShare, "rv-000000000001", ""), send(SendShare, "rv-000000000002", ""), send(SendUndo, "rv-000000000003", "")} {
		if err := QueueSharedSend(root, s); err != nil {
			t.Fatal(err)
		}
	}
	// A later send about the same override replaces the earlier one.
	if err := QueueSharedSend(root, send(SendUndo, "rv-000000000001", "")); err != nil {
		t.Fatal(err)
	}
	queued := QueuedSharedSends(root)
	if len(queued) != 3 || queued[2].Key != "rv-000000000001" || queued[2].Kind != SendUndo || queued[2].QueuedAt.IsZero() {
		t.Fatalf("queued = %+v", queued)
	}
	if err := DropSharedSend(root, queued[2]); err != nil {
		t.Fatal(err)
	}
	// An answer from one workspace says nothing of a send to another.
	if err := QueueSharedSend(root, send(SendShare, "rv-000000000003", "other")); err != nil {
		t.Fatal(err)
	}
	if n, err := DropSharedSends(root, SharedPlace{Service: "https://example.test"}, "rv-000000000003"); err != nil || n != 1 {
		t.Fatalf("drop sends: %d %v", n, err)
	}
	if queued = QueuedSharedSends(root); len(queued) != 2 || queued[1].Workspace != "other" || queued[1].Kind != SendShare {
		t.Fatalf("queued = %+v", queued)
	}
	if n, err := DropSharedSends(root, SharedPlace{Service: "https://other.test", Workspace: "other"}, "rv-000000000003"); err != nil || n != 0 {
		t.Fatalf("dropped a send to another service: %d %v", n, err)
	}
	// Nor of another repository: the same key there is another decision,
	// and a later send about one does not replace the other's.
	if n, err := DropSharedSends(root, SharedPlace{Service: "https://example.test", Workspace: "other", RepoURL: "https://github.com/acme/gadgets"}, "rv-000000000003"); err != nil || n != 0 {
		t.Fatalf("dropped a send about another repository: %d %v", n, err)
	}
	elsewhere := send(SendUndo, "rv-000000000003", "other")
	elsewhere.RepoURL = "https://github.com/acme/gadgets"
	if err := QueueSharedSend(root, elsewhere); err != nil {
		t.Fatal(err)
	}
	if queued = QueuedSharedSends(root); len(queued) != 3 || queued[1].Kind != SendShare || queued[2].RepoURL != elsewhere.RepoURL {
		t.Fatalf("queued = %+v", queued)
	}
	if n, err := DropSharedSends(root, elsewhere.Place(), elsewhere.Key); err != nil || n != 1 {
		t.Fatalf("drop: %d %v", n, err)
	}
	for _, key := range []string{"rv-000000000002", "rv-000000000003"} {
		workspace := map[string]string{"rv-000000000003": "other"}[key]
		if n, err := DropSharedSends(root, SharedPlace{Service: "https://example.test", Workspace: workspace}, key); err != nil || n != 1 {
			t.Fatalf("drop %s: %d %v", key, n, err)
		}
	}
	if queued = QueuedSharedSends(root); len(queued) != 0 {
		t.Fatalf("queued = %+v", queued)
	}
	dir, _ := overridesDir(root)
	if _, err := os.Stat(filepath.Join(dir, sharedQueueFile)); !os.IsNotExist(err) {
		t.Fatalf("an empty queue left its file: %v", err)
	}
	// The oldest go past the bound, and a send too old to matter goes too.
	old := send(SendShare, "rv-00000000aaaa", "")
	old.QueuedAt = time.Now().Add(-maxQueuedAge - time.Hour)
	if err := QueueSharedSend(root, old); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < maxQueuedSends+5; n++ {
		if err := QueueSharedSend(root, send(SendShare, fmt.Sprintf("rv-%012x", n), "")); err != nil {
			t.Fatal(err)
		}
	}
	if queued = QueuedSharedSends(root); len(queued) != maxQueuedSends || queued[0].Key != "rv-000000000005" {
		t.Fatalf("%d queued, first %s", len(queued), queued[0].Key)
	}
}

func TestSharedCacheIsOfOneRepositoryInOneWorkspace(t *testing.T) {
	root, _, _ := reviewRepo(t)
	if _, found := LoadSharedCache(root, "s", "w", "r"); found {
		t.Fatal("a cache before any was kept")
	}
	cache := SharedCache{Service: "s", Workspace: "w", RepoURL: "r", FetchedAt: time.Now().UTC(), List: SharedList{Sharing: true, Undone: []SharedUndone{{Key: "rv-000000000001"}}}}
	if err := SaveSharedCache(root, cache); err != nil {
		t.Fatal(err)
	}
	if got, found := LoadSharedCache(root, "s", "w", "r"); !found || !got.List.Sharing || len(got.List.Undone) != 1 {
		t.Fatalf("cache = %+v %v", got, found)
	}
	for _, other := range [][3]string{{"other", "w", "r"}, {"s", "", "r"}, {"s", "w", "other"}} {
		if _, found := LoadSharedCache(root, other[0], other[1], other[2]); found {
			t.Errorf("cache found for %v", other)
		}
	}
}

func TestFirstSharedOverrideIsSaidOncePerClone(t *testing.T) {
	root, _, _ := reviewRepo(t)
	if !FirstSharedOverride(root) || FirstSharedOverride(root) {
		t.Fatal("the first share is the first once")
	}
}

func TestSharedTextLosesCodeAndAnUncitedFindingIsNotShared(t *testing.T) {
	line := func(n int) *int { return &n }
	long := "`" + strings.Repeat("x", 41) + "`"
	f := Finding{
		Path: "./src/a.go", StartLine: line(3), EndLine: line(5),
		Title:   "Leaks " + long + " here\nand `short` there",
		Message: "See:\n```go\nsecret := \"hunter2\"\n```\nafter " + strings.Repeat("m", 600),
	}
	path, start, end, title, message, ok := SharedFinding(f)
	if !ok || path != "src/a.go" || start != 3 || end != 5 {
		t.Fatalf("%q %d-%d %v", path, start, end, ok)
	}
	if title != "Leaks [code omitted] here and `short` there" {
		t.Fatalf("title = %q", title)
	}
	if strings.Contains(message, "hunter2") || !strings.HasPrefix(message, "See: [code omitted] after mmm") || len([]rune(message)) != 500 {
		t.Fatalf("message = %q", message)
	}
	reason := SharedReason("not real:\n```\npassword = \"hunter2\"\n```\nand " + long + " " + strings.Repeat("r", 600))
	if strings.Contains(reason, "hunter2") || strings.Contains(reason, "xxxx") || !strings.HasPrefix(reason, "not real: [code omitted] and [code omitted] rrr") || len([]rune(reason)) != 500 {
		t.Fatalf("reason = %q", reason)
	}
	for _, uncited := range []Finding{
		{Title: "no file"},
		{Path: "a.go", Title: "no lines"},
		{Path: "/home/me/a.go", StartLine: line(1), EndLine: line(1), Title: "absolute"},
		{Path: "../a.go", StartLine: line(1), EndLine: line(1), Title: "outside"},
		{Path: "a.go", StartLine: line(0), EndLine: line(1), Title: "line zero"},
		{Path: "a.go", StartLine: line(4), EndLine: line(2), Title: "backwards"},
		{Path: "a.go", StartLine: line(1), EndLine: line(1), Title: "  "},
	} {
		if _, _, _, _, _, ok := SharedFinding(uncited); ok {
			t.Errorf("%q would be shared", uncited.Title)
		}
	}
}

func TestOverrideFindingKeepsTheFingerprintsOfItsLines(t *testing.T) {
	root, c, s := reviewRepoWith(t, "one\ntwo\nthree\nfour\nfive\n")
	o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("release-race", "gpt-6.10-terra", filepath.Join(t.TempDir(), "trace"))}}}
	id := Run(context.Background(), s, c, o).Findings()[0].ID
	override, _, err := OverrideFinding(root, id, "wrong", "")
	if err != nil || !slices.Equal(override.LineFingerprints, []string{lineFingerprint("three"), lineFingerprint("four")}) {
		t.Fatalf("%+v %v", override, err)
	}
	if id := ReportingCheckID(root, id); id != "" {
		t.Fatalf("check id %q for a review beside no check", id)
	}
}

// A synced override is of the repository and workspace it was read from: a
// check of another does not apply it, with a list or without one.
func TestASyncedOverrideOfAnotherPlaceDoesNotApply(t *testing.T) {
	root, c, s := reviewRepo(t)
	o := Options{Root: root, Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("release-race", "gpt-6.10-terra", filepath.Join(t.TempDir(), "trace"))}}}
	finding := Run(context.Background(), s, c, o).Findings()[0]
	line := func(n int) *int { return &n }
	mine := Finding{ID: "rv-0123456789ab", Path: "other.go", StartLine: line(1), EndLine: line(2), Title: "another point"}
	list := SharedList{Sharing: true, Overrides: []FindingOverride{syncedFrom(finding, "theirs")}}
	approve := func() {
		t.Helper()
		if _, err := MergeSharedOverrides(root, testPlace, list); err != nil {
			t.Fatal(err)
		}
		if v := Run(context.Background(), s, c, o); v.Status != StatusClean {
			t.Fatalf("%+v", v)
		}
		if err := MarkReviewed(root, c.Tree); err != nil {
			t.Fatal(err)
		}
	}
	approve()
	overrides, err := LoadFindingOverrides(root)
	if err != nil || len(overrides) != 1 || overrides[0].Shared.SharedPlace != testPlace {
		t.Fatalf("overrides = %+v, %v", overrides, err)
	}
	// One the clone made and shared there stays the clone's everywhere.
	if err = changeOverrides(root, func(overrides []FindingOverride) ([]FindingOverride, bool) {
		return append(overrides, FindingOverride{ID: mine.ID, Finding: mine, Reason: "mine", Shared: &SharedOverride{Origin: OriginLocal, SharedPlace: testPlace}}), true
	}); err != nil {
		t.Fatal(err)
	}

	other := testPlace
	other.Workspace = "w2"
	// Without a list: it goes, and the approval that relied on it.
	removed, err := DropSyncedElsewhere(root, other)
	if err != nil || !slices.Equal(removed, []string{finding.ID}) {
		t.Fatalf("removed = %v, %v", removed, err)
	}
	if approved, err := Reviewed(root, c.Tree); err != nil || approved {
		t.Fatalf("the tree kept an approval that relied on another workspace's override: %v", err)
	}
	if overrides, _ = LoadFindingOverrides(root); len(overrides) != 1 || overrides[0].ID != mine.ID {
		t.Fatalf("overrides = %+v", overrides)
	}
	if removed, err = DropSyncedElsewhere(root, other); err != nil || removed != nil {
		t.Fatalf("second: %v, %v", removed, err)
	}

	// With a list that does not have it: the same.
	approve()
	undone := SharedList{Sharing: true, Undone: []SharedUndone{{Key: mine.ID}}}
	merge, err := MergeSharedOverrides(root, other, undone)
	if err != nil || !slices.Equal(merge.Removed, []string{finding.ID}) || merge.Undone != nil {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	if approved, _ := Reviewed(root, c.Tree); approved {
		t.Fatal("the tree kept its approval")
	}
	// The other workspace's undo of the same key is not of the clone's own.
	if overrides, _ = LoadFindingOverrides(root); len(overrides) != 1 || overrides[0].Shared.Undone {
		t.Fatalf("overrides = %+v", overrides)
	}

	// With a list that has it too: it is that workspace's now, and no tree
	// is approved on the strength of the old one.
	approve()
	merge, err = MergeSharedOverrides(root, other, list)
	if err != nil || !slices.Equal(merge.Removed, []string{finding.ID}) || !slices.Equal(merge.Added, []string{finding.ID}) {
		t.Fatalf("merge = %+v, %v", merge, err)
	}
	overrides, _ = LoadFindingOverrides(root)
	i := slices.IndexFunc(overrides, func(o FindingOverride) bool { return o.ID == finding.ID })
	if len(overrides) != 2 || i < 0 || overrides[i].Shared.SharedPlace != other || overrides[i].Trees != nil {
		t.Fatalf("overrides = %+v", overrides)
	}
	if approved, _ := Reviewed(root, c.Tree); approved {
		t.Fatal("the tree kept its approval")
	}
}

// An answered undo or share is the latest word: the list kept for a check
// that cannot reach the service must not go back on it.
func TestTheKeptListForgetsAnOverrideAfterALaterAnswer(t *testing.T) {
	root, _, _ := reviewRepo(t)
	line := func(n int) *int { return &n }
	one := Finding{ID: "rv-000000000001", Path: "a.go", StartLine: line(1), EndLine: line(2), Title: "one"}
	two := Finding{ID: "rv-000000000002", Path: "a.go", StartLine: line(5), EndLine: line(6), Title: "two"}
	// Nothing kept: nothing to do, and no file made.
	if err := ForgetCachedOverride(root, testPlace, one.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, found := LoadSharedCache(root, testPlace.Service, testPlace.Workspace, testPlace.RepoURL); found {
		t.Fatal("a cache appeared")
	}
	list := SharedList{Sharing: true, Overrides: []FindingOverride{syncedFrom(one, "r"), syncedFrom(two, "r")}, Undone: []SharedUndone{{Key: "rv-000000000003"}, {Key: "rv-000000000004"}}}
	if err := SaveSharedCache(root, SharedCache{Service: testPlace.Service, Workspace: testPlace.Workspace, RepoURL: testPlace.RepoURL, List: list}); err != nil {
		t.Fatal(err)
	}
	other := testPlace
	other.RepoURL = "https://github.com/acme/gadgets"
	for _, forget := range []struct {
		place  SharedPlace
		key    string
		undone bool
	}{{other, one.ID, true}, {testPlace, one.ID, true}, {testPlace, "rv-000000000004", false}} {
		if err := ForgetCachedOverride(root, forget.place, forget.key, forget.undone); err != nil {
			t.Fatal(err)
		}
	}
	cache, found := LoadSharedCache(root, testPlace.Service, testPlace.Workspace, testPlace.RepoURL)
	if !found || len(cache.List.Overrides) != 1 || cache.List.Overrides[0].ID != two.ID || len(cache.List.Undone) != 1 || cache.List.Undone[0].Key != "rv-000000000003" {
		t.Fatalf("cache = %+v %v", cache, found)
	}
	// A share the service took for an override the list still holds as it
	// was: the list is no longer kept.
	if err := ForgetCachedOverride(root, testPlace, two.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, found := LoadSharedCache(root, testPlace.Service, testPlace.Workspace, testPlace.RepoURL); found {
		t.Fatal("the superseded list was kept")
	}
}

// The workspace's list has no category, so a sync keeps the clone's own
// while the reason is the one it went with, and drops it with a new reason.
func TestSyncKeepsACategoryWithItsReason(t *testing.T) {
	o := FindingOverride{ID: "rv-0123456789ab", Reason: "real, deferred to #12", Category: CategoryDefer}
	if got := keptCategory(o, " real, deferred to #12"); got != CategoryDefer {
		t.Fatalf("same reason: %q", got)
	}
	// The share sends the reason on one line, and the list has it so.
	o.Reason = "real,\n  deferred to #12"
	if got := keptCategory(o, "real, deferred to #12"); got != CategoryDefer {
		t.Fatalf("normalized reason: %q", got)
	}
	if got := keptCategory(o, "another member's reason"); got != "" {
		t.Fatalf("replaced reason: %q", got)
	}
}
