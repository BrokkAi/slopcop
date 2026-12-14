package review

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// readFence confines the reads a reviewer asks permission for to the
// directories it reviews: the workspace its change is exported into, never
// the checkout. A repository can hold a symbolic
// link or a prompt that steers a reviewer towards a credentials file, so a
// path is judged by where it resolves, not how it is written.
type readFence struct {
	// cwd is the session's working directory, against which relative
	// paths resolve.
	cwd string
	// dirs are the allowed directories, each as written and as resolved.
	dirs []string
}

// newReadFence allows reads in each of dirs. The first is the session's
// working directory.
func newReadFence(dirs ...string) *readFence {
	f := &readFence{}
	for i, d := range dirs {
		if d == "" {
			continue
		}
		d = filepath.Clean(d)
		if i == 0 {
			f.cwd = d
		}
		f.dirs = append(f.dirs, d)
		if r, err := filepath.EvalSymlinks(d); err == nil && r != d {
			f.dirs = append(f.dirs, r)
		}
	}
	return f
}

// pathKeys are the tool-input fields adapters use for the file or directory a
// read or search acts on.
var pathKeys = []string{"path", "file_path", "filePath", "notebook_path", "abs_path", "absolute_path", "dir", "directory", "cwd"}

// inputPaths lists the files and directories a tool's input names.
func inputPaths(input map[string]any) []string {
	var paths []string
	for _, k := range pathKeys {
		if s, ok := input[k].(string); ok && s != "" {
			paths = append(paths, s)
		}
	}
	if list, ok := input["paths"].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok && s != "" {
				paths = append(paths, s)
			}
		}
	}
	return paths
}

// outside returns a path the request would read outside the fence, a note for
// a read that names no path, or "" when the request stays inside. A search
// that names no path searches the working directory. tool is the tool the
// adapter named, or "" when it named none.
func (f *readFence) outside(call acp.ToolCallUpdate, tool string) string {
	var paths []string
	for _, l := range call.Locations {
		paths = append(paths, l.Path)
	}
	if input, ok := call.RawInput.(map[string]any); ok {
		paths = append(paths, inputPaths(input)...)
		// A glob pattern can carry its own directory, absolute, climbing
		// with "..", or through a link. A grep pattern is a regular
		// expression that only looks like a path, such as a route, and reads
		// nothing itself, so a tool known to be a grep is judged by its
		// paths alone. For any other, the pattern counts only when the
		// directory it names exists, read from the directory the search
		// names: a pattern that names nothing on disk matches nothing.
		named := len(paths)
		if s, ok := input["pattern"].(string); ok && s != "" && tool != claudeGrep {
			// Only the part before the first wildcard is resolved below, so
			// a ".." after it could climb out unchecked.
			if climbsAfterWildcard(s) {
				return s
			}
			from := f.cwd
			if named > 0 {
				from = paths[0]
			}
			if base := f.patternDir(from, s); base != "" {
				paths = append(paths, base)
			}
		}
		// A search that names no directory searches the working one.
		if named == 0 && call.Kind != nil && *call.Kind == acp.ToolKindSearch {
			paths = append(paths, f.cwd)
		}
	}
	search := call.Kind != nil && *call.Kind == acp.ToolKindSearch
	if len(paths) == 0 {
		if !search {
			return "(no path given)"
		}
		paths = []string{f.cwd}
	}
	for _, p := range paths {
		if !f.allows(p) {
			return p
		}
	}
	// A wildcard or a recursive search can pass through a link below the
	// directory it names, so a search of a directory holding a link out of
	// the tree is refused too.
	if search {
		for _, p := range paths {
			if link := f.linkOut(p); link != "" {
				return link
			}
		}
	}
	return ""
}

// linkWalkLimit bounds the entries linkOut visits; a larger directory is
// refused rather than searched unchecked.
const linkWalkLimit = 100_000

// linkOut returns a symbolic link below the directory p that leads outside
// the fence, a note when p is too large to check, or "". A link that stays
// inside is followed into its target, which may hold a link out in turn.
func (f *readFence) linkOut(p string) string {
	p = f.absolute(p)
	start, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	found, seen := "", 0
	queue, visited := []string{start}, map[string]bool{}
	for len(queue) > 0 && found == "" {
		dir := queue[0]
		queue = queue[1:]
		if info, err := os.Stat(dir); err != nil || !info.IsDir() || visited[dir] {
			continue
		}
		visited[dir] = true
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if seen++; seen > linkWalkLimit {
				found = p + " (too many files to check for links out of the tree)"
				return fs.SkipAll
			}
			if d.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			if !f.allows(path) {
				found = path
				return fs.SkipAll
			}
			if target, err := filepath.EvalSymlinks(path); err == nil {
				queue = append(queue, target)
			}
			return nil
		})
	}
	return found
}

// allows reports whether p, resolved against the working directory and
// through any symbolic links, stays inside an allowed directory.
func (f *readFence) allows(p string) bool {
	if strings.HasPrefix(p, "~") {
		// The adapter expands ~ itself, to a home directory this check
		// cannot be sure of.
		return false
	}
	p = f.absolute(p)
	resolved, err := filepath.EvalSymlinks(p)
	if errors.Is(err, fs.ErrNotExist) {
		resolved, err = resolveExisting(filepath.Clean(p))
	}
	if err != nil {
		return false
	}
	return f.inside(filepath.Clean(p)) && f.inside(resolved)
}

// absolute reads p from the working directory. It does not use
// filepath.Join, which would clean away a "..": the adapter applies it after
// following the link before it. On Windows a path such as \etc\passwd, rooted
// but with no drive, is on the working directory's drive, and one such as
// C:foo, with a drive but not rooted, is left as written, so it is never
// inside.
func (f *readFence) absolute(p string) string {
	if filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
		return p
	}
	if rooted(p) {
		return filepath.VolumeName(f.cwd) + p
	}
	return f.cwd + string(filepath.Separator) + p
}

// rooted reports whether p names its own starting point: absolute, on a
// drive, or from the root of the current one.
func rooted(p string) bool {
	return filepath.IsAbs(p) || filepath.VolumeName(p) != "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, string(filepath.Separator))
}

func (f *readFence) inside(p string) bool {
	for _, d := range f.dirs {
		if pathInside(d, p) {
			return true
		}
	}
	return false
}

// resolveExisting resolves the symbolic links in the longest existing prefix
// of p, keeping the rest as written: a path that does not exist yet can still
// lead out through a linked parent.
func resolveExisting(p string) (string, error) {
	rest := ""
	for {
		r, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(r, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// patternDir is the directory part of a glob pattern before its first
// wildcard, read from dir, itself read from the working directory, or ""
// when nothing exists there. "~" is kept, since the adapter expands it.
func (f *readFence) patternDir(dir, pattern string) string {
	base := pattern
	if i := strings.IndexAny(pattern, "*?[{"); i >= 0 {
		base = filepath.Dir(pattern[:i] + "x")
	}
	if strings.HasPrefix(base, "~") {
		return base
	}
	if rooted(base) {
		base = f.absolute(base)
	} else {
		base = f.absolute(dir) + string(filepath.Separator) + base
	}
	if _, err := os.Lstat(base); err != nil {
		return ""
	}
	return base
}

// climbsAfterWildcard reports whether a pattern has a ".." path component
// after its first wildcard.
func climbsAfterWildcard(pattern string) bool {
	i := strings.IndexAny(pattern, "*?[{")
	if i < 0 {
		return false
	}
	for _, part := range strings.FieldsFunc(pattern[i:], func(r rune) bool { return r == '/' || r == filepath.Separator }) {
		if part == ".." {
			return true
		}
	}
	return false
}
