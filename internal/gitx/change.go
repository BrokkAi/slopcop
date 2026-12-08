package gitx

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// WorkingChange is the patch one check ships.
type WorkingChange struct {
	// Patch is the complete git patch from the base commit to the working tree.
	Patch []byte
	// Files counts the patch's diff headers.
	Files int
}

// Snapshot names the captured working tree and the tree used for the service
// patch. PatchTree also contains selected policy files ignored by Git.
type Snapshot struct {
	Tree      string
	PatchTree string
	// Branch is the branch checked out when the tree was captured, "" when
	// HEAD was detached. The checkout may be on another one by the time a
	// check that began with this snapshot ends.
	Branch string
	// Withheld are the files not yet committed left out of both trees
	// because their names say they hold credentials; see NewSecretFiles.
	Withheld []string
	// Untracked are the files Tree holds that the checkout's index does not
	// track: a commit leaves them out unless they are added. Only
	// CaptureWorkingTree lists them.
	Untracked []string
}

// SecretKeeper says which of the new files that look like they hold
// credentials to capture all the same, such as those --include names.
type SecretKeeper func(paths []string) (map[string]bool, error)

// CaptureWorkingTree writes the working tree to tree objects through a
// temporary index, so the user's index and worktree are never modified. Tree
// is what committing the working tree would produce: tracked edits,
// deletions, and untracked files an ignore rule does not exclude; an approval
// names it, so committing the checked state unchanged gives HEAD the same
// tree. PatchTree adds the selected policy files even when ignored, since the
// service must receive them; it equals Tree when none is ignored. Files
// not yet committed whose names say they hold credentials stay out of both, unless keep,
// when set, keeps them, or, for PatchTree, they are policy files; Withheld
// lists the ones left out of PatchTree.
func CaptureWorkingTree(root string, policyFiles []string, keep SecretKeeper) (Snapshot, error) {
	return captureWorkingTree(root, policyFiles, keep, os.Environ(), true)
}

// WorkingTreeID is the Tree CaptureWorkingTree would capture, for a command
// that must change nothing: new objects go to a temporary directory that is
// removed afterwards, with the repository's own objects readable through it.
// keep is as for CaptureWorkingTree.
func WorkingTreeID(root string, keep SecretKeeper) (string, error) {
	env, cleanup, err := ScratchObjectsEnv(root)
	if err != nil {
		return "", err
	}
	defer cleanup()
	snapshot, err := captureWorkingTree(root, nil, keep, env, false)
	if err != nil {
		return "", err
	}
	return snapshot.Tree, nil
}

// ScratchObjectsEnv is the environment for git commands that may write
// objects but must leave the repository at root as it is: new objects go to
// a temporary directory, with the repository's own objects readable through
// it. cleanup removes the directory.
func ScratchObjectsEnv(root string) (env []string, cleanup func(), err error) {
	objects, err := Run(root, "rev-parse", "--git-path", "objects")
	if err != nil {
		return nil, nil, err
	}
	if !filepath.IsAbs(objects) {
		objects = filepath.Join(root, objects)
	}
	scratch, err := os.MkdirTemp("", "slopcop-objects-")
	if err != nil {
		return nil, nil, fmt.Errorf("create temporary object directory: %w", err)
	}
	// Git reads a quoted entry whole, so a separator in the path cannot split it.
	alternates := objects
	if strings.ContainsRune(objects, os.PathListSeparator) || strings.HasPrefix(objects, `"`) {
		alternates = strconv.Quote(objects)
	}
	if existing := os.Getenv("GIT_ALTERNATE_OBJECT_DIRECTORIES"); existing != "" {
		alternates += string(os.PathListSeparator) + existing
	}
	env = withEnv(withEnv(os.Environ(), "GIT_OBJECT_DIRECTORY", scratch), "GIT_ALTERNATE_OBJECT_DIRECTORIES", alternates)
	return env, func() { os.RemoveAll(scratch) }, nil
}

// WithEnv is env with key set to value, replacing any earlier value.
func WithEnv(env []string, key, value string) []string {
	return withEnv(env, key, value)
}

// captureWorkingTree is CaptureWorkingTree with git run in baseEnv. It lists
// the untracked files only when listUntracked is set, as that reads the
// working tree once more.
func captureWorkingTree(root string, policyFiles []string, keep SecretKeeper, baseEnv []string, listUntracked bool) (Snapshot, error) {
	snapshot := Snapshot{Branch: CurrentBranch(root)}
	dir, err := os.MkdirTemp("", "slopcop-index-")
	if err != nil {
		return snapshot, fmt.Errorf("create temporary index: %w", err)
	}
	defer os.RemoveAll(dir)

	env := withEnv(baseEnv, "GIT_INDEX_FILE", filepath.Join(dir, "index"))
	// Seed the index from HEAD so git can keep the committed mode where the
	// filesystem cannot express it: with core.filemode=false or
	// core.symlinks=false (Git for Windows' defaults), a path with no index
	// entry reads as 100644, which would ship every executable and symlink as
	// a mode change.
	if _, err := RunBytes(root, env, "read-tree", "HEAD"); err != nil {
		return snapshot, err
	}
	if err := keepSkippedPaths(root, env, policyFiles); err != nil {
		return snapshot, err
	}
	// Listed against the checkout's own index just before the add, so a file
	// created during a long check is never named as one the tree holds.
	var untracked []string
	if listUntracked {
		out, err := RunBytes(root, baseEnv, "ls-files", "--others", "--exclude-standard", "-z")
		if err != nil {
			return snapshot, err
		}
		untracked = splitNUL(out)
	}
	if _, err := RunBytes(root, env, "add", "--all", "--", "."); err != nil {
		return snapshot, err
	}
	withheld, err := withholdSecrets(root, env, keep)
	if err != nil {
		return Snapshot{}, err
	}
	for _, name := range untracked {
		if !slices.Contains(withheld, name) {
			snapshot.Untracked = append(snapshot.Untracked, name)
		}
	}
	// A selected policy file goes back into PatchTree below, so only the
	// others are reported. Tree leaves it out either way, as WorkingTreeID,
	// which knows of no policy files, does.
	for _, name := range withheld {
		if !slices.Contains(policyFiles, name) {
			snapshot.Withheld = append(snapshot.Withheld, name)
		}
	}
	if snapshot.Tree, err = writeTree(root, env); err != nil {
		return Snapshot{}, err
	}

	for _, file := range policyFiles {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(file))); err != nil {
			return Snapshot{}, fmt.Errorf("selected policy file not found: %s", file)
		}
	}
	for _, chunk := range chunks(policyFiles, 256) {
		args := append(
			[]string{"--literal-pathspecs", "add", "--force", "--"},
			chunk...,
		)
		if _, err := RunBytes(root, env, args...); err != nil {
			return Snapshot{}, err
		}
	}
	snapshot.PatchTree, err = writeTree(root, env)
	return snapshot, err
}

// withholdSecrets takes the files not yet committed that look like they hold
// credentials out of the temporary index, apart from those keep keeps, and
// returns the ones it took out.
func withholdSecrets(root string, env []string, keep SecretKeeper) ([]string, error) {
	secrets, err := NewSecretFiles(root, env)
	if err != nil || len(secrets) == 0 {
		return nil, err
	}
	kept := map[string]bool{}
	if keep != nil {
		if kept, err = keep(secrets); err != nil {
			return nil, err
		}
	}
	var withheld []string
	for _, name := range secrets {
		if !kept[name] {
			withheld = append(withheld, name)
		}
	}
	for _, chunk := range chunks(withheld, 256) {
		args := append([]string{"--literal-pathspecs", "rm", "--cached", "--quiet", "--ignore-unmatch", "--"}, chunk...)
		if _, err := RunBytes(root, env, args...); err != nil {
			return nil, err
		}
	}
	return withheld, nil
}

func writeTree(root string, env []string) (string, error) {
	out, err := RunBytes(root, env, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// TreePatch builds the complete binary patch between a base commit or tree
// and a captured tree. Files counts the patch's diff headers. A deleted file
// carries no content: see compactDeletions.
func TreePatch(root, base, tree string) (WorkingChange, error) {
	var change WorkingChange
	patch, err := RunBytes(root, nil,
		"-c", "core.quotePath=false",
		"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--binary",
		"--full-index", "--ignore-submodules=none",
		"--src-prefix=a/", "--dst-prefix=b/", base, tree,
	)
	if err != nil {
		return change, err
	}
	change.Files = countDiffHeaders(patch)
	change.Patch = compactDeletions(patch)
	return change, nil
}

// emptyBinaryHunk is the forward hunk of a binary patch whose new side is
// empty, as git writes it for a deleted binary file.
const emptyBinaryHunk = "GIT binary patch\nliteral 0\nHcmV?d00001\n\n"

// compactDeletions rewrites each deleted file's section of a --full-index
// patch as a binary deletion with no reverse hunk, so it no longer carries
// the file's old content: removing a large folder then costs a few headers
// per file instead of the folder's size. `git apply` still deletes the file
// only when its content is the blob the full-length index line names, so the
// patch is as exact as before; only `git apply -R` cannot use it. A section
// splits only at a line starting "diff --git ": a hunk line starts with a
// space, '+', '-' or '\', and a base85 line has no space.
func compactDeletions(patch []byte) []byte {
	if !bytes.Contains(patch, []byte("\ndeleted file mode ")) {
		return patch
	}
	header := []byte("diff --git ")
	var out bytes.Buffer
	out.Grow(len(patch))
	for rest := patch; len(rest) > 0; {
		end := bytes.Index(rest[1:], append([]byte("\n"), header...))
		section := rest
		if end >= 0 {
			section = rest[:end+2]
		}
		rest = rest[len(section):]
		out.Write(compactDeletion(section))
	}
	return out.Bytes()
}

// compactDeletion is one patch section, rewritten when it deletes a regular
// file or symlink and carries its content.
func compactDeletion(section []byte) []byte {
	lines := bytes.SplitAfter(section, []byte("\n"))
	deleted := false
	for i, line := range lines {
		if i == 0 {
			continue
		}
		switch {
		case bytes.HasPrefix(line, []byte("deleted file mode ")):
			mode := strings.TrimSpace(string(line[len("deleted file mode "):]))
			deleted = isBlobMode(mode)
		case bytes.HasPrefix(line, []byte("index ")):
			_, newID, ok := strings.Cut(strings.TrimSpace(string(line[len("index "):])), "..")
			if !deleted || !ok || len(newID) < 40 || strings.Trim(newID, "0") != "" {
				return section
			}
			if i+1 == len(lines) || len(lines[i+1]) == 0 {
				// An empty file's deletion has no content to drop.
				return section
			}
			var out bytes.Buffer
			for _, kept := range lines[:i+1] {
				out.Write(kept)
			}
			out.WriteString(emptyBinaryHunk)
			return out.Bytes()
		}
	}
	return section
}

// WorkingTreePatch builds one git patch that carries the complete change from
// base to the current working tree: committed, uncommitted, and untracked
// files, plus deletions, renames, modes, and binary content. Files an ignore
// rule excludes stay out, except the selected policy files, which the service
// evaluates from the patched checkout and therefore must receive even when
// ignored locally. A check that also reviews the change captures the tree
// once with CaptureWorkingTree and diffs it with TreePatch instead, so both
// halves see the same content.
func WorkingTreePatch(root, base string, policyFiles []string) (WorkingChange, error) {
	snapshot, err := CaptureWorkingTree(root, policyFiles, nil)
	if err != nil {
		return WorkingChange{}, err
	}
	return TreePatch(root, base, snapshot.PatchTree)
}

// keepSkippedPaths copies the user's skip-worktree bits into the temporary
// index. A sparse checkout leaves every file outside its cone off the disk
// and marks it so; without the bit, git would read each of those files as
// deleted and the patch would delete them. With it, the patch agrees with
// `git status`, which also leaves out a file someone marked by hand to keep
// their edits to it out of commits. Only paths HEAD seeded are marked, since
// update-index refuses a path the index does not hold. A selected policy file
// is never marked: the service evaluates its current content, and git refuses
// to add a marked path.
func keepSkippedPaths(root string, env []string, policyFiles []string) error {
	// The user's own index, as `git status` reads it.
	tagged, err := RunBytes(root, nil, "ls-files", "-t", "-z")
	if err != nil {
		return err
	}
	var skipped [][]byte
	for _, entry := range bytes.Split(tagged, []byte{0}) {
		if path, ok := bytes.CutPrefix(entry, []byte("S ")); ok {
			skipped = append(skipped, path)
		}
	}
	if len(skipped) == 0 {
		return nil
	}
	seeded, err := RunBytes(root, env, "ls-files", "-z")
	if err != nil {
		return err
	}
	inIndex := make(map[string]bool)
	for _, path := range bytes.Split(seeded, []byte{0}) {
		inIndex[string(path)] = true
	}
	for _, file := range policyFiles {
		delete(inIndex, file)
	}
	var marked bytes.Buffer
	for _, path := range skipped {
		if inIndex[string(path)] {
			marked.Write(path)
			marked.WriteByte(0)
		}
	}
	if marked.Len() == 0 {
		return nil
	}
	_, err = RunInput(root, env, marked.Bytes(), "update-index", "-z", "--skip-worktree", "--stdin")
	return err
}

func countDiffHeaders(patch []byte) int {
	count := 0
	for _, line := range bytes.Split(patch, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("diff --git ")) {
			count++
		}
	}
	return count
}

func chunks(values []string, size int) [][]string {
	var out [][]string
	for len(values) > size {
		out = append(out, values[:size])
		values = values[size:]
	}
	if len(values) > 0 {
		out = append(out, values)
	}
	return out
}

func withEnv(env []string, key, value string) []string {
	prefix := key + "="
	filtered := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return append(filtered, prefix+value)
}

// ChangedPaths lists the repository-relative paths that pathspecs match and
// that differ from HEAD in the working tree, untracked ones included and
// ignored ones left out, as `git status` sees them. It reads only paths, never
// file contents, and takes no lock on the user's index.
func ChangedPaths(root string, pathspecs []string) ([]string, error) {
	args := append([]string{
		"--no-optional-locks", "-c", "core.quotePath=false",
		"status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--",
	}, pathspecs...)
	out, err := RunBytes(root, nil, args...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range bytes.Split(out, []byte{0}) {
		// Each entry is two status letters, a space, then the path.
		if len(entry) > 3 {
			paths = append(paths, string(entry[3:]))
		}
	}
	return paths, nil
}

// UntrackedFiles lists the untracked files in root's working tree that no
// ignore rule excludes: those a check's tree holds and a commit leaves out
// unless they are added.
func UntrackedFiles(root string) ([]string, error) {
	out, err := RunBytes(root, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return splitNUL(out), nil
}

// AddedPaths compares tree from with each of trees in one git call. For
// each tree that differs from from only by paths it adds, it maps the tree
// to those paths; a tree equal to from, or that changes or removes a path,
// is left out.
func AddedPaths(root, from string, trees []string) (map[string][]string, error) {
	var input strings.Builder
	headers := make([]string, len(trees))
	for i, tree := range trees {
		headers[i] = from + " " + tree + "\n"
		input.WriteString(headers[i])
	}
	out, err := RunInput(root, nil, []byte(input.String()), "diff-tree", "--stdin", "-r", "-z", "--no-renames", "--name-status")
	if err != nil {
		return nil, err
	}
	// Each pair prints its own input line, then a NUL-terminated status and
	// path for every difference.
	added := map[string][]string{}
	rest := string(out)
	for i, tree := range trees {
		if !strings.HasPrefix(rest, headers[i]) {
			return nil, fmt.Errorf("git diff-tree --stdin: unexpected output for %s", tree)
		}
		rest = rest[len(headers[i]):]
		var paths []string
		only := true
		for rest != "" && (i+1 == len(trees) || !strings.HasPrefix(rest, headers[i+1])) {
			status, after, ok := strings.Cut(rest, "\x00")
			if !ok {
				return nil, fmt.Errorf("git diff-tree --stdin: truncated output for %s", tree)
			}
			path, after, ok := strings.Cut(after, "\x00")
			if !ok {
				return nil, fmt.Errorf("git diff-tree --stdin: truncated output for %s", tree)
			}
			rest = after
			if status != "A" {
				only = false
			}
			paths = append(paths, path)
		}
		if only && len(paths) > 0 {
			added[tree] = paths
		}
	}
	return added, nil
}

func splitNUL(out []byte) []string {
	var names []string
	for _, name := range strings.Split(string(out), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}
