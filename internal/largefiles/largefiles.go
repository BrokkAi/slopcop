// Package largefiles finds the source files of a checked tree that are near
// or over the 1 MiB size at which checks start to cover a file only in part: the
// local reviewers read an unchanged file over it not at all, and several of
// the analyzer's rules give up on such a file. A file well under the limit
// today grows into it, so the check names files from three quarters of it on,
// while splitting one is still a small job.
package largefiles

import (
	"bytes"
	"context"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/reposize"
)

const (
	// Limit is the per-file size the warning is about.
	Limit = 1 << 20
	// Near is the size from which a file is named.
	Near = Limit * 3 / 4
	// listed is how many files a report names.
	listed = 10
)

// sourceExtensions are the source files of the languages the analyzer
// reads. A data file, a record or a document is not code anyone splits, and
// past 1 MiB it is usually one to keep out of checks, which the repository
// size advice already covers.
var sourceExtensions = map[string]bool{
	".c": true, ".cc": true, ".cpp": true, ".cxx": true, ".h": true, ".hh": true, ".hpp": true, ".hxx": true,
	".cs": true, ".go": true, ".java": true, ".kt": true, ".kts": true, ".scala": true,
	".js": true, ".jsx": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".mts": true, ".cts": true,
	".py": true, ".pyi": true, ".rb": true, ".php": true, ".rs": true, ".swift": true,
}

// isSource says path names a source file someone would split, leaving out a
// minified bundle.
func isSource(name string) bool {
	base := strings.ToLower(path.Base(name))
	ext := path.Ext(base)
	return sourceExtensions[ext] && !strings.HasSuffix(strings.TrimSuffix(base, ext), ".min")
}

// File is one source file at or over Near.
type File struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	// Changed says the check's change touches it.
	Changed bool `json:"changed,omitempty"`
	// Over says it is over Limit.
	Over bool `json:"over,omitempty"`
}

// Report is the checked tree's source files at or over Near, leaving out what
// .bifrostignore and [check] exclude keep out of checks.
type Report struct {
	Limit int64 `json:"limit"`
	Near  int64 `json:"near"`
	// Files names at most ten of them: changed files first, then the
	// largest.
	Files []File `json:"files"`
	// Total counts them all, Changed those the change touches, and Over
	// those over Limit.
	Total   int `json:"total"`
	Changed int `json:"changed,omitempty"`
	Over    int `json:"over"`
}

// Find measures tree, whose change from base is the check's. It returns nil
// when no source file is near the limit.
func Find(ctx context.Context, root, base, tree string) (*Report, error) {
	listing, err := gitx.TreeFilesWithin(ctx, root, tree, gitx.ExportLimits{MaxFile: 1<<63 - 1})
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	var paths []string
	for _, f := range listing {
		if f.Size >= Near && isSource(f.Path) {
			sizes[f.Path] = f.Size
			paths = append(paths, f.Path)
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	excluded, err := reposize.ExcludedPaths(ctx, root, tree, paths)
	if err != nil {
		return nil, err
	}
	paths = without(paths, excluded)
	text, err := textPaths(ctx, root, tree, paths)
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	if base != "" {
		names, err := gitx.ChangedFiles(ctx, root, base, tree)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			changed[name] = true
		}
	}
	report := &Report{Limit: Limit, Near: Near}
	var files []File
	for _, path := range paths {
		if !text[path] {
			continue
		}
		file := File{Path: path, Bytes: sizes[path], Changed: changed[path], Over: sizes[path] > Limit}
		files = append(files, file)
		if file.Over {
			report.Over++
		}
		if file.Changed {
			report.Changed++
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Changed != files[j].Changed {
			return files[i].Changed
		}
		if files[i].Bytes != files[j].Bytes {
			return files[i].Bytes > files[j].Bytes
		}
		return files[i].Path < files[j].Path
	})
	report.Total = len(files)
	report.Files = files[:min(len(files), listed)]
	return report, nil
}

func without(paths []string, excluded map[string]bool) []string {
	kept := paths[:0]
	for _, path := range paths {
		if !excluded[path] {
			kept = append(kept, path)
		}
	}
	return kept
}

// textPaths keeps the paths git calls text by their content, ignoring the
// repository's attributes, as a check does: data a .gitattributes marks
// binary is still read, and an image is not source anyone splits.
func textPaths(ctx context.Context, root, tree string, paths []string) (map[string]bool, error) {
	text := map[string]bool{}
	if len(paths) == 0 {
		return text, nil
	}
	empty, err := gitx.RunContext(ctx, root, nil, "mktree")
	if err != nil {
		return nil, err
	}
	for start := 0; start < len(paths); start += 256 {
		args := []string{"-c", "core.quotePath=false", "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", strings.TrimSpace(empty), tree, "--"}
		for _, path := range paths[start:min(len(paths), start+256)] {
			args = append(args, ":(literal)"+path)
		}
		out, err := gitx.RunWithoutRepoAttributesContext(ctx, root, 16<<20, args...)
		if err != nil {
			return nil, err
		}
		for _, entry := range bytes.Split(out, []byte{0}) {
			added, rest, ok := strings.Cut(string(entry), "\t")
			if !ok {
				continue
			}
			_, path, ok := strings.Cut(rest, "\t")
			if _, err := strconv.Atoi(added); ok && err == nil {
				text[path] = true
			}
		}
	}
	return text, nil
}
