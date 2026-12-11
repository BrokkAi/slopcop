package gitx

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestFilterCheckTreeClassificationAndPatchRoundTrip(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "exact.json", strings.Repeat("a", 500000))
	writeFile(t, root, "over.json", strings.Repeat("b", 500001))
	writeFile(t, root, "small.json", `{"before":true}`)
	writeFile(t, root, "settings.JSON", "small upper-case extension\n")
	writeFile(t, root, "source.go", strings.Repeat("s", 500001))
	writeFile(t, root, "host.JSONL", strings.Repeat("l", 500001))
	writeFile(t, root, "events.NDJSON", strings.Repeat("n", 500001))
	writeFile(t, root, "unchanged.json", strings.Repeat("u", 500001))
	writeFile(t, root, "delete.json", strings.Repeat("d", 500001))
	writeFile(t, root, "shrink.json", strings.Repeat("x", 500001))
	writeFile(t, root, "rename.json", strings.Repeat("r", 500001))
	writeFile(t, root, "json-rename.json", strings.Repeat("j", 500001))
	writeFile(t, root, "binary-exact.bin", "\x00"+strings.Repeat("e", 499999))
	writeFile(t, root, "binary-over.bin", "\x00"+strings.Repeat("o", 500000))
	writeFile(t, root, "staged.txt", "base\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")

	writeFile(t, root, "exact.json", strings.Repeat("z", 500000))
	writeFile(t, root, "over.json", strings.Repeat("c", 500000)) // A shrinking large JSON still exceeds the bound on the base side.
	writeFile(t, root, "small.json", `{"after":true}`)
	writeFile(t, root, "settings.JSON", strings.Repeat("U", 500001))
	writeFile(t, root, "source.go", strings.Repeat("t", 500002))
	writeFile(t, root, "host.JSONL", "small log now\n")
	writeFile(t, root, "events.NDJSON", strings.Repeat("N", 500002))
	if err := os.Remove(filepath.Join(root, "delete.json")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "shrink.json", "small now\n")
	if err := os.Rename(filepath.Join(root, "rename.json"), filepath.Join(root, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "json-rename.json"), filepath.Join(root, "json-renamed.JSON")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "binary-exact.bin", "\x00"+strings.Repeat("f", 499999))
	writeFile(t, root, "binary-over.bin", "\x00"+strings.Repeat("p", 500000))
	writeFile(t, root, "added.json", strings.Repeat("a", 500001))
	writeFile(t, root, "staged.txt", "staged version\n")
	git(t, root, "add", "staged.txt")
	writeFile(t, root, "staged.txt", "worktree version\n")

	indexBefore := git(t, root, "ls-files", "-s")
	cachedBefore := git(t, root, "diff", "--cached")
	statusBefore := git(t, root, "status", "--porcelain")
	snapshot, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	result, err := FilterCheckTree(root, base, snapshot.Tree, nil, nil)
	if err != nil {
		t.Fatalf("FilterCheckTree: %v", err)
	}
	if result.Tree == snapshot.Tree {
		t.Fatal("large changed data files should produce a filtered tree")
	}
	if got := git(t, root, "ls-files", "-s"); got != indexBefore {
		t.Errorf("user index changed:\n%s\nvs\n%s", indexBefore, got)
	}
	if got := git(t, root, "diff", "--cached"); got != cachedBefore {
		t.Errorf("cached diff changed:\n%s\nvs\n%s", cachedBefore, got)
	}
	if got := git(t, root, "status", "--porcelain"); got != statusBefore {
		t.Errorf("worktree status changed:\n%s\nvs\n%s", statusBefore, got)
	}
	if got := readFile(t, root, "staged.txt"); got != "worktree version\n" {
		t.Errorf("worktree file changed to %q", got)
	}
	if got := git(t, root, "show", snapshot.Tree+":over.json"); len(got) != 500000 {
		t.Errorf("captured snapshot was mutated: over.json size %d", len(got))
	}

	wantOmitted := map[string]struct {
		bytes  int64
		reason string
	}{
		"over.json":         {500001, "large-json"},
		"settings.JSON":     {500001, "large-json"},
		"host.JSONL":        {500001, "large-json"},
		"events.NDJSON":     {500002, "large-json"},
		"delete.json":       {500001, "large-json"},
		"shrink.json":       {500001, "large-json"},
		"rename.json":       {500001, "large-json"},
		"renamed.txt":       {500001, "large-json"},
		"json-rename.json":  {500001, "large-json"},
		"json-renamed.JSON": {500001, "large-json"},
		"binary-over.bin":   {500001, "large-binary"},
		"added.json":        {500001, "large-json"},
	}
	if len(result.OmittedFiles) != len(wantOmitted) {
		t.Fatalf("omitted files = %+v; want %d entries", result.OmittedFiles, len(wantOmitted))
	}
	for _, omitted := range result.OmittedFiles {
		want, ok := wantOmitted[omitted.Path]
		if !ok {
			t.Errorf("unexpected omitted path: %+v", omitted)
			continue
		}
		if omitted.Bytes != want.bytes || omitted.Reason != want.reason {
			t.Errorf("omitted %q = %+v; want bytes=%d reason=%q", omitted.Path, omitted, want.bytes, want.reason)
		}
		delete(wantOmitted, omitted.Path)
	}
	for name := range wantOmitted {
		t.Errorf("missing omitted path %q", name)
	}
	if got := git(t, root, "diff", "--name-only", "-z", "--no-renames", base, result.Tree); strings.Contains(got, "unchanged.json") {
		t.Error("unchanged large JSON must not be omitted or changed")
	}

	change, err := TreePatch(root, base, result.Tree)
	if err != nil {
		t.Fatalf("TreePatch: %v", err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	cloneFixture(t, root, clone, "--no-hardlinks")
	git(t, clone, "checkout", "-q", base)
	apply := exec.Command("git", "-C", clone, "apply", "--binary", "-")
	apply.Stdin = bytes.NewReader(change.Patch)
	if output, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply filtered patch: %v\n%s", err, output)
	}
	for name, want := range map[string]string{
		"exact.json":       strings.Repeat("z", 500000),
		"over.json":        strings.Repeat("b", 500001),
		"small.json":       `{"after":true}`,
		"settings.JSON":    "small upper-case extension\n",
		"source.go":        strings.Repeat("t", 500002),
		"host.JSONL":       strings.Repeat("l", 500001),
		"events.NDJSON":    strings.Repeat("n", 500001),
		"unchanged.json":   strings.Repeat("u", 500001),
		"delete.json":      strings.Repeat("d", 500001),
		"shrink.json":      strings.Repeat("x", 500001),
		"rename.json":      strings.Repeat("r", 500001),
		"json-rename.json": strings.Repeat("j", 500001),
		"binary-exact.bin": "\x00" + strings.Repeat("f", 499999),
		"binary-over.bin":  "\x00" + strings.Repeat("o", 500000),
		"staged.txt":       "worktree version\n",
	} {
		if got := readFile(t, clone, name); got != want {
			at := firstDifferentByte(got, want)
			start := at - 4
			if start < 0 {
				start = 0
			}
			end := at + 5
			if end > len(got) {
				end = len(got)
			}
			wantEnd := at + 5
			if wantEnd > len(want) {
				wantEnd = len(want)
			}
			t.Errorf("applied %s differs at byte %d: got %d bytes (%q), want %d bytes (%q)", name, at, len(got), got[start:end], len(want), want[start:wantEnd])
		}
	}
	for _, name := range []string{"renamed.txt", "json-renamed.JSON", "added.json"} {
		if _, err := os.Stat(filepath.Join(clone, name)); !os.IsNotExist(err) {
			t.Errorf("filtered patch unexpectedly created %s (stat err %v)", name, err)
		}
	}
}

func TestFilterCheckTreeIncludesExactGlobAndRenamePaths(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "literal[1].json", strings.Repeat("a", 500001))
	writeFile(t, root, "literal1.json", strings.Repeat("b", 500001))
	writeFile(t, root, "src/a.json", strings.Repeat("c", 500001))
	writeFile(t, root, "src/deep/b.json", strings.Repeat("d", 500001))
	writeFile(t, root, "rename-source.json", strings.Repeat("e", 500001))
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	writeFile(t, root, "literal[1].json", strings.Repeat("A", 500001))
	writeFile(t, root, "literal1.json", strings.Repeat("B", 500001))
	writeFile(t, root, "src/a.json", strings.Repeat("C", 500001))
	writeFile(t, root, "src/deep/b.json", strings.Repeat("D", 500001))
	if err := os.Rename(filepath.Join(root, "rename-source.json"), filepath.Join(root, "rename-destination.txt")); err != nil {
		t.Fatal(err)
	}
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}

	defaultResult, err := FilterCheckTree(root, base, target.Tree, nil, nil)
	if err != nil {
		t.Fatalf("FilterCheckTree default: %v", err)
	}
	if len(defaultResult.OmittedFiles) != 6 {
		t.Fatalf("default omitted paths = %+v; want all six large JSON rename endpoints and files", defaultResult.OmittedFiles)
	}

	included, err := FilterCheckTree(root, base, target.Tree, nil, nil,
		"literal[1].json",        // exact path wins over glob metacharacter interpretation
		"src/**/*.json",          // Git globstar spans both src levels
		"rename-destination.txt", // either endpoint includes the whole detected rename
		"missing/**/*.json",      // a nonmatching include has no effect
	)
	if err != nil {
		t.Fatalf("FilterCheckTree with includes: %v", err)
	}
	gotOmitted := make(map[string]bool)
	for _, omitted := range included.OmittedFiles {
		gotOmitted[omitted.Path] = true
	}
	for _, name := range []string{"rename-source.json", "rename-destination.txt"} {
		if gotOmitted[name] {
			t.Errorf("included path %q or its rename partner was omitted", name)
		}
	}
	for _, name := range []string{"literal[1].json", "src/a.json", "src/deep/b.json"} {
		if gotOmitted[name] {
			t.Errorf("include pattern failed to exempt %q", name)
		}
	}
	if len(gotOmitted) != 1 || !gotOmitted["literal1.json"] {
		t.Errorf("omitted paths after includes = %v; want only literal1.json", gotOmitted)
	}

	nonmatch, err := FilterCheckTree(root, base, target.Tree, nil, nil, "absent/**/*.ndjson")
	if err != nil {
		t.Fatalf("FilterCheckTree with nonmatching include: %v", err)
	}
	if len(nonmatch.OmittedFiles) != len(defaultResult.OmittedFiles) {
		t.Errorf("nonmatching include changed filtering: %+v vs %+v", nonmatch.OmittedFiles, defaultResult.OmittedFiles)
	}
}

func TestFilterCheckTreeUnusualPaths(t *testing.T) {
	root := initRepo(t)
	jsonPath := "space tab\tnewline\ncolon:glob[abc]*.json"
	binaryPath := "binary\tname\n:[]*.bin"
	if runtime.GOOS == "windows" {
		// Win32 filenames cannot contain tabs, newlines, colons or stars.
		// Keep the integration case on real supported paths; parser coverage
		// below exercises every byte on all platforms without filesystem I/O.
		jsonPath = "space glob[abc].json"
		binaryPath = "binary name[].bin"
	}
	writeFile(t, root, jsonPath, "old-json-"+strings.Repeat("j", 500001))
	writeFile(t, root, binaryPath, "\x00old-binary-"+strings.Repeat("b", 500001))
	writeFile(t, root, "kept.txt", "before\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	writeFile(t, root, jsonPath, "new-json-"+strings.Repeat("J", 500001))
	writeFile(t, root, binaryPath, "\x00new-binary-"+strings.Repeat("B", 500001))
	writeFile(t, root, "kept.txt", "after\n")
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}

	filtered, err := FilterCheckTree(root, base, target.Tree, nil, nil)
	if err != nil {
		t.Fatalf("FilterCheckTree: %v", err)
	}
	got := make(map[string]OmittedFile)
	for _, omitted := range filtered.OmittedFiles {
		got[omitted.Path] = omitted
	}
	if len(got) != 2 || got[jsonPath].Reason != "large-json" || got[jsonPath].Bytes != 500010 ||
		got[binaryPath].Reason != "large-binary" || got[binaryPath].Bytes != 500013 {
		t.Fatalf("omitted unusual paths = %+v", filtered.OmittedFiles)
	}

	// A literal include must work even when the actual path contains Git
	// pathspec metacharacters, a colon, a tab, and a newline.
	included, err := FilterCheckTree(root, base, target.Tree, nil, nil, jsonPath)
	if err != nil {
		t.Fatalf("FilterCheckTree exact unusual include: %v", err)
	}
	if len(included.OmittedFiles) != 1 || included.OmittedFiles[0].Path != binaryPath {
		t.Errorf("exact unusual include omitted %+v; want only %q", included.OmittedFiles, binaryPath)
	}

	change, err := TreePatch(root, base, filtered.Tree)
	if err != nil {
		t.Fatalf("TreePatch: %v", err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	cloneFixture(t, root, clone, "--no-hardlinks")
	git(t, clone, "checkout", "-q", base)
	apply := exec.Command("git", "-C", clone, "apply", "--binary", "-")
	apply.Stdin = bytes.NewReader(change.Patch)
	if output, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply filtered patch: %v\n%s", err, output)
	}
	if got := readFile(t, clone, jsonPath); got != "old-json-"+strings.Repeat("j", 500001) {
		t.Errorf("filtered JSON path content changed, size %d", len(got))
	}
	if got := readFile(t, clone, binaryPath); got != "\x00old-binary-"+strings.Repeat("b", 500001) {
		t.Errorf("filtered binary path content changed, size %d", len(got))
	}
	if got := readFile(t, clone, "kept.txt"); got != "after\n" {
		t.Errorf("kept.txt = %q", got)
	}
}

func TestCheckTreeParsersPreserveControlCharacters(t *testing.T) {
	name := "space tab\tnewline\ncolon:glob[abc]*.json"
	stat, err := parseNumstat([]byte("-\t-\t" + name + "\x00"))
	if err != nil || len(stat) != 1 || !stat[name] {
		t.Fatalf("numstat lost unusual path: %v %v", stat, err)
	}
	oldObject, newObject := strings.Repeat("a", 40), strings.Repeat("b", 40)
	raw := []byte(":100644 100644 " + oldObject + " " + newObject + " M\x00" + name + "\x00")
	changes, objects, err := parseRawChanges(raw, stat)
	if err != nil || len(changes) != 1 || changes[0].path != name || !changes[0].binaryFile || len(objects) != 2 {
		t.Fatalf("raw diff lost unusual path: %+v %v %v", changes, objects, err)
	}
}

func TestFilterCheckTreeDirectoryFileTransitionRequiresInclude(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "large.json", strings.Repeat("j", 500001))
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(root, "large.json")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "large.json/main.go", "package main\n")
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}

	if _, err := FilterCheckTree(root, base, target.Tree, nil, nil); err == nil || !strings.Contains(err.Error(), "--include") {
		t.Fatalf("FilterCheckTree error = %v; want an actionable file/directory conflict with --include remedy", err)
	}
	withInclude, err := FilterCheckTree(root, base, target.Tree, nil, nil, "large.json/main.go")
	if err != nil {
		t.Fatalf("FilterCheckTree with transition include: %v", err)
	}
	if withInclude.Tree != target.Tree || len(withInclude.OmittedFiles) != 0 {
		t.Errorf("including one transition side must retain the complete captured transition: %+v", withInclude)
	}
}

func firstDifferentByte(a, b string) int {
	limit := len(a)
	if len(b) < limit {
		limit = len(b)
	}
	for i := 0; i < limit; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return limit
}

func TestFilterCheckTreeLeavesOutExcludedPaths(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "records/a.json", `{"a":1}`)
	writeFile(t, root, "records/b.json", strings.Repeat("b", 500001))
	writeFile(t, root, "records/moved.txt", "moved out\n")
	writeFile(t, root, "src/main.go", "package main\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	for _, name := range []string{"records/a.json", "records/b.json"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(filepath.Join(root, "records/moved.txt"), filepath.Join(root, "src/moved.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "records/new.json", `{"new":true}`)
	writeFile(t, root, "src/main.go", "package main\n\nfunc main() {}\n")
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	var asked []string
	exclude := func(paths []string) (map[string]bool, error) {
		asked = paths
		excluded := map[string]bool{}
		for _, name := range paths {
			excluded[name] = strings.HasPrefix(name, "records/")
		}
		return excluded, nil
	}

	// --include overrides only the size filter, never an exclusion.
	result, err := FilterCheckTree(root, base, target.Tree, exclude, nil, "records/b.json")
	if err != nil {
		t.Fatalf("FilterCheckTree: %v", err)
	}
	if len(asked) != 6 {
		t.Errorf("exclude was asked about %q; want the six changed paths", asked)
	}
	want := []OmittedFile{
		{Path: "records/a.json", Bytes: 7, Reason: OmittedExcluded},
		{Path: "records/b.json", Bytes: 500001, Reason: OmittedExcluded},
		{Path: "records/moved.txt", Bytes: 10, Reason: OmittedExcluded},
		{Path: "records/new.json", Bytes: 12, Reason: OmittedExcluded},
	}
	if len(result.OmittedFiles) != len(want) {
		t.Fatalf("omitted = %+v; want %+v", result.OmittedFiles, want)
	}
	for i := range want {
		if result.OmittedFiles[i] != want[i] {
			t.Errorf("omitted[%d] = %+v; want %+v", i, result.OmittedFiles[i], want[i])
		}
	}
	if got := git(t, root, "diff", "--name-only", "--no-renames", base, result.Tree); got != "src/main.go\nsrc/moved.txt" {
		t.Errorf("filtered change = %q; want only the paths outside records/", got)
	}
	if want := []string{"records/b.json"}; !reflect.DeepEqual(result.Reincluded, want) {
		t.Errorf("reincluded = %q; want %q", result.Reincluded, want)
	}

	// The review tree lets --include bring an excluded path back, and only
	// the paths it names.
	review, err := FilterReviewTree(root, base, target.Tree, exclude, []string{"records/*.json"}, nil)
	if err != nil {
		t.Fatalf("FilterReviewTree: %v", err)
	}
	if want := []string{"records/a.json", "records/b.json", "records/new.json"}; !reflect.DeepEqual(review.Reincluded, want) {
		t.Errorf("review reincluded = %q; want %q", review.Reincluded, want)
	}
	if want := []OmittedFile{{Path: "records/moved.txt", Bytes: 10, Reason: OmittedExcluded}}; !reflect.DeepEqual(review.OmittedFiles, want) {
		t.Errorf("review omitted = %+v; want %+v", review.OmittedFiles, want)
	}
	if got := git(t, root, "diff", "--name-only", "--no-renames", base, review.Tree); got != "records/a.json\nrecords/b.json\nrecords/new.json\nsrc/main.go\nsrc/moved.txt" {
		t.Errorf("review change = %q; want the included records and the paths outside records/", got)
	}

	// [review] include brings excluded paths back the same way, but leaves
	// the size filter as it is: records/b.json stays out, unread.
	review, err = FilterReviewTree(root, base, target.Tree, exclude, nil, []string{"records/*.json"})
	if err != nil {
		t.Fatalf("FilterReviewTree with [review] include: %v", err)
	}
	if want := []string{"records/a.json", "records/new.json"}; !reflect.DeepEqual(review.Reincluded, want) {
		t.Errorf("[review] include reincluded = %q; want %q", review.Reincluded, want)
	}
	if want := []OmittedFile{
		{Path: "records/b.json", Bytes: 500001, Reason: "large-json"},
		{Path: "records/moved.txt", Bytes: 10, Reason: OmittedExcluded},
	}; !reflect.DeepEqual(review.OmittedFiles, want) {
		t.Errorf("[review] include omitted = %+v; want %+v", review.OmittedFiles, want)
	}
}

// Including one path of a rename the exclusions cover whole brings the
// complete rename into the review.
func TestFilterReviewTreeKeepsAnIncludedExcludedRenameWhole(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "research/old.py", strings.Repeat("print('probe')\n", 20))
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	if err := os.Rename(filepath.Join(root, "research/old.py"), filepath.Join(root, "research/new.py")); err != nil {
		t.Fatal(err)
	}
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	all := func(paths []string) (map[string]bool, error) {
		excluded := map[string]bool{}
		for _, name := range paths {
			excluded[name] = true
		}
		return excluded, nil
	}
	result, err := FilterReviewTree(root, base, target.Tree, all, []string{"research/old.py"}, nil)
	if err != nil {
		t.Fatalf("FilterReviewTree: %v", err)
	}
	if want := []string{"research/new.py", "research/old.py"}; !reflect.DeepEqual(result.Reincluded, want) || len(result.OmittedFiles) != 0 || result.Tree != target.Tree {
		t.Errorf("review = %+v; want the complete rename reincluded", result)
	}
}

// Including one path of an excluded file/directory transition reports the
// whole transition reincluded, as the review reads it whole.
func TestFilterTreeReincludesAWholeExcludedTransition(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "research/item/old.py", "old\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	if err := os.RemoveAll(filepath.Join(root, "research/item")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "research/item", "a file now\n")
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	all := func(paths []string) (map[string]bool, error) {
		excluded := map[string]bool{}
		for _, name := range paths {
			excluded[name] = true
		}
		return excluded, nil
	}
	want := []string{"research/item", "research/item/old.py"}
	review, err := FilterReviewTree(root, base, target.Tree, all, []string{"research/item/old.py"}, nil)
	if err != nil || review.Tree != target.Tree || !reflect.DeepEqual(review.Reincluded, want) {
		t.Errorf("review = %+v, %v; want the whole transition reincluded", review, err)
	}
	check, err := FilterCheckTree(root, base, target.Tree, all, nil, "research/item/old.py")
	if err != nil || len(check.OmittedFiles) != 2 || !reflect.DeepEqual(check.Reincluded, want) {
		t.Errorf("check = %+v, %v; want the whole transition left out and reported reincluded", check, err)
	}
}

// A transition the review reincludes only through a rename keeps its large
// files too, rather than failing to restore part of it.
func TestFilterReviewTreeKeepsALargeReincludedTransition(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "research/item/old.py", strings.Repeat("print('probe')\n", 20))
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	if err := os.Rename(filepath.Join(root, "research/item/old.py"), filepath.Join(root, "research/old.py")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "research/item")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "research/item", "\x00"+strings.Repeat("b", 500001))
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	all := func(paths []string) (map[string]bool, error) {
		excluded := map[string]bool{}
		for _, name := range paths {
			excluded[name] = true
		}
		return excluded, nil
	}
	review, err := FilterReviewTree(root, base, target.Tree, all, []string{"research/old.py"}, nil)
	if err != nil || review.Tree != target.Tree || len(review.OmittedFiles) != 0 {
		t.Errorf("review = %+v, %v; want the whole change kept", review, err)
	}

	// [review] include does not take it past the size filter: the transition
	// stays out whole, and only the renamed file outside it comes back.
	review, err = FilterReviewTree(root, base, target.Tree, all, nil, []string{"research/**/*.py"})
	if err != nil {
		t.Fatalf("FilterReviewTree with [review] include: %v", err)
	}
	if want := []string{"research/old.py"}; !reflect.DeepEqual(review.Reincluded, want) {
		t.Errorf("[review] include reincluded = %q; want %q", review.Reincluded, want)
	}
	if got := git(t, root, "diff", "--name-only", "--no-renames", base, review.Tree); got != "research/old.py" {
		t.Errorf("[review] include review change = %q; want only research/old.py", got)
	}
	// The large file keeps its size reason: it is in the review's scope,
	// unread, not merely excluded.
	if !slices.Contains(review.OmittedFiles, OmittedFile{Path: "research/item", Bytes: 500002, Reason: "large-binary"}) {
		t.Errorf("[review] include omitted = %+v; want research/item left out by size", review.OmittedFiles)
	}
}

// Review paths, the files [review] non_code matched, come back into the
// review tree like the ones [review] include matches: named exactly, with no
// glob read into a name, and still under the size filter.
func TestFilterReviewTreeKeepsNamedReviewPaths(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "main.go", "package main\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	writeFile(t, root, "docs/guide.md", "guide\n")
	writeFile(t, root, "docs/[draft].md", "draft\n")
	writeFile(t, root, "docs/d.md", "d\n")
	writeFile(t, root, "docs/dump.json", `{"x":"`+strings.Repeat("x", 500001)+`"}`)
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	docs := func(paths []string) (map[string]bool, error) {
		excluded := map[string]bool{}
		for _, name := range paths {
			excluded[name] = strings.HasPrefix(name, "docs/")
		}
		return excluded, nil
	}
	review, err := FilterReviewTree(root, base, target.Tree, docs, nil, nil, "docs/guide.md", "docs/[draft].md", "docs/dump.json")
	if err != nil {
		t.Fatalf("FilterReviewTree: %v", err)
	}
	// docs/[draft].md is a name, not the glob that would match docs/d.md.
	if want := []string{"docs/[draft].md", "docs/guide.md"}; !reflect.DeepEqual(review.Reincluded, want) {
		t.Errorf("reincluded = %q; want %q", review.Reincluded, want)
	}
	if got := strings.Fields(git(t, root, "-c", "core.quotePath=false", "diff", "--name-only", "--no-renames", base, review.Tree)); !reflect.DeepEqual(got, []string{"docs/[draft].md", "docs/guide.md"}) {
		t.Errorf("review change = %q; want the two named files", got)
	}
	if !slices.Contains(review.OmittedFiles, OmittedFile{Path: "docs/dump.json", Bytes: 500009, Reason: "large-json"}) ||
		!slices.Contains(review.OmittedFiles, OmittedFile{Path: "docs/d.md", Bytes: 2, Reason: OmittedExcluded}) {
		t.Errorf("omitted = %+v; want docs/dump.json left out by size and docs/d.md excluded", review.OmittedFiles)
	}
	// The check tree ignores them: the service leaves excluded paths out.
	check, err := FilterCheckTree(root, base, target.Tree, docs, nil)
	if err != nil || len(check.OmittedFiles) != 4 {
		t.Errorf("check = %+v, %v; want all four docs files left out", check, err)
	}
}

func TestFilterCheckTreeSendsAPartlyExcludedTransitionWhole(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "data", "a file\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(root, "data")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "data/main.go", "package main\n")
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	partly := func([]string) (map[string]bool, error) { return map[string]bool{"data": true}, nil }
	result, err := FilterCheckTree(root, base, target.Tree, partly, nil)
	if err != nil || result.Tree != target.Tree || len(result.OmittedFiles) != 0 {
		t.Errorf("partly excluded transition = %+v, %v; want it sent whole", result, err)
	}
	whole := func([]string) (map[string]bool, error) {
		return map[string]bool{"data": true, "data/main.go": true}, nil
	}
	result, err = FilterCheckTree(root, base, target.Tree, whole, nil)
	if err != nil || len(result.OmittedFiles) != 2 {
		t.Fatalf("wholly excluded transition = %+v, %v; want both sides left out", result, err)
	}
	if got := git(t, root, "rev-parse", result.Tree+"^{tree}"); got != git(t, root, "rev-parse", base+"^{tree}") {
		t.Errorf("wholly excluded transition left a change: %s", git(t, root, "diff", "--stat", base, result.Tree))
	}
}

// The hosted check keeps an excluded lockfile for its dependency check, past
// the data size filter too, when its patch is within
// MaxCheckLockfilePatchBytes; the review leaves it out as it leaves out any
// excluded file. Without exclusions, a large lockfile is kept the same way.
func TestFilterCheckTreeKeepsExcludedLockfilesForTheDependencyCheck(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "Cargo.lock", "version = 3\n")
	writeFile(t, root, "web/package-lock.json", `{"lockfileVersion":3}`)
	writeFile(t, root, "huge/package-lock.json", `{"lockfileVersion":3}`)
	writeFile(t, root, "node_modules/dep/package-lock.json", `{"lockfileVersion":3}`)
	writeFile(t, root, "generated.json", `{}`)
	writeFile(t, root, "src/main.go", "package main\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	writeFile(t, root, "Cargo.lock", "version = 3\n\n[[package]]\nname = \"smallvec\"\n")
	writeFile(t, root, "web/package-lock.json", `{"lockfileVersion":3,"pad":"`+strings.Repeat("p", int(MaxCheckDataBytes))+`"}`)
	huge := `{"pad":"` + strings.Repeat("h", int(MaxCheckLockfilePatchBytes)) + `"}`
	writeFile(t, root, "huge/package-lock.json", huge)
	writeFile(t, root, "node_modules/dep/package-lock.json", `{"lockfileVersion":2}`)
	writeFile(t, root, "generated.json", `{"changed":true}`)
	writeFile(t, root, "src/main.go", "package main\n\nfunc main() {}\n")
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	exclude := func(paths []string) (map[string]bool, error) {
		excluded := map[string]bool{}
		for _, name := range paths {
			excluded[name] = name != "src/main.go"
		}
		return excluded, nil
	}

	result, err := FilterCheckTree(root, base, target.Tree, exclude, nil)
	if err != nil {
		t.Fatalf("FilterCheckTree: %v", err)
	}
	if want := []string{"Cargo.lock", "web/package-lock.json"}; !reflect.DeepEqual(result.Dependencies, want) {
		t.Errorf("dependencies = %q; want %q", result.Dependencies, want)
	}
	if want := []string{"huge/package-lock.json"}; !reflect.DeepEqual(result.UnsentDependencies, want) {
		t.Errorf("unsent dependencies = %q; want %q", result.UnsentDependencies, want)
	}
	if result.OnlyDependencies || len(result.LargeLockfiles) != 0 {
		t.Errorf("only dependencies = %v, large lockfiles = %q; want false and none", result.OnlyDependencies, result.LargeLockfiles)
	}
	var omitted []string
	for _, file := range result.OmittedFiles {
		if file.Reason != OmittedExcluded {
			t.Errorf("%s omitted as %q; want %q", file.Path, file.Reason, OmittedExcluded)
		}
		omitted = append(omitted, file.Path)
	}
	if want := []string{"generated.json", "huge/package-lock.json", "node_modules/dep/package-lock.json"}; !reflect.DeepEqual(omitted, want) {
		t.Errorf("omitted = %q; want %q", omitted, want)
	}
	if got := git(t, root, "diff", "--name-only", "--no-renames", base, result.Tree); got != "Cargo.lock\nsrc/main.go\nweb/package-lock.json" {
		t.Errorf("filtered change = %q; want the two lockfiles and src/main.go", got)
	}

	review, err := FilterReviewTree(root, base, target.Tree, exclude, nil, nil)
	if err != nil {
		t.Fatalf("FilterReviewTree: %v", err)
	}
	if len(review.Dependencies) != 0 || len(review.LargeLockfiles) != 0 {
		t.Errorf("review dependencies = %q, large = %q; want none", review.Dependencies, review.LargeLockfiles)
	}
	if got := git(t, root, "diff", "--name-only", "--no-renames", base, review.Tree); got != "src/main.go" {
		t.Errorf("review change = %q; want only src/main.go", got)
	}

	// Without exclusions the large lockfile is sent past the size filter and
	// listed apart; the one whose patch is over the bound stays out as large.
	result, err = FilterCheckTree(root, base, target.Tree, nil, nil)
	if err != nil {
		t.Fatalf("FilterCheckTree without exclusions: %v", err)
	}
	if want := []string{"web/package-lock.json"}; !reflect.DeepEqual(result.LargeLockfiles, want) || len(result.Dependencies) != 0 || result.OnlyDependencies {
		t.Errorf("large lockfiles = %q, dependencies = %q; want %q alone", result.LargeLockfiles, result.Dependencies, want)
	}
	if want := []OmittedFile{{Path: "huge/package-lock.json", Bytes: int64(len(huge)), Reason: "large-json"}}; !reflect.DeepEqual(result.OmittedFiles, want) || len(result.UnsentDependencies) != 0 {
		t.Errorf("omitted = %+v, unsent = %q; want %+v", result.OmittedFiles, result.UnsentDependencies, want)
	}
}

func TestIsDependencyLockfile(t *testing.T) {
	for name, want := range map[string]bool{
		"Cargo.lock":                         true,
		"crates/a/Cargo.lock":                true,
		"package-lock.json":                  true,
		"apps/web/package-lock.json":         true,
		"node_modules/x/package-lock.json":   false,
		"a/node_modules/x/Cargo.lock":        false,
		"Cargo.lock.bak":                     false,
		"package.json":                       false,
		"svc/go.mod":                         true,
		"go.work":                            true,
		"poetry.lock":                        true,
		"yarn.lock":                          true,
		"apps/web/pnpm-lock.yaml":            true,
		"bun.lock":                           true,
		"bun.lockb":                          true,
		"node_modules/x/yarn.lock":           false,
		"yarn.lock.orig":                     false,
		".npmrc":                             false,
		"pdm.lock":                           true,
		"requirements.txt":                   true,
		"svc/requirements-dev.txt":           true,
		"requirements/base.txt":              true,
		"svc/requirements/test.txt":          true,
		"requirements/nested/x.txt":          false,
		"constraints.txt":                    false,
		"requirements/constraints.txt":       false,
		"requirements-Constraint.txt":        false,
		"requirements.in":                    false,
		"Requirements.txt":                   false,
		"notes.txt":                          false,
		".venv/lib/requirements.txt":         false,
		"x/site-packages/a/requirements.txt": false,
		"node_modules/x/requirements.txt":    false,
		".venv/poetry.lock":                  false,
		"x/.tox/py/uv.lock":                  false,
		".venv/Cargo.lock":                   true,
	} {
		if got := IsDependencyLockfile(name); got != want {
			t.Errorf("IsDependencyLockfile(%q) = %v; want %v", name, got, want)
		}
	}
}

// A moved excluded lockfile is sent whole, both paths, and a tree that
// changes nothing else changes only dependencies.
func TestFilterCheckTreeSendsAMovedExcludedLockfile(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "Cargo.lock", strings.Repeat("# lock\n", 100))
	writeFile(t, root, "notes.txt", "notes\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(root, "crate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "Cargo.lock"), filepath.Join(root, "crate/Cargo.lock")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "notes.txt", "more notes\n")
	target, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	exclude := func(paths []string) (map[string]bool, error) {
		excluded := map[string]bool{}
		for _, name := range paths {
			excluded[name] = true
		}
		return excluded, nil
	}
	result, err := FilterCheckTree(root, base, target.Tree, exclude, nil)
	if err != nil {
		t.Fatalf("FilterCheckTree: %v", err)
	}
	if want := []string{"Cargo.lock", "crate/Cargo.lock"}; !reflect.DeepEqual(result.Dependencies, want) || !result.OnlyDependencies {
		t.Errorf("dependencies = %q, only = %v; want %q alone", result.Dependencies, result.OnlyDependencies, want)
	}
	if got := git(t, root, "diff", "--name-only", "--no-renames", base, result.Tree); got != "Cargo.lock\ncrate/Cargo.lock" {
		t.Errorf("filtered change = %q; want the moved lockfile alone", got)
	}
}
