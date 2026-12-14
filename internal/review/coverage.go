package review

import (
	"path"
	"path/filepath"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// Coverage is how much of the change a reviewer opened, as its tool calls
// show: a changed file counts once the reviewer read its diff or the file
// itself. It says a file was opened, not that all of it was read, and a file
// a search only matched in is not opened.
type Coverage struct {
	// Files is how many changed files the reviewer was asked to review, and
	// Opened how many of them it opened.
	Files  int `json:"files"`
	Opened int `json:"opened"`
	// ChangedLines is how many lines the change adds and deletes in Files,
	// and OpenedLines how many of those are in the opened files.
	ChangedLines int `json:"changedLines"`
	OpenedLines  int `json:"openedLines"`
	// NotOpened lists the changed files no tool call is known to have opened.
	NotOpened []string `json:"notOpened,omitempty"`
}

// readTracker follows a reviewer's tool calls to tell which changed files it
// opened. reviewClient guards it with its mutex.
type readTracker struct {
	calls map[turnCall]*trackedCall
	// turn counts the prompts of the session so far: an adapter may start its
	// call ids over with each one.
	turn int
	// served are the paths read through the client, as Grok reads.
	served []string
	// kept is how much command output the calls hold.
	kept int
}

// turnCall names a tool call within a session.
type turnCall struct {
	turn int
	id   acp.ToolCallId
}

// trackedCall is what a tool call's start and its updates said so far. An
// adapter may name the file only in an update, as Claude Code does.
type trackedCall struct {
	kind   acp.ToolKind
	status acp.ToolCallStatus
	paths  []string
	// command is the command line of a call that runs one, and output what
	// the command printed.
	command string
	output  strings.Builder
	// search is set on a call that looks for a pattern, which shows matches
	// and not the file it names.
	search bool
}

// observe records what a session update says about a tool call.
func (t *readTracker) observe(u acp.SessionUpdate) {
	switch {
	case u.ToolCall != nil:
		c := t.call(u.ToolCall.ToolCallId)
		c.kind = u.ToolCall.Kind
		t.merge(c, u.ToolCall.Status, u.ToolCall.Locations, u.ToolCall.RawInput, u.ToolCall.Meta)
	case u.ToolCallUpdate != nil:
		c := t.call(u.ToolCallUpdate.ToolCallId)
		if u.ToolCallUpdate.Kind != nil {
			c.kind = *u.ToolCallUpdate.Kind
		}
		var status acp.ToolCallStatus
		if u.ToolCallUpdate.Status != nil {
			status = *u.ToolCallUpdate.Status
		}
		t.merge(c, status, u.ToolCallUpdate.Locations, u.ToolCallUpdate.RawInput, u.ToolCallUpdate.Meta)
	}
}

func (t *readTracker) call(id acp.ToolCallId) *trackedCall {
	if t.calls == nil {
		t.calls = map[turnCall]*trackedCall{}
	}
	key := turnCall{t.turn, id}
	c := t.calls[key]
	if c == nil {
		c = &trackedCall{}
		t.calls[key] = c
	}
	return c
}

func (t *readTracker) merge(c *trackedCall, status acp.ToolCallStatus, locations []acp.ToolCallLocation, rawInput any, meta map[string]any) {
	if status != "" {
		c.status = status
	}
	for _, l := range locations {
		c.paths = append(c.paths, l.Path)
	}
	if input, ok := rawInput.(map[string]any); ok {
		c.paths = append(c.paths, inputPaths(input)...)
		// Copilot reports a search as kind "other", as it does other tools.
		for _, k := range []string{"pattern", "query"} {
			if _, ok := input[k].(string); ok {
				c.search = true
			}
		}
		if command, ok := input["command"].(string); ok && command != "" {
			c.command = command
		}
	}
	// The Codex adapter streams a command's output in pieces.
	if piece, ok := meta["terminal_output_delta"].(map[string]any); ok {
		if data, ok := piece["data"].(string); ok {
			data = data[:min(len(data), maxShownText-c.output.Len(), maxShownOutput-t.kept)]
			t.kept += len(data)
			c.output.WriteString(data)
		}
	}
}

// reviewedFiles is where a reviewer finds the changed files: its session's
// working directory, the directory holding the repository's files, and the
// one holding the exported patches, "" when it has none.
type reviewedFiles struct {
	changed               []gitx.ChangedPath
	cwd, repo, patchesDir string
}

// coverage works out which changed files the tool calls opened.
func (t *readTracker) coverage(files reviewedFiles) *Coverage {
	m := newOpenedFiles(files)
	for _, p := range t.served {
		m.openPath(files.cwd, p)
	}
	for _, c := range t.calls {
		switch {
		case c.command != "":
			// A command that exits non-zero, as when the rg at its end finds
			// nothing, is marked failed though the reviewer saw its output.
			m.openByOutput(files, c.command, c.output.String())
		case c.search || c.status != acp.ToolCallStatusCompleted:
		case c.kind == "" || c.kind == acp.ToolKindRead || c.kind == acp.ToolKindOther:
			for _, p := range c.paths {
				m.openPath(files.cwd, p)
			}
		}
	}
	out := &Coverage{Files: len(files.changed)}
	for i, f := range files.changed {
		out.ChangedLines += f.Lines
		if m.opened[i] {
			out.Opened++
			out.OpenedLines += f.Lines
		} else {
			out.NotOpened = append(out.NotOpened, f.Path)
		}
	}
	return out
}

// openedFiles matches the paths a reviewer read with the changed files.
type openedFiles struct {
	opened []bool
	// byPath holds each absolute, slash-separated path of a changed file or
	// its patch, and the index of that changed file.
	byPath map[string]int
	// sources are the changed files and diffs compared with output so far.
	sources map[string]shownLines
	// kept is how much text the sources hold.
	kept int
	// addedLines are what added worked out.
	addedLines map[int]map[string]bool
}

func newOpenedFiles(files reviewedFiles) *openedFiles {
	m := &openedFiles{opened: make([]bool, len(files.changed)), byPath: map[string]int{}, sources: map[string]shownLines{},
		addedLines: map[int]map[string]bool{}}
	repos, patches := pathForms(files.repo), pathForms(files.patchesDir)
	for i, f := range files.changed {
		for _, dir := range repos {
			m.byPath[path.Join(filepath.ToSlash(dir), f.Path)] = i
		}
		for _, dir := range patches {
			m.byPath[path.Join(filepath.ToSlash(dir), f.Patch)] = i
		}
	}
	return m
}

// openPath marks the changed file that p, read from cwd, names.
func (m *openedFiles) openPath(cwd, p string) {
	if i, ok := m.byPath[absoluteSlash(cwd, p)]; ok {
		m.opened[i] = true
	}
}

// absoluteSlash is p read from cwd, cleaned and with forward slashes.
func absoluteSlash(cwd, p string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return filepath.ToSlash(filepath.Clean(p))
}
