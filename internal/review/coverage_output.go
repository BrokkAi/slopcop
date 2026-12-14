package review

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// A Codex reviewer reads with shell commands, several files in one and often
// several commands in one line. Which of them ran, and whether their output
// was filtered, only a shell can tell, so a command's output decides: it
// opened a file when it printed a run of lines, from the file or from its diff,
// that is unlikely to come from another file.

// shownRun is how many lines in a row, blank ones left out, a command must
// print of a file or a diff to have opened it, whatever the command. A search
// mostly prints the odd line. A file with fewer lines must be printed whole.
const shownRun = 6

// maxShownText bounds how much is compared of a file, a diff or one command's
// output, maxShownOutput how much output of one reviewer is kept to compare,
// and maxShownSources how much of the change is. What is past them opens
// nothing: an agent shows its model far less of one command's output.
const (
	maxShownText    = 1 << 20
	maxShownOutput  = 16 << 20
	maxShownSources = 64 << 20
)

// lineNumber matches the number that nl, cat -n and rg -n put before a line.
var lineNumber = regexp.MustCompile(`^\s*\d+[\t:-]`)

// shownLines is text as its lines that are not blank, each trimmed and ended
// by a newline, with where each starts.
type shownLines struct {
	text   string
	starts []int32
}

func newShownLines(text string, numbered bool) shownLines {
	var b strings.Builder
	var out shownLines
	for line := range strings.Lines(text) {
		if numbered {
			line = line[len(lineNumber.FindString(line)):]
		}
		if line = strings.TrimSpace(line); line != "" {
			out.starts = append(out.starts, int32(b.Len()))
			b.WriteString(line + "\n")
		}
	}
	out.text = b.String()
	return out
}

// runs calls yield with each run of n lines until it returns true, and
// reports whether it did.
func (s shownLines) runs(n int, yield func(string) bool) bool {
	for i := 0; i+n <= len(s.starts); i++ {
		end := int32(len(s.text))
		if i+n < len(s.starts) {
			end = s.starts[i+n]
		}
		if yield(s.text[s.starts[i]:end]) {
			return true
		}
	}
	return false
}

// commandOutput is what one command printed, as it is and with line numbers
// taken off.
type commandOutput struct {
	forms [2]shownLines
	runs  map[string]bool
	// counts are what runCounts worked out.
	counts map[bool]map[string]int
}

func newCommandOutput(text string) *commandOutput {
	o := &commandOutput{forms: [2]shownLines{newShownLines(text, false), newShownLines(text, true)}, runs: map[string]bool{}, counts: map[bool]map[string]int{}}
	for _, form := range o.forms {
		form.runs(shownRun, func(run string) bool { o.runs[run] = true; return false })
	}
	return o
}

// shows reports whether the output holds a run of the source's lines that
// counts for it.
func (o *commandOutput) shows(source shownLines, counts func(run string) bool) bool {
	n := len(source.starts)
	if n == 0 {
		return false
	}
	if n >= shownRun {
		return source.runs(shownRun, func(run string) bool { return o.runs[run] && counts(run) })
	}
	for _, form := range o.forms {
		if strings.Contains("\n"+form.text, "\n"+source.text) {
			return counts(source.text)
		}
	}
	return false
}

// openByOutput marks the changed files whose text a command printed. Files
// share runs of lines, such as a license or a package's imports, and a command
// can name a file it never printed, so only a run that no other file is likely
// to have counts. A file's own text counts only when the command or its output
// names the file, since the text may be an unchanged file's that this one
// copies. A diff names its file itself.
func (m *openedFiles) openByOutput(files reviewedFiles, command, output string) {
	if strings.TrimSpace(output) == "" {
		return
	}
	shown := newCommandOutput(output)
	text := strings.ReplaceAll(command+"\n"+output, `\`, "/")
	for i, f := range files.changed {
		for _, diff := range []bool{true, false} {
			if m.opened[i] || !diff && !namesFile(text, files.repo, f.Path) {
				continue
			}
			m.opened[i] = shown.shows(m.source(files, i, diff), func(run string) bool {
				return m.onlyIn(files, shown, i, diff, run)
			})
		}
	}
}

// namesFile reports whether text holds the whole path of a changed file, from
// the repository's root, from the reviewer's workspace or absolute. Its name
// alone could be that of another file.
func namesFile(text, repo, name string) bool {
	repo = filepath.ToSlash(repo) + "/"
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		start := from + i
		end := start + len(name)
		from = start + 1
		if end < len(text) && inPath(text[end]) {
			continue
		}
		before := text[:start]
		if rest, ok := strings.CutSuffix(before, repo); ok {
			before = rest
		} else {
			before = strings.TrimSuffix(strings.TrimSuffix(before, "repo/"), "./")
		}
		if before == "" || !inPath(before[len(before)-1]) {
			return true
		}
	}
}

// inPath reports whether a byte next to a path makes it part of a longer one.
func inPath(c byte) bool {
	return c >= utf8.RuneSelf || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || strings.IndexByte("_./-", c) >= 0
}

// onlyIn reports whether a run of lines holds a line like one the change of
// file i wrote, so an unchanged file is unlikely to have it, and no other
// changed file, or diff, has the run. A diff without a hunk, as of a changed
// mode or an empty file, is the line that names its file and what follows.
func (m *openedFiles) onlyIn(files reviewedFiles, shown *commandOutput, i int, diff bool, run string) bool {
	changed := false
	for line := range strings.Lines(run) {
		if diff {
			changed = changed || strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, "@@") || strings.HasPrefix(line, "diff --git ")
		} else {
			changed = changed || m.added(files, i)[line]
		}
	}
	if !changed {
		return false
	}
	if strings.Count(run, "\n") == shownRun {
		return m.runCounts(files, shown, diff)[run] == 1
	}
	for j := range files.changed {
		if j != i && strings.Contains("\n"+m.source(files, j, diff).text, "\n"+run) {
			return false
		}
	}
	return true
}

// runCounts is how many changed files, or diffs, hold each run of lines of an
// output. It keeps no other run, so a large change does not make it large.
func (m *openedFiles) runCounts(files reviewedFiles, shown *commandOutput, diff bool) map[string]int {
	if counts := shown.counts[diff]; counts != nil {
		return counts
	}
	counts := map[string]int{}
	for j := range files.changed {
		seen := map[string]bool{}
		m.source(files, j, diff).runs(shownRun, func(run string) bool {
			if shown.runs[run] && !seen[run] {
				seen[run] = true
				counts[run]++
			}
			return false
		})
	}
	shown.counts[diff] = counts
	return counts
}

// added are the lines the change of file i adds, as shownLines holds them.
func (m *openedFiles) added(files reviewedFiles, i int) map[string]bool {
	if lines := m.addedLines[i]; lines != nil {
		return lines
	}
	lines := map[string]bool{}
	for line := range strings.Lines(m.source(files, i, true).text) {
		if text, ok := strings.CutPrefix(line, "+"); ok && strings.TrimSpace(text) != "" {
			lines[strings.TrimSpace(text)+"\n"] = true
		}
	}
	m.addedLines[i] = lines
	return lines
}

// source reads changed file i or its diff to compare with output, once. One
// that cannot be read, as a deleted file, has no lines. A diff starts at the
// lines that name its file, which tell the diffs of two files with the same
// content apart; they are too few to count without lines of the first hunk.
func (m *openedFiles) source(files reviewedFiles, i int, diff bool) shownLines {
	dir, name := files.repo, files.changed[i].Path
	if diff {
		dir, name = files.patchesDir, files.changed[i].Patch
	}
	if dir == "" {
		return shownLines{}
	}
	file := filepath.Join(dir, filepath.FromSlash(name))
	if s, ok := m.sources[file]; ok {
		return s
	}
	var text string
	if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() {
		if f, err := os.Open(file); err == nil {
			data, _ := io.ReadAll(io.LimitReader(f, int64(min(maxShownText, maxShownSources-m.kept))))
			f.Close()
			text = string(data)
			m.kept += len(text)
		}
	}
	if diff {
		if i := strings.Index(text, "\n@@ "); i >= 0 {
			text = text[strings.LastIndex(text[:i], "\n--- ")+1:]
		}
	}
	s := newShownLines(text, false)
	m.sources[file] = s
	return s
}
