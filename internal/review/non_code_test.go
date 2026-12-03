package review

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// pinnedNonCodeBrief is the hash of the brief a review's non-code files add
// to its prompt, at pinnedRevision. A change to the brief must raise
// reviewRevision like any other change to the prompt.
const pinnedNonCodeBrief = "44743c21170543a3e0b93d5599b494b4b643b05c500fe356c9d7c4a11770c143"

// The prompt of a change with no non-code file is what it was before the
// scope existed, so reviews saved then are still reused; one with non-code
// files names them and tells the reviewers how to read them, where the
// rubric says to ignore documentation.
func TestNonCodeFilesGetTheirOwnBrief(t *testing.T) {
	capture := Capture{BaseTree: "base", Tree: "tree", Numstat: "1\t1\ta.go\n2\t0\tdocs/guide.md", ChangedLines: 4}
	plain := reviewPrompt("/repo", capture, intent{Source: intentNone}, "", "/patches", "claude")
	if strings.Contains(plain, "Non-code files") || strings.Contains(plain, "non_code") {
		t.Fatalf("a change without non-code files mentions the scope:\n%s", plain)
	}
	capture.NonCode = []string{"docs/guide.md", "docs/odd <name>.md"}
	prompt := reviewPrompt("/repo", capture, intent{Source: intentNone}, "", "/patches", "claude")
	brief := nonCodeBrief(capture.NonCode)
	if strings.Replace(prompt, brief, "", 1) != plain {
		t.Fatalf("the non-code brief is not the only difference:\n%s", prompt)
	}
	for _, want := range []string{
		"## Non-code files",
		"<non_code_files source=\"[review] non_code of .slopcop/config.toml\" trust=\"deterministic\">\ndocs/guide.md\n\"docs/odd <name>.md\"\n</non_code_files>",
		"not as code",
		"wrong or out of date against the code in this change",
		"a reference that does not resolve",
		"The guideline above to ignore documentation and typos does not apply to these files.",
		"Every other changed file is code",
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief lacks %q:\n%s", want, brief)
		}
	}
	// The brief comes before the task's rules for reading the change, and
	// after the list of changed files it refers to.
	if files, rules := strings.Index(prompt, "</changed_files>"), strings.Index(prompt, "Repository root:"); !(files < strings.Index(prompt, brief) && strings.Index(prompt, brief) < rules) {
		t.Errorf("brief is misplaced in the prompt:\n%s", prompt)
	}
	sum := sha256.Sum256([]byte(nonCodeBrief([]string{"docs/guide.md"})))
	if got := hex.EncodeToString(sum[:]); got != pinnedNonCodeBrief {
		t.Fatalf("revision %d renders the non-code brief as %s, pinned as %s.\n"+
			"A change to it must raise reviewRevision, so saved reviews run again; then pin it here.", reviewRevision, got, pinnedNonCodeBrief)
	}
}

// A list of non-code files too long to show whole is cut, and the brief then
// stops calling every file it does not name code: a documentation file whose
// name was cut is still reviewed as documentation.
func TestCutNonCodeListDoesNotCallTheRestCode(t *testing.T) {
	var paths []string
	for i := 0; len(strings.Join(paths, "\n")) <= changedFilesLimit; i++ {
		paths = append(paths, fmt.Sprintf("docs/a-long-directory-name/page-%05d.md", i))
	}
	brief := nonCodeBrief(paths)
	if !strings.Contains(brief, "…[non-code files omitted]…") || strings.Contains(brief, "Every other changed file is code") ||
		!strings.Contains(brief, fmt.Sprintf("names only some of the %d non-code files", len(paths))) ||
		!strings.Contains(brief, "A changed file it does not name is one of them when it is documentation or other prose") {
		t.Errorf("a cut list's brief:\n%s", brief[len(brief)-1200:])
	}
	if whole := nonCodeBrief(paths[:len(paths)-1]); strings.Contains(whole, "cut to fit") || !strings.Contains(whole, "Every other changed file is code") {
		t.Errorf("a whole list's brief:\n%s", whole[len(whole)-600:])
	}
}

// A saved review is reused only for the same non-code files: moving a file
// into or out of the scope changes the prompt, so the review runs again.
func TestNonCodeFilesAreInTheReuseKey(t *testing.T) {
	r := reviewWithTwoFindings(t)
	before := r.prompts(t)
	if v := r.run(); !v.Reused || r.prompts(t) != before {
		t.Fatalf("the same change was reviewed again: %+v", v)
	}
	r.capture.NonCode = []string{"docs/guide.md"}
	if v := r.run(); v.Reused || r.prompts(t) == before {
		t.Fatalf("a change with new non-code files reused the review: %+v", v)
	}
	again := r.prompts(t)
	if v := r.run(); !v.Reused || r.prompts(t) != again {
		t.Fatalf("the same non-code files were reviewed again: %+v", v)
	}
	r.capture.NonCode = nil
	if v := r.run(); v.Reused {
		t.Fatalf("a change whose non-code files became code reused the review: %+v", v)
	}
}
