package gitx

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// MaxCheckDataBytes is the largest JSON-like or binary artifact sent with a
// check. Larger changed files stay in the captured tree but are omitted from
// the filtered patch tree.
const MaxCheckDataBytes int64 = 500000

// OmittedExcluded is the reason given for a changed path the repository's
// own exclusions keep out of every check.
const OmittedExcluded = "excluded"

// Excluder reports which of the changed paths the repository's own
// configuration keeps out of every check, so they need not be sent.
type Excluder func(paths []string) (map[string]bool, error)

// OmittedFile describes one changed path restored to its base-tree state.
type OmittedFile struct {
	Path   string
	Bytes  int64
	Reason string
}

// FilteredTree is a tree derived from a captured check tree, with selected
// large data files restored to their base-tree state.
type FilteredTree struct {
	Tree         string
	OmittedFiles []OmittedFile
	// Reincluded lists, sorted, the excluded paths that include named.
	// FilterReviewTree keeps them in Tree; FilterCheckTree leaves them out
	// as excluded all the same.
	Reincluded []string
	// Dependencies lists, sorted, the excluded lockfiles FilterCheckTree
	// keeps in Tree for the hosted dependency check (see
	// IsDependencyLockfile). They are not in OmittedFiles. FilterReviewTree
	// leaves them out as it leaves out any excluded path.
	Dependencies []string
	// LargeLockfiles lists, sorted, the lockfiles nothing excludes that
	// FilterCheckTree keeps in Tree past the MaxCheckDataBytes size filter,
	// for the dependency check. FilterReviewTree leaves them out as large.
	LargeLockfiles []string
	// OnlyDependencies says Tree changes nothing but Dependencies.
	OnlyDependencies bool
	// UnsentDependencies lists, sorted, the excluded lockfiles whose patch
	// would take the kept ones' over MaxCheckLockfilePatchBytes: they stay
	// out, so the dependency check does not read them.
	UnsentDependencies []string
}

type rawTreeChange struct {
	path       string
	oldMode    string
	oldObject  string
	newMode    string
	newObject  string
	oldBytes   int64
	newBytes   int64
	binaryFile bool
}

// FilterCheckTree makes a patch tree from an immutable captured tree. It
// classifies changed paths without creating a patch, then uses a private index
// to restore omitted paths to base: large data files, unless include names
// them, and the paths exclude, when set, reports, whatever include says. The
// caller's index and worktree are never changed, and tree itself remains the
// original captured snapshot. An excluded dependency lockfile is the one
// exception: when its patch is within MaxCheckLockfilePatchBytes it stays in
// the tree, past the size filter too, listed in Dependencies, unless
// pastName reports it. pastName, given the excluded lockfiles, reports the
// ones the exclusions keep out by more than a file-name pattern such as
// Cargo.lock or *.lock: under an excluded directory such as fixtures/**, or
// by a pattern with a path. Those stay out as excluded, so a fixture's
// lockfile yields no dependency finding. Nil reports none.
func FilterCheckTree(root, base, tree string, exclude, pastName Excluder, include ...string) (FilteredTree, error) {
	return filterTree(root, base, tree, exclude, pastName, false, include, nil, nil)
}

// FilterReviewTree is FilterCheckTree for the local review: include also
// keeps in the paths exclude reports, so a check can have its reviewers read
// files the repository keeps out of the hosted policies. reviewInclude, the
// repository's [review] include, does the same for the paths exclude
// reports, but leaves the size filter as it is. reviewPaths are changed
// paths treated as reviewInclude treats the ones it matches, named exactly:
// the files the repository's [review] non_code matched.
func FilterReviewTree(root, base, tree string, exclude Excluder, include, reviewInclude []string, reviewPaths ...string) (FilteredTree, error) {
	return filterTree(root, base, tree, exclude, nil, true, include, reviewInclude, reviewPaths)
}

func filterTree(root, base, tree string, exclude, pastName Excluder, includeExcluded bool, include, reviewInclude, reviewPaths []string) (FilteredTree, error) {
	includedPaths, err := resolveIncludedPaths(root, base, tree, include)
	if err != nil {
		return FilteredTree{}, err
	}
	reviewIncludedPaths, err := resolveIncludedPaths(root, base, tree, reviewInclude)
	if err != nil {
		return FilteredTree{}, err
	}
	for _, name := range reviewPaths {
		reviewIncludedPaths[name] = true
	}
	// Attributes must not decide this: a large text file marked binary would
	// otherwise be omitted from the check as a binary artifact.
	numstat, err := RunWithoutRepoAttributes(root,
		"-c", "core.quotePath=false",
		"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none",
		"--numstat", "-z", "--no-renames", base, tree,
	)
	if err != nil {
		return FilteredTree{}, err
	}
	binaryByPath, err := parseNumstat(numstat)
	if err != nil {
		return FilteredTree{}, err
	}
	if len(binaryByPath) == 0 {
		return FilteredTree{Tree: tree}, nil
	}

	raw, err := RunBytes(root, nil,
		"-c", "core.quotePath=false",
		"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none",
		"--raw", "--no-abbrev", "-z", "--no-renames", base, tree,
	)
	if err != nil {
		return FilteredTree{}, err
	}
	changes, objectIDs, err := parseRawChanges(raw, binaryByPath)
	if err != nil {
		return FilteredTree{}, err
	}
	sizes, err := objectSizes(root, objectIDs)
	if err != nil {
		return FilteredTree{}, err
	}
	for i := range changes {
		if changes[i].oldObject != "" {
			changes[i].oldBytes = sizes[changes[i].oldObject]
		}
		if changes[i].newObject != "" {
			changes[i].newBytes = sizes[changes[i].newObject]
		}
	}

	changeByPath := make(map[string]*rawTreeChange, len(changes))
	for i := range changes {
		changeByPath[changes[i].path] = &changes[i]
	}
	excluded := map[string]bool{}
	if exclude != nil {
		paths := make([]string, len(changes))
		for i := range changes {
			paths[i] = changes[i].path
		}
		if excluded, err = exclude(paths); err != nil {
			return FilteredTree{}, err
		}
	}
	var reincluded []string
	for name, ok := range excluded {
		if ok && (includedPaths[name] || reviewIncludedPaths[name]) {
			reincluded = append(reincluded, name)
			if includeExcluded {
				delete(excluded, name)
			}
		}
	}
	// The hosted check keeps an excluded lockfile, and one over the data size
	// filter, for its dependency check while their patches together stay
	// within MaxCheckLockfilePatchBytes, in path order; the service keeps an
	// excluded one away from its other policies itself. An excluded lockfile
	// pastName reports, such as one under fixtures/**, stays out: the
	// dependency check honours the exclusions but for a file-name pattern.
	// A lockfile in a file/directory transition follows the transition.
	dependencies := map[string]bool{}
	var unsent []string
	var keptBytes int64
	if !includeExcluded {
		inTransition := map[string]bool{}
		for _, group := range directoryFileChangeGroups(changes) {
			for _, name := range group {
				inTransition[name] = true
			}
		}
		pastNamed := map[string]bool{}
		if pastName != nil {
			var lockfiles []string
			for i := range changes {
				if name := changes[i].path; excluded[name] && IsDependencyLockfile(name) {
					lockfiles = append(lockfiles, name)
				}
			}
			if len(lockfiles) > 0 {
				if pastNamed, err = pastName(lockfiles); err != nil {
					return FilteredTree{}, err
				}
			}
		}
		for i := range changes {
			name := changes[i].path
			large := maxInt64(changes[i].oldBytes, changes[i].newBytes) > MaxCheckDataBytes
			if (!excluded[name] && !large) || inTransition[name] || !IsDependencyLockfile(name) || (excluded[name] && pastNamed[name]) {
				continue
			}
			size, err := pathPatchBytes(root, base, tree, name)
			if err != nil {
				return FilteredTree{}, err
			}
			if keptBytes+size <= MaxCheckLockfilePatchBytes {
				dependencies[name] = true
				keptBytes += size
			} else if excluded[name] {
				unsent = append(unsent, name)
			}
		}
		sort.Strings(unsent)
	}
	reasons := make(map[string]string)
	for i := range changes {
		change := &changes[i]
		if includedPaths[change.path] {
			continue
		}
		maxBytes := maxInt64(change.oldBytes, change.newBytes)
		if maxBytes <= MaxCheckDataBytes || dependencies[change.path] {
			continue
		}
		switch {
		case isJSONDataPath(change.path):
			reasons[change.path] = "large-json"
		case change.binaryFile:
			reasons[change.path] = "large-binary"
		}
	}

	// Git may recognize a rename even though the numstat classification above
	// deliberately disables renames. If one endpoint is omitted, omit the
	// other endpoint too so the filtered tree does not ship half a rename.
	renamePairs, err := detectedRenames(root, base, tree)
	if err != nil {
		return FilteredTree{}, err
	}
	// sizeOverride is the paths include, never reviewInclude, takes past the
	// size filter: the ones it names and the other path of their renames.
	sizeOverride := maps.Clone(includedPaths)
	// sizeKept is the review's paths in a transition reviewInclude named but
	// could not bring back past the size filter: they keep their size
	// reason, as unread files in the review's scope.
	sizeKept := map[string]bool{}
	for _, pair := range renamePairs {
		// Including either path of an excluded rename includes the
		// complete rename.
		if includedPaths[pair[0]] || includedPaths[pair[1]] || reviewIncludedPaths[pair[0]] || reviewIncludedPaths[pair[1]] {
			for _, name := range pair {
				if excluded[name] && !slices.Contains(reincluded, name) {
					reincluded = append(reincluded, name)
					if includeExcluded {
						delete(excluded, name)
					}
				}
			}
		}
		if includedPaths[pair[0]] || includedPaths[pair[1]] {
			delete(reasons, pair[0])
			delete(reasons, pair[1])
			sizeOverride[pair[0]], sizeOverride[pair[1]] = true, true
			continue
		}
		oldReason, newReason := reasons[pair[0]], reasons[pair[1]]
		if oldReason == "" && newReason == "" {
			continue
		}
		reason := oldReason
		if reason == "" || newReason == "large-json" {
			reason = newReason
		}
		if changeByPath[pair[0]] == nil || changeByPath[pair[1]] == nil {
			return FilteredTree{}, fmt.Errorf("git detected rename paths missing from no-renames diff: %q to %q", pair[0], pair[1])
		}
		reasons[pair[0]] = reason
		reasons[pair[1]] = reason
	}
	for _, group := range directoryFileChangeGroups(changes) {
		// Including one path of an excluded transition includes the whole
		// transition in the review, as restoring part of it cannot.
		if slices.ContainsFunc(group, func(name string) bool { return slices.Contains(reincluded, name) }) {
			for _, name := range group {
				if excluded[name] && !slices.Contains(reincluded, name) {
					reincluded = append(reincluded, name)
				}
			}
		}
		// reviewInclude leaves the size filter alone, so a transition only it
		// would bring back past the filter stays out whole.
		if !slices.ContainsFunc(group, func(name string) bool { return sizeOverride[name] }) &&
			slices.ContainsFunc(group, func(name string) bool { return reasons[name] != "" }) {
			for _, name := range group {
				if i := slices.Index(reincluded, name); i >= 0 {
					reincluded = slices.Delete(reincluded, i, i+1)
					excluded[name] = true
					if includeExcluded && reasons[name] != "" {
						sizeKept[name] = true
					}
				}
			}
		}
		// A transition the exclusions cover whole stays out whole; one they
		// cover in part is sent whole, as restoring part of it cannot.
		allExcluded := true
		for _, name := range group {
			allExcluded = allExcluded && excluded[name]
		}
		if allExcluded {
			continue
		}
		for _, name := range group {
			delete(excluded, name)
		}
		omittedPath := ""
		included := false
		for _, name := range group {
			if reasons[name] != "" && omittedPath == "" {
				omittedPath = name
			}
			// The review keeps a transition include brought back whole,
			// large files and all.
			if includedPaths[name] || (includeExcluded && sizeOverride[name]) {
				included = true
			}
		}
		if omittedPath == "" {
			continue
		}
		if !included {
			return FilteredTree{}, fmt.Errorf(
				"cannot omit %q while preserving a file/directory transition involving %q; rerun with --include %q to retain the complete transition",
				omittedPath, group[0], group[0],
			)
		}
		for _, name := range group {
			delete(reasons, name)
		}
	}

	sort.Strings(reincluded)

	// An excluded path is left out whatever its size. Only the review tree
	// lets include bring it back: the service reads the exclusions itself and
	// would leave it out of the hosted check anyway. An excluded lockfile is
	// kept for the dependency check.
	var kept []string
	for name, ok := range excluded {
		if !ok || changeByPath[name] == nil || sizeKept[name] {
			continue
		}
		if dependencies[name] && reasons[name] == "" {
			kept = append(kept, name)
			continue
		}
		reasons[name] = OmittedExcluded
	}
	sort.Strings(kept)
	// The large lockfiles kept that nothing excludes.
	var largeKept []string
	for name := range dependencies {
		if !excluded[name] && reasons[name] == "" {
			largeKept = append(largeKept, name)
		}
	}
	sort.Strings(largeKept)
	// A reincluded path the size filter still leaves out is not read: it
	// keeps its size reason, as an unread file in the review's scope.
	reincluded = slices.DeleteFunc(reincluded, func(name string) bool {
		return reasons[name] != "" && reasons[name] != OmittedExcluded
	})
	// The tree changes nothing but kept lockfiles when every other changed
	// path is restored to base.
	onlyDependencies := len(kept) > 0
	for i := range changes {
		name := changes[i].path
		onlyDependencies = onlyDependencies && (reasons[name] != "" || (dependencies[name] && excluded[name]))
	}
	if len(reasons) == 0 {
		return FilteredTree{Tree: tree, Reincluded: reincluded, Dependencies: kept, LargeLockfiles: largeKept, OnlyDependencies: onlyDependencies, UnsentDependencies: unsent}, nil
	}

	omitted := make([]OmittedFile, 0, len(reasons))
	paths := make([]string, 0, len(reasons))
	for name := range reasons {
		change := changeByPath[name]
		if change == nil {
			return FilteredTree{}, fmt.Errorf("omitted path missing from tree diff: %q", name)
		}
		omitted = append(omitted, OmittedFile{
			Path:   name,
			Bytes:  maxInt64(change.oldBytes, change.newBytes),
			Reason: reasons[name],
		})
		paths = append(paths, name)
	}
	sort.Slice(omitted, func(i, j int) bool { return omitted[i].Path < omitted[j].Path })
	sort.Strings(paths)

	filteredTree, err := restorePathsToBase(root, tree, paths, changeByPath)
	if err != nil {
		return FilteredTree{}, err
	}
	return FilteredTree{Tree: filteredTree, OmittedFiles: omitted, Reincluded: reincluded, Dependencies: kept, LargeLockfiles: largeKept, OnlyDependencies: onlyDependencies, UnsentDependencies: unsent}, nil
}

// directoryFileChangeGroups identifies no-renames diff paths that replace a
// file with a directory or a directory with a file. Such paths must be kept
// together: restoring only the omitted endpoint either conflicts in the
// index or drops the other side of the transition.
func directoryFileChangeGroups(changes []rawTreeChange) [][]string {
	byPath := make(map[string]*rawTreeChange, len(changes))
	parents := make(map[string]string)
	for i := range changes {
		byPath[changes[i].path] = &changes[i]
		parents[changes[i].path] = changes[i].path
	}
	var find func(string) string
	find = func(name string) string {
		parent := parents[name]
		if parent != name {
			parents[name] = find(parent)
		}
		return parents[name]
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parents[rb] = ra
			} else {
				parents[ra] = rb
			}
		}
	}
	for _, child := range changes {
		for separator := strings.IndexByte(child.path, '/'); separator >= 0; {
			ancestorPath := child.path[:separator]
			ancestor := byPath[ancestorPath]
			if ancestor != nil {
				fileToDirectory := ancestor.oldMode != "000000" && ancestor.newMode == "000000" &&
					child.oldMode == "000000" && child.newMode != "000000"
				directoryToFile := ancestor.oldMode == "000000" && ancestor.newMode != "000000" &&
					child.oldMode != "000000" && child.newMode == "000000"
				if fileToDirectory || directoryToFile {
					union(ancestorPath, child.path)
				}
			}
			next := strings.IndexByte(child.path[separator+1:], '/')
			if next < 0 {
				break
			}
			separator += next + 1
		}
	}
	grouped := make(map[string][]string)
	for name := range parents {
		root := find(name)
		grouped[root] = append(grouped[root], name)
	}
	var groups [][]string
	for _, group := range grouped {
		if len(group) < 2 {
			continue
		}
		sort.Strings(group)
		groups = append(groups, group)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i][0] < groups[j][0] })
	return groups
}

// resolveIncludedPaths selects only paths present in the captured base-to-tree
// diff. Each pattern is tried as an exact literal first, so metacharacters in
// a real filename cannot accidentally broaden an exact-path inclusion; when
// no literal path matches, Git's glob pathspec semantics are used.
// IncludedPaths is the changed paths between base and tree that patterns
// name, read as FilterReviewTree reads its include lists: each a literal
// path, or a glob when no changed path is that literal.
func IncludedPaths(root, base, tree string, patterns []string) (map[string]bool, error) {
	return resolveIncludedPaths(root, base, tree, patterns)
}

func resolveIncludedPaths(root, base, tree string, patterns []string) (map[string]bool, error) {
	included := make(map[string]bool)
	for _, pattern := range patterns {
		if pattern == "" {
			return nil, fmt.Errorf("include path must not be empty")
		}
		literal, err := diffPathspecMatches(root, base, tree, "literal", pattern)
		if err != nil {
			return nil, err
		}
		matches := literal
		if len(literal) == 0 {
			matches, err = diffPathspecMatches(root, base, tree, "glob", pattern)
			if err != nil {
				return nil, err
			}
		}
		for _, name := range matches {
			included[name] = true
		}
	}
	return included, nil
}

func diffPathspecMatches(root, base, tree, kind, pattern string) ([]string, error) {
	pathspec := ":(top," + kind + ")" + pattern
	output, err := RunBytes(root, nil,
		"-c", "core.quotePath=false",
		"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none",
		"--name-only", "-z", "--no-renames", base, tree, "--", pathspec,
	)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, name := range bytes.Split(output, []byte{0}) {
		if len(name) != 0 {
			paths = append(paths, string(name))
		}
	}
	return paths, nil
}

// parseNumstat returns the Git binary classification for each changed path.
// With -z and --no-renames, each NUL-delimited record is
// "added<TAB>deleted<TAB>path"; only the first two tabs are structural, so
// tabs, newlines, and other unusual bytes in the path remain intact.
func parseNumstat(output []byte) (map[string]bool, error) {
	binaryByPath := make(map[string]bool)
	for _, record := range bytes.Split(output, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		added, rest, ok := bytes.Cut(record, []byte{'\t'})
		if !ok {
			return nil, fmt.Errorf("malformed git numstat record: missing added count")
		}
		deleted, name, ok := bytes.Cut(rest, []byte{'\t'})
		if !ok || len(name) == 0 {
			return nil, fmt.Errorf("malformed git numstat record: missing path")
		}
		binary := bytes.Equal(added, []byte("-")) && bytes.Equal(deleted, []byte("-"))
		if !binary {
			if bytes.Equal(added, []byte("-")) || bytes.Equal(deleted, []byte("-")) {
				return nil, fmt.Errorf("malformed git numstat record for %q: only one count is binary", name)
			}
			if _, err := strconv.ParseInt(string(added), 10, 64); err != nil {
				return nil, fmt.Errorf("malformed git numstat added count for %q: %w", name, err)
			}
			if _, err := strconv.ParseInt(string(deleted), 10, 64); err != nil {
				return nil, fmt.Errorf("malformed git numstat deleted count for %q: %w", name, err)
			}
		}
		path := string(name)
		if _, exists := binaryByPath[path]; exists {
			return nil, fmt.Errorf("duplicate path in git numstat output: %q", path)
		}
		binaryByPath[path] = binary
	}
	return binaryByPath, nil
}

func parseRawChanges(output []byte, binaryByPath map[string]bool) ([]rawTreeChange, []string, error) {
	tokens := bytes.Split(output, []byte{0})
	changes := make([]rawTreeChange, 0, len(binaryByPath))
	objects := make([]string, 0, len(binaryByPath)*2)
	seen := make(map[string]bool, len(binaryByPath))
	for i := 0; i+1 < len(tokens); {
		metadata := tokens[i]
		name := tokens[i+1]
		i += 2
		fields := bytes.Fields(metadata)
		if len(fields) != 5 || len(fields[0]) < 2 || fields[0][0] != ':' || len(name) == 0 {
			return nil, nil, fmt.Errorf("malformed git raw diff record")
		}
		oldMode := string(fields[0][1:])
		newMode := string(fields[1])
		oldObject := string(fields[2])
		newObject := string(fields[3])
		nameString := string(name)
		binary, exists := binaryByPath[nameString]
		if !exists {
			return nil, nil, fmt.Errorf("git raw diff path missing from numstat output: %q", nameString)
		}
		if seen[nameString] {
			return nil, nil, fmt.Errorf("duplicate path in git raw diff output: %q", nameString)
		}
		seen[nameString] = true
		change := rawTreeChange{
			path:       nameString,
			oldMode:    oldMode,
			oldObject:  objectIfPresent(oldMode, oldObject),
			newMode:    newMode,
			newObject:  objectIfPresent(newMode, newObject),
			binaryFile: binary,
		}
		if change.oldObject != "" && isBlobMode(oldMode) {
			objects = append(objects, change.oldObject)
		}
		if change.newObject != "" && isBlobMode(newMode) {
			objects = append(objects, change.newObject)
		}
		changes = append(changes, change)
	}
	if len(seen) != len(binaryByPath) {
		for name := range binaryByPath {
			if !seen[name] {
				return nil, nil, fmt.Errorf("git numstat path missing from raw diff output: %q", name)
			}
		}
	}
	return changes, uniqueStrings(objects), nil
}

func objectIfPresent(mode, object string) string {
	if mode == "000000" || strings.Trim(object, "0") == "" {
		return ""
	}
	return object
}

func isBlobMode(mode string) bool {
	return strings.HasPrefix(mode, "100") || mode == "120000"
}

func objectSizes(root string, objects []string) (map[string]int64, error) {
	sizes := make(map[string]int64, len(objects))
	for _, batch := range chunks(objects, 512) {
		var input bytes.Buffer
		for _, object := range batch {
			input.WriteString(object)
			input.WriteByte('\n')
		}
		output, err := RunInput(root, nil, input.Bytes(), "cat-file", "--batch-check")
		if err != nil {
			return nil, err
		}
		lines := bytes.Split(bytes.TrimSuffix(output, []byte{'\n'}), []byte{'\n'})
		if len(lines) != len(batch) {
			return nil, fmt.Errorf("git cat-file returned %d sizes for %d objects", len(lines), len(batch))
		}
		for i, line := range lines {
			fields := bytes.Fields(line)
			if len(fields) != 3 || string(fields[1]) != "blob" {
				return nil, fmt.Errorf("git cat-file could not read blob %s: %s", batch[i], line)
			}
			size, err := strconv.ParseInt(string(fields[2]), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("parse git blob size for %s: %w", batch[i], err)
			}
			sizes[batch[i]] = size
		}
	}
	return sizes, nil
}

func detectedRenames(root, base, tree string) ([][2]string, error) {
	output, err := RunBytes(root, nil,
		"-c", "core.quotePath=false",
		"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none",
		"--name-status", "-z", "--find-renames", base, tree,
	)
	if err != nil {
		return nil, err
	}
	tokens := bytes.Split(output, []byte{0})
	var pairs [][2]string
	for i := 0; i < len(tokens); {
		status := tokens[i]
		i++
		if len(status) == 0 {
			continue
		}
		pathCount := 1
		if status[0] == 'R' || status[0] == 'C' {
			pathCount = 2
		}
		if i+pathCount > len(tokens)-1 {
			return nil, fmt.Errorf("malformed git name-status rename output")
		}
		first := string(tokens[i])
		i++
		if pathCount == 2 {
			second := string(tokens[i])
			i++
			if status[0] == 'R' {
				pairs = append(pairs, [2]string{first, second})
			}
		}
	}
	return pairs, nil
}

func restorePathsToBase(root, tree string, paths []string, changes map[string]*rawTreeChange) (string, error) {
	dir, err := os.MkdirTemp("", "slopcop-filter-index-")
	if err != nil {
		return "", fmt.Errorf("create temporary index: %w", err)
	}
	defer os.RemoveAll(dir)
	env := withEnv(os.Environ(), "GIT_INDEX_FILE", filepath.Join(dir, "index"))
	if _, err := RunBytes(root, env, "read-tree", tree); err != nil {
		return "", err
	}
	var entries bytes.Buffer
	var removals bytes.Buffer
	for _, name := range paths {
		change := changes[name]
		if change == nil {
			return "", fmt.Errorf("missing raw diff metadata for omitted path %q", name)
		}
		if change.oldMode == "000000" {
			removals.WriteString(name)
			removals.WriteByte(0)
			continue
		}
		fmt.Fprintf(&entries, "%s %s 0\t", change.oldMode, change.oldObject)
		entries.WriteString(name)
		entries.WriteByte(0)
	}
	if entries.Len() > 0 {
		if _, err := RunInput(root, env, entries.Bytes(), "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	if removals.Len() > 0 {
		if _, err := RunInput(root, env, removals.Bytes(), "update-index", "-z", "--force-remove", "--stdin"); err != nil {
			return "", err
		}
	}
	return writeTree(root, env)
}

func isJSONDataPath(name string) bool {
	extension := strings.ToLower(path.Ext(name))
	return extension == ".json" || extension == ".jsonl" || extension == ".ndjson"
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			unique = append(unique, value)
		}
	}
	return unique
}
