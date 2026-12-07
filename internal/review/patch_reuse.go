package review

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/review/chatagent"
)

// PatchReuse says how a review after the base moved under a clean branch
// split the change (BrokkAi/slopcop#356): the reviewers read what changed
// since the clean review's snapshot, and the rest of the change is as that
// review read it.
type PatchReuse struct {
	// From is the snapshot tree of the clean review.
	From string `json:"from"`
	// Reused lists, sorted, the change's files that are as the clean review
	// read them: neither the new base nor an edit since touched them.
	Reused []string `json:"reused"`
	// Reviewed lists, sorted, the files the reviewers read: those that
	// changed since that snapshot (the new base's changes, merge resolutions
	// and edits since), and the change's files the new base also changed,
	// whose whole diff from the new base they read.
	Reviewed []string `json:"reviewed,omitempty"`
}

// sinceCleanFrom is the clean review whose snapshot a review of capture may
// read the change since, or nil. That is the last review, when it ran on the
// same branch with the same reviewers, every reviewer finished clean, and the
// base has moved since, by a merge, pull or rebase. An edit on the same base
// is reviewed whole, as before. So is a capture whose files left out of the
// review differ, or whose merged history could not be told from the branch's.
func sinceCleanFrom(previous *Record, capture Capture, configKey string, overrides []FindingOverride) *Record {
	if previous == nil || previous.ConfigKey == "" || previous.ConfigKey != configKey {
		return nil
	}
	if previous.Status != StatusClean || groupVerdict(previous.Reviewers) != StatusClean {
		return nil
	}
	was := previous.Capture
	if was.Branch != capture.Branch || was.BaseTree == capture.BaseTree || was.Unattributed != "" || capture.Unattributed != "" {
		return nil
	}
	if !reflect.DeepEqual(was.LeftOut, capture.LeftOut) || !stillOverridden(previous.PromptOverrides, overrides) {
		return nil
	}
	return previous
}

// sinceClean is capture as the reviewers of a review since the clean review
// of was read it: its base is that review's snapshot, so the diffstat and the
// diffs show only what changed since. reuse is nil when the change since is
// as large as the change itself, which is then reviewed whole, as it is when
// nothing changed since, so that a moved base is always reviewed; or when a
// file of the change the reviewers may need to read is too large for some of
// them to open as an unchanged file.
//
// A file of the change that the new base also changed is diffed from the new
// base instead, so the reviewers see the change's whole diff in it: a merge
// that kept the branch's side of a base change reverses that change without
// changing the snapshot, and only that diff shows it.
//
// scope, when set, scopes the delta as the check scoped the change: a path
// it omits is left out, its base holding it as the snapshot does, and the
// paths it names non-code are read as documentation.
func sinceClean(root string, capture, was Capture, scope func(base, tree string) (omitted, nonCode []string, err error)) (since Capture, reuse *PatchReuse, err error) {
	baseMoved, err := rawChanges(root, was.BaseTree, capture.BaseTree)
	if err != nil {
		return Capture{}, nil, err
	}
	// Paths without rename detection: a renamed file is its old path and its
	// new one, so a base change to the old path is found.
	branchChanges, err := rawChanges(root, capture.BaseTree, capture.CheckedTree())
	if err != nil {
		return Capture{}, nil, err
	}
	var both []string
	for path := range branchChanges {
		if _, ok := baseMoved[path]; ok {
			both = append(both, path)
		}
	}
	base, err := withEntries(root, was.CheckedTree(), baseMoved, both)
	if err != nil {
		return Capture{}, nil, err
	}
	var deltaNonCode []string
	if scope != nil {
		var omitted []string
		if omitted, deltaNonCode, err = scope(base, capture.CheckedTree()); err != nil {
			return Capture{}, nil, err
		}
		if len(omitted) > 0 {
			delta, err := rawChanges(root, base, capture.CheckedTree())
			if err != nil {
				return Capture{}, nil, err
			}
			if base, err = withEntries(root, base, delta, omitted); err != nil {
				return Capture{}, nil, err
			}
		}
	}
	since, err = NewCaptureWithBaseTree(root, capture.Branch, capture.BaseCommit, base, capture.Tree, capture.CheckedTree(), nil, "")
	if err != nil {
		return Capture{}, nil, err
	}
	// A delta as large as the change is no saving, and a binary file in it
	// is one some reviewers cannot read, though the change itself may have
	// none: both are reviewed as a whole change.
	if since.ChangedLines >= capture.ChangedLines && since.ChangedLines > 0 || hasBinaryNumstat(since.Numstat) || since.Empty() {
		return Capture{}, nil, nil
	}
	sinceChanges, err := rawChanges(root, base, capture.CheckedTree())
	if err != nil {
		return Capture{}, nil, err
	}
	changed := map[string]bool{}
	reuse = &PatchReuse{From: was.CheckedTree()}
	for path := range sinceChanges {
		changed[path] = true
		reuse.Reviewed = append(reuse.Reviewed, path)
	}
	for path := range branchChanges {
		if !changed[path] {
			reuse.Reused = append(reuse.Reused, path)
		}
	}
	slices.Sort(reuse.Reviewed)
	slices.Sort(reuse.Reused)
	// A reused file is one the reviewers may open but whose diff they do not
	// get, and a reviewed one is in the diff: each must be within what a
	// reviewer can read of such a file.
	if err = withinLimit(root, capture.CheckedTree(), reuse.Reused, chatagent.MaxFile); err != nil {
		return Capture{}, nil, err
	}
	if err = withinLimit(root, capture.CheckedTree(), reuse.Reviewed, chatagent.MaxChangedFile); err != nil {
		return Capture{}, nil, err
	}
	// A deleted file's old side is read too, and a chat reviewer reads both
	// sides only as text: a delta some reviewer cannot read is reviewed as a
	// whole change, which leaves the new base's own files out of it.
	if err = withinLimit(root, base, reuse.Reviewed, chatagent.MaxChangedFile); err != nil {
		return Capture{}, nil, err
	}
	if err = exportable(root, base, capture.CheckedTree()); err != nil {
		return Capture{}, nil, err
	}
	if err = requireTextChanges(context.Background(), root, base, capture.CheckedTree()); err != nil {
		return Capture{}, nil, err
	}
	if err = requireTextChanges(context.Background(), root, capture.CheckedTree(), base); err != nil {
		return Capture{}, nil, err
	}
	// The clean review read each file of the change under its scope then:
	// one that has moved between code and non-code since was not read as it
	// is now, and the delta in it shows only part of the change there.
	var changeFiles []string
	for path := range branchChanges {
		changeFiles = append(changeFiles, path)
	}
	if !slices.Equal(scoped(was.NonCode, changeFiles), scoped(capture.NonCode, changeFiles)) {
		return Capture{}, nil, nil
	}
	// Without a scope the delta's non-code files are the change's own; with
	// one, they are what the check's [review] non_code names in the delta.
	nonCode := capture.NonCode
	if scope != nil {
		nonCode = deltaNonCode
	}
	for _, p := range nonCode {
		if changed[p] {
			since.NonCode = append(since.NonCode, p)
		}
	}
	slices.Sort(since.NonCode)
	since.LeftOut = capture.LeftOut
	return since, reuse, nil
}

// rawChange is one path of `git diff --raw`: its mode and blob on the new
// side.
type rawChange struct{ mode, blob string }

// rawChanges reads the paths that differ from base to tree, by path, with
// each one's entry in tree: mode 000000 for a path tree lacks.
func rawChanges(root, base, tree string) (map[string]rawChange, error) {
	raw, err := gitx.RunBytes(root, nil, "diff", "--no-ext-diff", "--no-renames", "--ignore-submodules=none", "--raw", "-z", "--no-abbrev", base, tree)
	if err != nil {
		return nil, err
	}
	changes := map[string]rawChange{}
	fields := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	for i := 0; i+1 < len(fields); i += 2 {
		meta, path := strings.Fields(strings.TrimPrefix(string(fields[i]), ":")), string(fields[i+1])
		if len(meta) < 4 {
			return nil, fmt.Errorf("malformed git diff --raw entry for %q", path)
		}
		changes[path] = rawChange{mode: meta[1], blob: meta[3]}
	}
	return changes, nil
}

// withEntries writes a tree that is tree with each of paths set to its entry
// in entries, and removed where that entry's mode is 000000.
func withEntries(root, tree string, entries map[string]rawChange, paths []string) (string, error) {
	if len(paths) == 0 {
		return tree, nil
	}
	var set, removals bytes.Buffer
	for _, path := range paths {
		e, ok := entries[path]
		switch {
		case !ok:
			return "", fmt.Errorf("no entry for %q", path)
		case e.mode == "000000":
			removals.WriteString(path)
			removals.WriteByte(0)
		default:
			fmt.Fprintf(&set, "%s %s 0\t%s\x00", e.mode, e.blob, path)
		}
	}
	dir, err := os.MkdirTemp("", "slopcop-since-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	env := gitx.WithEnv(os.Environ(), "GIT_INDEX_FILE", filepath.Join(dir, "index"))
	if _, err = gitx.RunBytes(root, env, "read-tree", tree); err != nil {
		return "", err
	}
	if set.Len() > 0 {
		if _, err = gitx.RunInput(root, env, set.Bytes(), "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	if removals.Len() > 0 {
		if _, err = gitx.RunInput(root, env, removals.Bytes(), "update-index", "-z", "--force-remove", "--stdin"); err != nil {
			return "", err
		}
	}
	out, err := gitx.RunBytes(root, env, "write-tree")
	return strings.TrimSpace(string(out)), err
}

// exportable fails when the per-file patches from base to tree are larger
// than the reviewers' export of them allows, by exporting them with the
// same limits.
func exportable(root, base, tree string) error {
	dir, err := os.MkdirTemp("", "slopcop-since-patches-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	_, err = gitx.ExportPerFilePatches(context.Background(), root, base, tree, dir, patchExportMaxFile, patchExportMaxTotal)
	return err
}

// scoped is the paths of nonCode that are among paths, sorted.
func scoped(nonCode, paths []string) []string {
	var out []string
	for _, p := range nonCode {
		if slices.Contains(paths, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// withinLimit fails when a file of paths in tree is larger than limit, or its
// size cannot be told, as for a name with a newline, which cat-file reads
// as two. A path tree lacks, such as a deleted file, has no size to check.
func withinLimit(root, tree string, paths []string, limit int64) error {
	if len(paths) == 0 {
		return nil
	}
	var objects bytes.Buffer
	for _, path := range paths {
		if strings.ContainsAny(path, "\n\r") {
			return fmt.Errorf("cannot tell the size of %q", path)
		}
		objects.WriteString(tree + ":" + path + "\n")
	}
	out, err := gitx.RunInput(root, nil, objects.Bytes(), "cat-file", "--batch-check=%(objecttype) %(objectsize)")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		kind, size, _ := strings.Cut(line, " ")
		if n, err := strconv.ParseInt(size, 10, 64); kind == "blob" && (err != nil || n > limit) {
			return fmt.Errorf("a file of the change is larger than the %d bytes a reviewer may read of it", limit)
		}
	}
	return nil
}

// sinceCleanBrief tells the reviewers of a review since a clean one what
// they are reading and what to look for: how what changed since bears on the
// change, not the change again, nor the new base's own work.
func sinceCleanBrief(from string, capture Capture) string {
	return "\n## Review since a clean review\n" +
		"A review of this change at snapshot tree " + from + " found nothing to report. The base has moved since, by a merge, pull or rebase. " +
		"The base tree above is that reviewed snapshot, so the diffstat and the diffs show only what changed since: changes the new base brought in, merge resolutions, and any edit since. " +
		"A file of the change that the new base also changed is the exception: the base tree holds its new-base version, so its diff is the change's whole diff in it against the new base, and shows where the change resolves, keeps or reverses what the new base did there. " +
		"The change under review is still the whole difference from the new base, commit " + capture.BaseCommit + " (tree " + capture.BaseTree + "), to the snapshot. Its files, as git diff --numstat from the new base lists them:\n" +
		"<change_files source=\"git diff --numstat from the new base\" trust=\"deterministic\">\n" +
		boundReviewSection(quotedNumstat(capture.Numstat), changedFilesLimit, "change files") +
		"\n</change_files>\n" +
		"Report a finding only where what changed since breaks the change, or the change breaks it: a signature, helper, type, table or setting the change uses that the new base changed, renamed or removed; " +
		"a new caller or use in the new base that the change's code now fails; a merge resolution that drops, duplicates or garbles either side, or reverses a change of the new base without reason; or a defect in an edit made since. " +
		"Documentation the new base brought in counts too: a statement in it that the change makes wrong, such as an option it removes or a command it renames, is a finding, though the guidelines above say to ignore documentation. " +
		"Read the change's files as you need to judge that. Where what changed since breaks the change's code in a file whose diff is not above, the finding is still in scope: cite the lines of the change's file that break. Do not report a problem that lies wholly in the new base's own changes and does not involve the change: that is reviewed where it was made.\n"
}

// quotedNumstat quotes, as nonCodeBrief does, a path in a numstat that could
// break out of the list.
func quotedNumstat(numstat string) string {
	lines := strings.Split(numstat, "\n")
	for i, line := range lines {
		cols := strings.SplitN(line, "\t", 3)
		if len(cols) == 3 && (strings.ContainsFunc(cols[2], unicode.IsControl) || strings.ContainsAny(cols[2], "<>\"")) {
			cols[2] = strconv.Quote(cols[2])
			lines[i] = strings.Join(cols, "\t")
		}
	}
	return strings.Join(lines, "\n")
}
