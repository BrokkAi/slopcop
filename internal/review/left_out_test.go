package review

import (
	"fmt"
	"strings"
	"testing"
)

// A change with files left out of the reviewed tree names them in the
// prompt, with their change and why they were left out, and tells the
// reviewers not to report a reference to one as missing
// (BrokkAi/slopcop#361). One with none has the prompt it had before.
func TestLeftOutFilesAreNamedInThePrompt(t *testing.T) {
	capture := Capture{BaseTree: "base", Tree: "tree", DiffTree: "diff", Numstat: "1\t0\ttests/cases/post.toml", ChangedLines: 1}
	plain := reviewPrompt("/repo", capture, intent{Source: intentNone}, "", "/patches", "claude")
	if strings.Contains(plain, "left out") || !strings.Contains(plain, "Large data artifacts were omitted") {
		t.Fatalf("a change without left-out files:\n%s", plain)
	}
	capture.LeftOut = []LeftOutFile{
		{Path: "data/big.json", Change: "modified", Bytes: 600000, Reason: "large-json"},
		{Path: "tests/fixtures/odd <name>", Change: "deleted", Bytes: 4, Reason: "excluded"},
		{Path: "tests/fixtures/post/body.json", Change: "added", Bytes: 3, Reason: "excluded"},
	}
	prompt := reviewPrompt("/repo", capture, intent{Source: intentNone}, "", "/patches", "claude")
	for _, want := range []string{
		"## Files left out of this review",
		"<left_out_files source=\"slopcop check\" trust=\"deterministic\" columns=\"path, change, size, reason\">\n" +
			"data/big.json\tmodified\t600000 bytes\tlarge JSON data file\n" +
			"\"tests/fixtures/odd <name>\"\tdeleted\t4 bytes\texcluded by .bifrostignore or [check] exclude\n" +
			"tests/fixtures/post/body.json\tadded\t3 bytes\texcluded by .bifrostignore or [check] exclude\n" +
			"</left_out_files>",
		"Do not report a reference to an added or modified one as missing",
		"say that the file was not reviewed",
		"a modified or deleted one holds its base version",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Large data artifacts were omitted") || strings.Contains(prompt, "cut to fit") {
		t.Errorf("prompt keeps the old note or calls a whole list cut:\n%s", prompt)
	}
	// The section comes after the change's files and before the rules for
	// reading them.
	if files, section, rules := strings.Index(prompt, "</changed_files>"), strings.Index(prompt, "## Files left out"), strings.Index(prompt, "Per-file diffs for"); !(files < section && section < rules) {
		t.Errorf("section is misplaced in the prompt:\n%s", prompt)
	}
}

// A list too long to show whole says so, so a reviewer does not take a
// path it lacks for one missing from the change.
func TestCutLeftOutListSaysSo(t *testing.T) {
	var files []LeftOutFile
	for i, size := 0, 0; size <= changedFilesLimit; i++ {
		file := LeftOutFile{Path: fmt.Sprintf("tests/fixtures/a-long-directory-name/case-%05d.json", i), Change: "added", Bytes: 10, Reason: "excluded"}
		files = append(files, file)
		size += len(file.Path) + 60
	}
	brief := leftOutBrief(files)
	if !strings.Contains(brief, "…[left-out files omitted]…") || !strings.Contains(brief, fmt.Sprintf("names only some of the %d files left out", len(files))) {
		t.Errorf("a cut list's brief:\n%s", brief[len(brief)-800:])
	}
}

// A saved review is reused only for the same left-out files, since they
// change the prompt.
func TestLeftOutFilesAreInTheReuseKey(t *testing.T) {
	r := reviewWithTwoFindings(t)
	before := r.prompts(t)
	r.capture.LeftOut = []LeftOutFile{{Path: "tests/fixtures/x.json", Change: "added", Bytes: 3, Reason: "excluded"}}
	if v := r.run(); v.Reused || r.prompts(t) == before {
		t.Fatalf("a change with new left-out files reused the review: %+v", v)
	}
	if v := r.run(); !v.Reused {
		t.Fatalf("the same left-out files were reviewed again: %+v", v)
	}
	r.capture.LeftOut = nil
	if v := r.run(); v.Reused {
		t.Fatalf("a change whose files are no longer left out reused the review: %+v", v)
	}
}
