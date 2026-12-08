package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// A check approves the tree committing the whole working tree would make,
// untracked files included, so a commit that leaves one out is blocked
// however often the check runs (#384). A passing check names the untracked
// files the approval holds, and the push block names the ones the commit
// left out.
func TestUntrackedFilesInApprovedTree(t *testing.T) {
	for _, tc := range []struct {
		name      string
		untracked bool
	}{
		{"untracked file", true},
		{"tracked edits only", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			installUserGate(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, "README.md", "changed\n")
			if tc.untracked {
				writeFile(t, repo, "local.json", "{}\n")
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"clean","baseCommit":"0123456789abcdef0123456789abcdef01234567","applied":true,"summary":{"files":1,"newFindings":0},"findings":[]}`))
			}))
			defer server.Close()
			code, out, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--mode", "static", "--format", "json")
			if code != 0 || !strings.Contains(stderr, "may be pushed: it passed the check.") {
				t.Fatalf("check: %d %s %s", code, out, stderr)
			}
			want := "the approved tree holds 1 untracked file(s): local.json. The push gate accepts only a commit that includes them; to leave them out, remove them or add them to .git/info/exclude, then check again."
			if strings.Contains(stderr, want) != tc.untracked {
				t.Fatalf("untracked notice: want %v for %q in %s", tc.untracked, want, stderr)
			}

			// Commit the tracked edit alone, leaving local.json untracked.
			gitAt(t, repo, "add", "README.md")
			gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "change")
			err := gateTree(repo)
			if !tc.untracked {
				if err != nil {
					t.Fatalf("committed checked state blocked: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("push of a commit without local.json passed")
			}
			for _, part := range []string{
				"has no passing slopcop check",
				"also holds local.json: untracked, so in the checked tree but not in this commit",
				"Remove it from the checkout or add it to .git/info/exclude",
			} {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("block message lacks %q: %v", part, err)
				}
			}
			// A static-only check keeps no review record; the note of the
			// latest check still finds its tree once local.json is edited.
			writeFile(t, repo, "local.json", "{\"edited\":true}\n")
			if err := gateTree(repo); err == nil || !strings.Contains(err.Error(), "also holds local.json: untracked") || !strings.Contains(err.Error(), "The working tree has changed since that check") {
				t.Fatalf("block message after an edit: %v", err)
			}
		})
	}
}

// The push block names untracked files only when they are all that keep
// HEAD's tree from the working tree's approval: not when the working tree
// is unapproved or also differs in a tracked file.
func TestUntrackedLeftOutNeedsApprovedWorkingTree(t *testing.T) {
	repo, _ := overrideGateRepo(t)
	writeFile(t, repo, "tracked.txt", "one\n")
	gitAt(t, repo, "add", "tracked.txt")
	gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "base")
	head := gitAt(t, repo, "rev-parse", "HEAD^{tree}")
	writeFile(t, repo, "notes.md", "scratch\n")
	writeFile(t, repo, "sub/local.json", "{}\n")

	if left, _ := untrackedLeftOut(repo, head); left != nil {
		t.Fatalf("unapproved working tree named %v", left)
	}
	working, err := gitx.CaptureWorkingTree(repo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	approveTree(t, repo, working.Tree)
	if left, current := untrackedLeftOut(repo, head); strings.Join(left, ",") != "notes.md,sub/local.json" || !current {
		t.Fatalf("left out = %v", left)
	}
	if err := gateTree(repo); err == nil || !strings.Contains(err.Error(), "also holds notes.md, sub/local.json: untracked") || !strings.Contains(err.Error(), "Remove them") || !strings.Contains(err.Error(), "or commit them too") {
		t.Fatalf("block message: %v", err)
	}

	// A tracked edit on top makes the working tree's approval differ by
	// more than untracked files. The earlier approval still names them, but
	// the message does not offer committing them as they are.
	writeFile(t, repo, "tracked.txt", "two\n")
	edited, err := gitx.CaptureWorkingTree(repo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	approveTree(t, repo, edited.Tree)
	if left, current := untrackedLeftOut(repo, head); strings.Join(left, ",") != "notes.md,sub/local.json" || current {
		t.Fatalf("after a tracked edit: left out = %v, current = %v", left, current)
	}
	if err := gateTree(repo); err == nil || strings.Contains(err.Error(), "or commit them too") || !strings.Contains(err.Error(), "commit exactly what it approves") {
		t.Fatalf("block message after a tracked edit: %v", err)
	}

	// With only the tracked edit approved, nothing untracked is to blame.
	other, _ := overrideGateRepo(t)
	writeFile(t, other, "tracked.txt", "one\n")
	gitAt(t, other, "add", "tracked.txt")
	gitAt(t, other, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "base")
	otherHead := gitAt(t, other, "rev-parse", "HEAD^{tree}")
	writeFile(t, other, "tracked.txt", "two\n")
	writeFile(t, other, "notes.md", "scratch\n")
	both, err := gitx.CaptureWorkingTree(other, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	approveTree(t, other, both.Tree)
	if left, _ := untrackedLeftOut(other, otherHead); left != nil {
		t.Fatalf("tracked edit named %v", left)
	}
}

// The latest reviewed tree counts too: an untracked file edited after the
// check leaves the working tree unapproved, yet the file is still all that
// keeps the commit from the approval.
func TestUntrackedLeftOutReadsTheLatestReview(t *testing.T) {
	repo, _ := overrideGateRepo(t)
	writeFile(t, repo, "tracked.txt", "one\n")
	writeFile(t, repo, "local.json", "{}\n")
	approved, err := gitx.CaptureWorkingTree(repo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	approveTree(t, repo, approved.Tree)
	writeLastReview(t, repo, approved.Tree, "both")
	gitAt(t, repo, "add", "tracked.txt")
	gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "change")
	writeFile(t, repo, "local.json", "{\"edited\":true}\n")
	head := gitAt(t, repo, "rev-parse", "HEAD^{tree}")
	if left, current := untrackedLeftOut(repo, head); strings.Join(left, ",") != "local.json" || current {
		t.Fatalf("left out = %v, current = %v", left, current)
	}
	// local.json changed since the check, so committing it now is no way out.
	if err := gateTree(repo); err == nil || strings.Contains(err.Error(), "or commit it too") || !strings.Contains(err.Error(), "The working tree has changed since that check") {
		t.Fatalf("block message: %v", err)
	}
}

// In a linked worktree .git is a file, so the messages name the exclude
// file git reads.
func TestExcludeFileInALinkedWorktree(t *testing.T) {
	repo, _ := overrideGateRepo(t)
	if got := excludeFile(repo); got != ".git/info/exclude" {
		t.Fatalf("main checkout: %q", got)
	}
	linked := t.TempDir() + "/linked"
	gitAt(t, repo, "worktree", "add", "-q", "--detach", linked)
	got := excludeFile(linked)
	if !strings.HasSuffix(got, "/.git/info/exclude") || strings.HasPrefix(got, ".git") {
		t.Fatalf("linked worktree: %q", got)
	}
}
