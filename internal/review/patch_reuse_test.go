package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/review/chatagent"
)

// mergeRepo is a branch with a clean review of its change to a.txt and
// b.txt and its new c.txt, and what it takes to merge a moved base into it.
type mergeRepo struct {
	t     *testing.T
	root  string
	base  string
	store *Store
	opts  Options
	trace string
}

func (m *mergeRepo) git(args ...string) string {
	m.t.Helper()
	v, err := gitx.Run(m.root, args...)
	if err != nil {
		m.t.Fatal(err)
	}
	return v
}

func (m *mergeRepo) write(name, content string) {
	m.t.Helper()
	if err := os.WriteFile(filepath.Join(m.root, name), []byte(content), 0600); err != nil {
		m.t.Fatal(err)
	}
	m.git("add", name)
}

func (m *mergeRepo) commit(message string) {
	m.t.Helper()
	m.git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", message)
}

// check reviews the checked-out branch against the base branch's tip.
func (m *mergeRepo) check() Verdict { return m.checkWith(func(*Capture) {}) }

// checkWith is check with edit applied to the capture first.
func (m *mergeRepo) checkWith(edit func(*Capture)) Verdict {
	m.t.Helper()
	capture, err := NewCapture(m.root, m.git("rev-parse", "main"), m.git("rev-parse", "HEAD^{tree}"))
	if err != nil {
		m.t.Fatal(err)
	}
	edit(&capture)
	return Run(context.Background(), m.store, capture, m.opts)
}

// moveBase commits change to the base branch and merges it into the branch.
func (m *mergeRepo) moveBase(change func()) {
	m.t.Helper()
	m.git("checkout", "-q", "main")
	change()
	m.commit("base moves")
	m.git("checkout", "-q", "work")
	m.git("-c", "user.name=Test", "-c", "user.email=test@example.com", "merge", "-q", "--no-edit", "main")
}

func (m *mergeRepo) prompts() int {
	m.t.Helper()
	data, err := os.ReadFile(m.trace)
	if err != nil {
		m.t.Fatal(err)
	}
	return strings.Count(string(data), "prompt\n")
}

func cleanBranch(t *testing.T) *mergeRepo {
	t.Helper()
	m := &mergeRepo{t: t, root: t.TempDir()}
	m.git("init", "-q", "-b", "main")
	// The tests edit files by their "\n" line ends, which a Windows
	// checkout would turn into "\r\n".
	m.git("config", "core.autocrlf", "false")
	lines := func(prefix string) string {
		var b strings.Builder
		for i := range 30 {
			b.WriteString(prefix + " line " + string(rune('a'+i%26)) + "\n")
		}
		return b.String()
	}
	m.write("a.txt", lines("a"))
	m.write("b.txt", lines("b"))
	m.commit("base")
	m.git("checkout", "-q", "-b", "work")
	m.write("a.txt", strings.Replace(lines("a"), "a line c\n", "a line c changed\n", 1))
	m.write("b.txt", strings.Replace(lines("b"), "b line t\n", "b line t changed\n", 1))
	m.write("c.txt", "new file\n")
	m.commit("change")
	store, err := OpenStore(m.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	m.store = store
	t.Setenv("SLOPCOP_FAKE_ACP", "1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	m.trace = filepath.Join(t.TempDir(), "trace")
	m.opts = Options{Root: m.root, Intent: "change the files", Settings: Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("capture-prompt", "gpt-6-terra", m.trace)}}}
	if v := m.check(); v.Status != StatusClean || v.Reused || v.PatchReuse != nil {
		t.Fatalf("first review: %+v", v)
	}
	return m
}

// TestMergeIsReviewedSinceTheCleanReview checks that after a merge of a base
// that touched none of the change's files, the reviewers read only what the
// merge brought in, with the change's files named, and that the report says
// so.
func TestMergeIsReviewedSinceTheCleanReview(t *testing.T) {
	m := cleanBranch(t)
	first := m.git("rev-parse", "HEAD^{tree}")
	m.moveBase(func() { m.write("other.txt", "from the base\n") })
	m.opts.Intent = "merge main"
	v := m.check()
	if v.Reused || v.Status != StatusClean || v.PatchReuse == nil || m.prompts() != 2 {
		t.Fatalf("after the merge: %+v", v)
	}
	if v.PatchReuse.From != first || !slices.Equal(v.PatchReuse.Reused, []string{"a.txt", "b.txt", "c.txt"}) || !slices.Equal(v.PatchReuse.Reviewed, []string{"other.txt"}) {
		t.Fatalf("patch reuse: %+v", v.PatchReuse)
	}
	prompt := readTrace(t, m.trace+".prompt")
	diffstat := section(t, prompt, "<changed_files", "</changed_files>")
	if !strings.Contains(diffstat, "other.txt") || strings.Contains(diffstat, "a.txt") {
		t.Fatalf("diffstat sent: %s", diffstat)
	}
	change := section(t, prompt, "<change_files", "</change_files>")
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if !strings.Contains(change, name) {
			t.Fatalf("change files sent: %s", change)
		}
	}
	if !strings.Contains(prompt, "Base tree: "+first) {
		t.Fatal("the reviewers' base is not the clean review's snapshot")
	}
	// The verdict still names the whole change, against the new base.
	if v.Capture.Tree != m.git("rev-parse", "HEAD^{tree}") || !ChangedPaths(v.Capture.Numstat)["b.txt"] || ChangedPaths(v.Capture.Numstat)["other.txt"] {
		t.Fatalf("capture: %+v", v.Capture)
	}
}

func section(t *testing.T, text, open, end string) string {
	t.Helper()
	i, j := strings.Index(text, open), strings.Index(text, end)
	if i < 0 || j < i {
		t.Fatalf("no %s section in:\n%s", open, text)
	}
	return text[i:j]
}

// TestMergeIntoAChangedFileIsReviewedSince checks that a base change in a
// file of the change is what the reviewers read, and that the next merge
// reads only what came after the review of the first.
func TestMergeIntoAChangedFileIsReviewedSince(t *testing.T) {
	m := cleanBranch(t)
	m.moveBase(func() {
		data, err := os.ReadFile(filepath.Join(m.root, "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		m.write("a.txt", strings.Replace(string(data), "a line e\n", "a line e from the base\n", 1))
	})
	v := m.check()
	if v.PatchReuse == nil || !slices.Equal(v.PatchReuse.Reviewed, []string{"a.txt"}) || !slices.Equal(v.PatchReuse.Reused, []string{"b.txt", "c.txt"}) {
		t.Fatalf("after the merge: %+v", v)
	}
	m.moveBase(func() { m.write("other.txt", "again\n") })
	if v = m.check(); v.PatchReuse == nil || !slices.Equal(v.PatchReuse.Reviewed, []string{"other.txt"}) || m.prompts() != 3 {
		t.Fatalf("second merge: %+v, %d prompts", v, m.prompts())
	}
}

// TestMergeThatChangesNothingIsReviewedWhole checks that a merge whose base
// already has the change, which leaves nothing changed since the clean
// review, is still reviewed: as a whole change, there being no delta.
func TestMergeThatChangesNothingIsReviewedWhole(t *testing.T) {
	m := cleanBranch(t)
	m.moveBase(func() { m.write("c.txt", "new file\n") })
	v := m.check()
	if v.Reused || v.Status != StatusClean || v.PatchReuse != nil || m.prompts() != 2 {
		t.Fatalf("after the merge: %+v", v)
	}
}

// TestALargeMergeIsReviewedWhole checks that when the merge brings in as
// much as the change itself, the change is reviewed whole, as before.
func TestALargeMergeIsReviewedWhole(t *testing.T) {
	m := cleanBranch(t)
	m.moveBase(func() { m.write("other.txt", strings.Repeat("from the base\n", 20)) })
	if v := m.check(); v.Reused || v.PatchReuse != nil || m.prompts() != 2 {
		t.Fatalf("large merge: %+v", v)
	}
}

// TestOwnEditAfterACleanReviewReviewsEverything checks that an edit of the
// branch's own, on the same base, is reviewed whole as before.
func TestOwnEditAfterACleanReviewReviewsEverything(t *testing.T) {
	m := cleanBranch(t)
	m.write("c.txt", "new file, edited\n")
	m.commit("edit")
	v := m.check()
	if v.Reused || v.PatchReuse != nil || m.prompts() != 2 {
		t.Fatalf("own edit: %+v", v)
	}
}

// TestReviewSinceNeedsTheSameReviewers checks that a clean review by other
// reviewers does not narrow the next one.
func TestReviewSinceNeedsTheSameReviewers(t *testing.T) {
	m := cleanBranch(t)
	m.opts.Settings.Adapters = map[string][]string{"codex": fakeAdapter("capture-prompt", "gpt-6.1-terra", m.trace)}
	m.moveBase(func() { m.write("other.txt", "from the base\n") })
	if v := m.check(); v.Reused || v.PatchReuse != nil {
		t.Fatalf("other reviewers: %+v", v)
	}
}

// TestADroppedFileIsReviewedSince checks that a file of the change that is
// gone since the clean review is among what the reviewers read.
func TestADroppedFileIsReviewedSince(t *testing.T) {
	m := cleanBranch(t)
	m.git("rm", "-q", "c.txt")
	m.commit("drop c.txt")
	m.moveBase(func() { m.write("other.txt", "from the base\n") })
	if v := m.check(); v.PatchReuse == nil || !slices.Equal(v.PatchReuse.Reviewed, []string{"c.txt", "other.txt"}) {
		t.Fatalf("after dropping a reviewed file: %+v", v)
	}
}

// TestALargeReusedFileReviewsEverything checks that the change is reviewed
// whole when a reviewer could not open one of its files that the merge left
// alone.
func TestALargeReusedFileReviewsEverything(t *testing.T) {
	m := cleanBranch(t)
	m.write("big.txt", strings.Repeat("big line\n", chatagent.MaxFile/9+1))
	m.commit("big")
	if v := m.check(); v.Status != StatusClean {
		t.Fatalf("review of the big file: %+v", v)
	}
	m.moveBase(func() { m.write("other.txt", "from the base\n") })
	if v := m.check(); v.Reused || v.PatchReuse != nil || m.prompts() != 3 {
		t.Fatalf("narrowed around a big file: %+v", v)
	}
}

// TestAMergeThatKeepsTheBranchSideIsReviewed checks that a merge resolved
// to the branch's side of a base change, which leaves the snapshot as the
// clean review read it but reverses the base's change, is reviewed: the
// reviewers get that file's whole diff from the new base.
func TestAMergeThatKeepsTheBranchSideIsReviewed(t *testing.T) {
	m := cleanBranch(t)
	before := m.git("rev-parse", "HEAD^{tree}")
	m.git("checkout", "-q", "main")
	data, err := os.ReadFile(filepath.Join(m.root, "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m.write("b.txt", strings.Replace(string(data), "b line t\n", "b line t fixed in the base\n", 1))
	m.commit("base fix")
	m.git("checkout", "-q", "work")
	m.git("-c", "user.name=Test", "-c", "user.email=test@example.com", "merge", "-q", "-s", "ours", "--no-edit", "main")
	if after := m.git("rev-parse", "HEAD^{tree}"); after != before {
		t.Fatalf("the merge changed the snapshot: %s, %s", before, after)
	}
	v := m.check()
	if v.Reused || v.PatchReuse == nil || !slices.Equal(v.PatchReuse.Reviewed, []string{"b.txt"}) || m.prompts() != 2 {
		t.Fatalf("after keeping the branch side: %+v", v)
	}
	prompt := readTrace(t, m.trace+".prompt")
	if diffstat := section(t, prompt, "<changed_files", "</changed_files>"); !strings.Contains(diffstat, "b.txt") {
		t.Fatalf("diffstat sent: %s", diffstat)
	}
}

// TestABinaryInTheMergeReviewsEverything checks that a delta with a binary
// file, which some reviewers cannot read, is reviewed as a whole change.
func TestABinaryInTheMergeReviewsEverything(t *testing.T) {
	m := cleanBranch(t)
	m.moveBase(func() { m.write("image.bin", "\x00\x01\x02binary\x00") })
	if v := m.check(); v.PatchReuse != nil || m.prompts() != 2 {
		t.Fatalf("binary in the merge: %+v", v)
	}
}

// TestAFileThatChangedScopeReviewsEverything checks that a file the clean
// review read as code, and that is non-code now, is not taken as read.
func TestAFileThatChangedScopeReviewsEverything(t *testing.T) {
	m := cleanBranch(t)
	m.moveBase(func() { m.write("other.txt", "from the base\n") })
	v := m.checkWith(func(c *Capture) { c.NonCode = []string{"c.txt"} })
	if v.PatchReuse != nil || m.prompts() != 2 {
		t.Fatalf("after a scope change: %+v", v)
	}
}

// TestABaseChangeToARenamedFileIsReviewed checks that a base change to the
// old path of a file the branch renamed is found, though the merge kept the
// branch's tree.
func TestABaseChangeToARenamedFileIsReviewed(t *testing.T) {
	m := cleanBranch(t)
	m.git("mv", "b.txt", "d.txt")
	m.commit("rename")
	if v := m.check(); v.Status != StatusClean {
		t.Fatalf("review of the rename: %+v", v)
	}
	m.git("checkout", "-q", "main")
	data, err := os.ReadFile(filepath.Join(m.root, "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m.write("b.txt", strings.Replace(string(data), "b line a\n", "b line a fixed in the base\n", 1))
	m.commit("base fix")
	m.git("checkout", "-q", "work")
	m.git("-c", "user.name=Test", "-c", "user.email=test@example.com", "merge", "-q", "-s", "ours", "--no-edit", "main")
	// Here the delta, the base's whole b.txt deleted, outweighs the change,
	// so the change is reviewed whole; either way a reviewer reads it.
	v := m.check()
	if v.Reused || m.prompts() != 3 || v.PatchReuse != nil && !slices.Contains(v.PatchReuse.Reviewed, "b.txt") {
		t.Fatalf("after the base changed the renamed file: %+v", v)
	}
}

// TestUnreadableTextInTheMergeReviewsEverything checks that a delta with a
// file a chat reviewer cannot read as text is reviewed as a whole change.
func TestUnreadableTextInTheMergeReviewsEverything(t *testing.T) {
	m := cleanBranch(t)
	m.moveBase(func() { m.write("latin1.txt", "caf\xe9 au lait\n") })
	if v := m.check(); v.PatchReuse != nil {
		t.Fatalf("unreadable text in the merge: %+v", v)
	}
}

// TestAnEditedFileThatChangedScopeReviewsEverything checks the same for a
// file that was also edited since, so that it is among the files read.
func TestAnEditedFileThatChangedScopeReviewsEverything(t *testing.T) {
	m := cleanBranch(t)
	m.write("c.txt", "new file, edited\n")
	m.commit("edit")
	m.moveBase(func() { m.write("other.txt", "from the base\n") })
	v := m.checkWith(func(c *Capture) { c.NonCode = []string{"c.txt"} })
	if v.PatchReuse != nil || m.prompts() != 2 {
		t.Fatalf("after a scope change: %+v", v)
	}
}

// TestAnExcludedBaseFileStaysOutOfTheDelta checks that a file the review
// leaves out, which only the new base changed, is not handed to the
// reviewers as part of what changed since.
func TestAnExcludedBaseFileStaysOutOfTheDelta(t *testing.T) {
	m := cleanBranch(t)
	m.opts.Scope = func(base, tree string) ([]string, []string, error) {
		changed, err := gitx.ChangedFiles(context.Background(), m.root, base, tree)
		if err != nil {
			return nil, nil, err
		}
		var omitted []string
		for _, p := range changed {
			if strings.HasPrefix(p, "generated/") {
				omitted = append(omitted, p)
			}
		}
		return omitted, nil, nil
	}
	m.moveBase(func() {
		if err := os.MkdirAll(filepath.Join(m.root, "generated"), 0700); err != nil {
			t.Fatal(err)
		}
		m.write("generated/out.txt", "generated\n")
		m.write("other.txt", "from the base\n")
	})
	v := m.check()
	if v.PatchReuse == nil || !slices.Equal(v.PatchReuse.Reviewed, []string{"other.txt"}) {
		t.Fatalf("after merging an excluded file: %+v", v.PatchReuse)
	}
	if diffstat := section(t, readTrace(t, m.trace+".prompt"), "<changed_files", "</changed_files>"); strings.Contains(diffstat, "generated/") {
		t.Fatalf("diffstat sent: %s", diffstat)
	}
}
