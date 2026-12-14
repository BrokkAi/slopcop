package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// PatchExport describes a complete index of changed paths.
type PatchExport struct {
	Files int
	Bytes int64
}

// ErrPatchTruncated means a per-file patch cannot be reviewed completely.
var ErrPatchTruncated = errors.New("per-file patch exceeds readable limit")

// FilePatch reads a literal path's captured diff, including readable binary text.
func FilePatch(ctx context.Context, root, base, tree, path string) ([]byte, error) {
	return filePatch(ctx, root, base, tree, path, 1<<20)
}

// FilePatchLimit reads a literal path's captured diff up to maxBytes.
func FilePatchLimit(ctx context.Context, root, base, tree, path string, maxBytes int64) ([]byte, error) {
	return filePatch(ctx, root, base, tree, path, maxBytes)
}

func filePatch(ctx context.Context, root, base, tree, path string, maxFile int64) ([]byte, error) {
	if maxFile <= 0 {
		maxFile = 1 << 20
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	diffBase, diffTree := base, tree
	// When a file is replaced by a directory (or vice versa) at the same path,
	// git diff treats the pathspec as a prefix for the directory's descendants.
	// Diff the non-tree side against the empty tree so only the exact file
	// entry is included.
	baseType, _ := RunContext(ctx, root, nil, "cat-file", "-t", base+":"+path)
	treeType, _ := RunContext(ctx, root, nil, "cat-file", "-t", tree+":"+path)
	if (baseType == "tree") != (treeType == "tree") {
		emptyTree, err := RunInput(root, nil, nil, "hash-object", "-t", "tree", "--stdin")
		if err != nil {
			return nil, err
		}
		empty := strings.TrimSpace(string(emptyTree))
		if baseType == "tree" {
			diffBase = empty
		} else {
			diffTree = empty
		}
	}
	data, truncated, err := runWithoutRepoAttributesBounded(ctx, root, maxFile, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", diffBase, diffTree, "--", ":(literal)"+path)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("%w: %q (limit %d)", ErrPatchTruncated, path, maxFile)
	}
	if bytes.Contains(data, []byte("Binary files ")) || bytes.Contains(data, []byte("GIT binary patch")) {
		changes, sizes, err := changedBinaries(root, diffBase, diffTree, path)
		if err != nil {
			return nil, err
		}
		for _, change := range changes {
			if change.path == path {
				if size := maxInt64(sizes[change.oldObject], sizes[change.newObject]); size > maxFile {
					return nil, fmt.Errorf("%w: binary file %q (%d bytes exceeds limit %d)", ErrPatchTruncated, path, size, maxFile)
				}
				section, complete, err := binaryFileSection(root, change, int(maxFile))
				if err != nil {
					return nil, err
				}
				data = append(data, []byte(section)...)
				if !complete {
					return nil, fmt.Errorf("%w: binary readable text for %q", ErrPatchTruncated, path)
				}
			}
		}
	}
	if maxFile > 0 && int64(len(data)) > maxFile {
		return nil, fmt.Errorf("%w: %q (limit %d)", ErrPatchTruncated, path, maxFile)
	}
	return data, nil
}

// RunWithoutRepoAttributesContext is RunWithoutRepoAttributes, stopped when
// ctx ends, with stdout bounded to maxBytes: more is an error.
func RunWithoutRepoAttributesContext(ctx context.Context, root string, maxBytes int64, args ...string) ([]byte, error) {
	data, truncated, err := runWithoutRepoAttributesBounded(ctx, root, maxBytes, args...)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("git %s printed more than %d bytes", strings.Join(args, " "), maxBytes)
	}
	return data, nil
}

// runWithoutRepoAttributesBounded runs a read-only git tree command ignoring
// repository .gitattributes, stopping as soon as stdout exceeds maxBytes or
// ctx is canceled so huge diffs are never buffered in full.
func runWithoutRepoAttributesBounded(ctx context.Context, root string, maxBytes int64, args ...string) ([]byte, bool, error) {
	gitDirOut, err := runContext(ctx, root, nil, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, false, err
	}
	gitDir := strings.TrimSuffix(string(gitDirOut), "\n")
	dir, err := os.MkdirTemp("", "slopcop-no-attributes-")
	if err != nil {
		return nil, false, fmt.Errorf("create empty work tree: %w", err)
	}
	defer os.RemoveAll(dir)
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "GIT_ATTR_SOURCE=")
	})
	env = withEnv(env, "GIT_INDEX_FILE", filepath.Join(dir, "index"))
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	fullArgs := append([]string{"-C", dir, "--git-dir=" + gitDir, "--work-tree=" + dir, "-c", "attr.tree="}, args...)
	cmd := exec.CommandContext(cmdCtx, "git", fullArgs...)
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxBytes+1))
	if int64(len(data)) > maxBytes {
		cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, true, nil
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, false, readErr
	}
	if waitErr != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), waitErr, strings.TrimSpace(stderr.String()))
	}
	return data, false, nil
}

// changedEntry is one path that differs between two trees, with git's status
// letter for it.
type changedEntry struct{ status, path string }

// changedEntries lists the paths that differ between two trees, in the order
// ExportPerFilePatches numbers their patches.
func changedEntries(root, baseTree, tree string) ([]changedEntry, error) {
	raw, err := RunWithoutRepoAttributes(root, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--name-status", "-z", baseTree, tree)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	var out []changedEntry
	for i := 0; i+1 < len(fields); i += 2 {
		out = append(out, changedEntry{status: fields[i], path: fields[i+1]})
	}
	return out, nil
}

// patchName is the exported patch of the i-th changed path, counted from 0,
// relative to the export's directory.
func patchName(i int) string { return fmt.Sprintf("patches/%06d.patch", i+1) }

// ChangedPath is a path that differs between two trees.
type ChangedPath struct {
	Path string
	// Patch is where ExportPerFilePatches writes the path's diff, relative to
	// the export's directory.
	Patch string
	// Lines is how many lines the change adds and deletes, 0 in a binary file.
	Lines int
}

// ChangedPathsBetween lists the paths that differ between two trees, deleted
// ones included, in the order ExportPerFilePatches numbers them.
func ChangedPathsBetween(root, baseTree, tree string) ([]ChangedPath, error) {
	changes, err := changedEntries(root, baseTree, tree)
	if err != nil {
		return nil, err
	}
	raw, err := RunWithoutRepoAttributes(root, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--numstat", "-z", baseTree, tree)
	if err != nil {
		return nil, err
	}
	lines := map[string]int{}
	for _, record := range strings.Split(string(raw), "\x00") {
		fields := strings.SplitN(record, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		// A binary file counts "-" lines, which read as 0.
		added, _ := strconv.Atoi(fields[0])
		deleted, _ := strconv.Atoi(fields[1])
		lines[fields[2]] = added + deleted
	}
	out := make([]ChangedPath, len(changes))
	for i, c := range changes {
		out[i] = ChangedPath{Path: c.path, Patch: patchName(i), Lines: lines[c.path]}
	}
	return out, nil
}

// ExportPerFilePatches writes a deterministic index and one patch per changed path.
// Numbered names avoid path traversal, filename collisions and platform limits.
func ExportPerFilePatches(ctx context.Context, root, baseTree, tree, destDir string, maxFile, maxTotal int64) (PatchExport, error) {
	var result PatchExport
	changes, err := changedEntries(root, baseTree, tree)
	if err != nil {
		return result, err
	}
	dir := filepath.Join(destDir, "patches")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return result, err
	}
	var index strings.Builder
	for i, change := range changes {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		status, path := change.status, change.path
		data, err := filePatch(ctx, root, baseTree, tree, path, maxFile)
		if err != nil {
			return result, err
		}
		rel := patchName(i)
		display := path
		if strings.ContainsAny(path, "\t\r\n") {
			display = strconv.Quote(path)
		}
		line := status + "\t" + display + "\t" + rel + "\n"
		result.Bytes += int64(len(data) + len(line))
		if maxTotal > 0 && result.Bytes > maxTotal {
			return result, fmt.Errorf("per-file patch export exceeds total limit %d", maxTotal)
		}
		if err = os.WriteFile(filepath.Join(destDir, rel), data, 0400); err != nil {
			return result, err
		}
		index.WriteString(line)
		result.Files++
	}
	err = os.WriteFile(filepath.Join(destDir, "patches.txt"), []byte(index.String()), 0400)
	return result, err
}
