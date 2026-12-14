package review

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// coverageFiles writes a Codex reviewer's workspace for a change of four files,
// the last one deleted, and returns where it is.
func coverageFiles(t *testing.T) reviewedFiles {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := reviewedFiles{cwd: dir, repo: filepath.Join(dir, "repo"), patchesDir: dir, changed: []gitx.ChangedPath{
		{Path: "a.go", Patch: "patches/000001.patch", Lines: 10},
		{Path: "in/b.go", Patch: "patches/000002.patch", Lines: 20},
		{Path: "in/tiny.txt", Patch: "patches/000003.patch", Lines: 30},
		{Path: "gone.go", Patch: "patches/000004.patch", Lines: 40},
	}}
	// An unchanged file that in/b.go copies.
	write("repo/old/original.go", linesOf("in/b", 1, 20))
	write("repo/old/in/b.go", linesOf("in/b", 1, 20))
	for i, f := range files.changed {
		// The files share their first lines, as two with one license do.
		content := linesOf("a license", 1, 8) + "\n" + linesOf(strings.TrimSuffix(f.Path, ".go"), 1, 20)
		if f.Path == "in/tiny.txt" {
			content = "tiny one\n\ntiny two\n"
		}
		if f.Path != "gone.go" {
			write("repo/"+f.Path, content)
		}
		write(f.Patch, "diff --git a/"+f.Path+" b/"+f.Path+"\nindex 1..2 100644\n--- a/"+f.Path+"\n+++ b/"+f.Path+"\n@@ -"+strconv.Itoa(i+1)+",9 +1,9 @@\n+"+strings.ReplaceAll(strings.TrimSpace(content), "\n", "\n+")+"\n")
	}
	return files
}

func linesOf(name string, from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&b, "\tline %d of %s\n", i, name)
	}
	return b.String()
}

// TestCommandsOpenTheFilesTheyPrint runs real commands in the workspace and
// checks which files their output opened.
func TestCommandsOpenTheFilesTheyPrint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the commands are for sh")
	}
	files := coverageFiles(t)
	for _, tc := range []struct {
		command string
		want    []int
	}{
		{"cat patches/000001.patch patches/000004.patch", []int{1, 4}},
		{"sed -n '12,19p' repo/a.go; nl -ba repo/in/b.go | head -22", []int{1, 2}},
		{"grep -n '' repo/a.go", []int{1}},
		{"cd repo && cat in/b.go ./in/tiny.txt", []int{2, 3}},
		{`cat "$PWD/repo/a.go"; echo "$PWD/repo/a.go"`, []int{1}},
		{"cat patches/*.patch", []int{1, 2, 3, 4}},
		{`for f in patches/00000[13].patch; do echo "== $f"; cat "$f"; done`, []int{1, 3}},
		{"ls repo/*.go; cat repo/*.go", []int{1}},
		{"cat repo/a.go; grep nothing repo/a.go", []int{1}},
		// Commands that stop early, skip a branch or fail.
		{`for f in patches/*.patch; do cat "$f"; break; done`, []int{1}},
		{"cat missing.txt && cat repo/a.go; echo done", nil},
		{"diff repo/in/tiny.txt patches.txt && cat repo/a.go", nil},
		{"grep -q nothing repo/a.go || cat repo/in/b.go", []int{2}},
		{"if grep -q nothing repo/a.go; then cat repo/in/b.go; else cat repo/a.go; fi", []int{1}},
		// Output that shows matches, names, counts or headers only.
		{"grep -n 'line 7 ' repo/a.go repo/in/b.go; cat repo/a.go | sed -n '/line 3 /p'", nil},
		{"wc -l < repo/a.go; grep -c . repo/a.go; awk 'END {print NR}' repo/a.go; ls -l repo/a.go", nil},
		{"head -n 4 patches/*.patch", nil},
		{"cat repo/a.go > /dev/null", nil},
		{"cat repo/old/original.go", nil},
		{"cat repo/old/*.go", nil},
		{"cat repo/old/in/b.go", nil},
		{"cd repo/old/in && cat b.go", nil},
		// Lines that files share open none of them.
		{"head -n 8 repo/a.go", nil},
		{"for f in repo/*.go repo/in/*.go; do head -n 8 $f; break; done", nil},
		{"wc -l repo/*.go repo/in/*.go && cat repo/in/b.go", []int{2}},
		{"cat repo/gone.go", nil},
	} {
		run := exec.Command("sh", "-c", tc.command)
		run.Dir = files.cwd
		output, _ := run.CombinedOutput()
		m := newOpenedFiles(files)
		m.openByOutput(files, tc.command, string(output))
		var got []int
		for i, opened := range m.opened {
			if opened {
				got = append(got, i+1)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: opened %v, want %v", tc.command, got, tc.want)
		}
	}
}

func TestNamesFile(t *testing.T) {
	for _, tc := range []struct {
		text, name string
		want       bool
	}{
		{"cat in/b.go", "in/b.go", true},
		{"cat ./repo/in/b.go|head", "in/b.go", true},
		{`cat "/w/repo/in/b.go"`, "in/b.go", true},
		{"cat old/in/b.go in/b.go", "in/b.go", true},
		{"cat old/in/b.go in/b.go.bak", "in/b.go", false},
		{"cat /other/in/b.go", "in/b.go", false},
		{"cat xin/b.go", "in/b.go", false},
		// Git allows a name that is not UTF-8.
		{"cat repo/\xff.go", "\xff.go", true},
		{"cat repo/a.go", "\xff.go", false},
	} {
		if got := namesFile(tc.text, "/w/repo", tc.name); got != tc.want {
			t.Errorf("%q in %q: %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

// TestOutputKeptIsBounded checks that a command's output is cut, and not
// dropped, at the most that is compared.
func TestOutputKeptIsBounded(t *testing.T) {
	var tracker readTracker
	for range 3 {
		tracker.observe(commandOutputUpdate(acp.StartToolCall("1", "cat"), strings.Repeat("x", maxShownText-1)))
	}
	if got := tracker.call("1").output.Len(); got != maxShownText || tracker.kept != maxShownText {
		t.Fatalf("kept %d, %d in all, want %d", got, tracker.kept, maxShownText)
	}
}

// TestDiffsWithoutAHunkAreOpened checks that printing the whole diff of a
// changed mode opens its file, and only that one.
func TestDiffsWithoutAHunkAreOpened(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "patches"), 0700); err != nil {
		t.Fatal(err)
	}
	files := reviewedFiles{cwd: dir, repo: filepath.Join(dir, "repo"), patchesDir: dir}
	var diffs []string
	for i, name := range []string{"a.sh", "b.sh"} {
		diff := "diff --git a/" + name + " b/" + name + "\nold mode 100644\nnew mode 100755\n"
		patch := fmt.Sprintf("patches/%06d.patch", i+1)
		if err := os.WriteFile(filepath.Join(dir, patch), []byte(diff), 0600); err != nil {
			t.Fatal(err)
		}
		files.changed = append(files.changed, gitx.ChangedPath{Path: name, Patch: patch})
		diffs = append(diffs, diff)
	}
	m := newOpenedFiles(files)
	m.openByOutput(files, "cat patches/000002.patch", diffs[1])
	if !slices.Equal(m.opened, []bool{false, true}) {
		t.Fatalf("%v", m.opened)
	}
}

func TestToolCallsOpenFiles(t *testing.T) {
	files := coverageFiles(t)
	dir := files.cwd
	patch := func(name string) map[string]any {
		return map[string]any{"file_path": filepath.Join(dir, "patches", name)}
	}
	var tracker readTracker
	for _, u := range []acp.SessionUpdate{
		// Read whole, with the file named only in an update.
		acp.StartToolCall("1", "Read File", acp.WithStartKind(acp.ToolKindRead), acp.WithStartRawInput(map[string]any{})),
		acp.UpdateToolCall("1", acp.WithUpdateRawInput(patch("000001.patch"))),
		acp.UpdateToolCall("1", acp.WithUpdateStatus(acp.ToolCallStatusCompleted)),
		// A read that failed after it was logged as done.
		acp.StartToolCall("2", "read_diff", acp.WithStartKind(acp.ToolKindRead), acp.WithStartStatus(acp.ToolCallStatusCompleted), acp.WithStartRawInput(patch("000002.patch"))),
		acp.UpdateToolCall("2", acp.WithUpdateStatus(acp.ToolCallStatusFailed)),
		// A search in one file.
		acp.StartToolCall("3", "grep", acp.WithStartKind(acp.ToolKindSearch), acp.WithStartStatus(acp.ToolCallStatusCompleted), acp.WithStartRawInput(map[string]any{"path": filepath.Join(dir, "repo", "in", "b.go")})),
		// A path from the working directory, in the locations.
		acp.StartToolCall("4", "Read", acp.WithStartKind(acp.ToolKindRead), acp.WithStartStatus(acp.ToolCallStatusCompleted), acp.WithStartLocations([]acp.ToolCallLocation{{Path: "patches/000004.patch"}})),
		// A search by Copilot, which calls it "other" and names a file.
		acp.StartToolCall("6", "Searching for 'TODO'", acp.WithStartKind(acp.ToolKindOther), acp.WithStartStatus(acp.ToolCallStatusCompleted),
			acp.WithStartRawInput(map[string]any{"pattern": "TODO", "paths": filepath.Join(dir, "repo", "in", "b.go")}),
			acp.WithStartLocations([]acp.ToolCallLocation{{Path: filepath.Join(dir, "repo", "in", "b.go")}})),
		// A command that exited non-zero after printing a file, in pieces.
		commandOutputUpdate(acp.StartToolCall("5", "cat", acp.WithStartKind(acp.ToolKindExecute), acp.WithStartRawInput(map[string]any{"command": "cat repo/in/tiny.txt; rg nothing"})), "tiny one\n\nti"),
		commandOutputUpdate(acp.UpdateToolCall("5", acp.WithUpdateStatus(acp.ToolCallStatusFailed)), "ny two\n"),
	} {
		tracker.observe(u)
	}
	got := tracker.coverage(files)
	if got.Files != 4 || got.Opened != 3 || got.ChangedLines != 100 || got.OpenedLines != 80 || !slices.Equal(got.NotOpened, []string{"in/b.go"}) {
		t.Fatalf("%+v", got)
	}
	// A later prompt may start the call ids over.
	tracker.turn++
	tracker.observe(acp.StartToolCall("1", "grep", acp.WithStartKind(acp.ToolKindSearch), acp.WithStartStatus(acp.ToolCallStatusFailed)))
	if got = tracker.coverage(files); got.Opened != 3 {
		t.Fatalf("%+v", got)
	}
	// Grok reads through the client.
	tracker.served = []string{filepath.Join(dir, "repo", "in", "b.go")}
	if got = tracker.coverage(files); got.Opened != 4 {
		t.Fatalf("%+v", got)
	}
}

// commandOutputUpdate adds a piece of a command's output to an update, as the
// Codex adapter sends it.
func commandOutputUpdate(u acp.SessionUpdate, data string) acp.SessionUpdate {
	meta := map[string]any{"terminal_output_delta": map[string]any{"data": data}}
	if u.ToolCall != nil {
		u.ToolCall.Meta = meta
	} else {
		u.ToolCallUpdate.Meta = meta
	}
	return u
}

// TestReviewReportsCoverage checks coverage end to end, for a reviewer that
// reads an export in its workspace and one that reads the repository, over
// both passes, and that a reused review keeps it.
func TestReviewReportsCoverage(t *testing.T) {
	root, _, store := reviewRepo(t)
	git := func(args ...string) string {
		t.Helper()
		v, err := gitx.Run(root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	base := git("rev-parse", "HEAD")
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(strings.Repeat("line\n", secondPassLines)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("rm", "-q", "change.txt")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "files")
	capture, err := NewCapture(root, base, git("rev-parse", "HEAD^{tree}"))
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Haiku}, SecondPass: true, Adapters: map[string][]string{
		"codex":  fakeAdapter("runs-cat", "gpt-6.1-terra", trace),
		"claude": fakeAdapter("reads", "haiku", trace+"2"),
	}}}
	for _, reused := range []bool{false, true} {
		v := Run(context.Background(), store, capture, o)
		if v.Status != StatusClean || v.Reused != reused || len(v.Reviewers) != 2 {
			t.Fatalf("%+v", v)
		}
		for _, r := range v.Reviewers {
			c := r.Coverage
			if c == nil || c.Files != 4 || c.Opened != 2 || c.OpenedLines != 2*secondPassLines || c.ChangedLines <= 3*secondPassLines || !slices.Equal(c.NotOpened, []string{"c.txt", "change.txt"}) {
				t.Errorf("reused %v, %s: %+v", reused, r.Name, c)
			}
		}
	}
}
