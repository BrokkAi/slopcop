package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// A snapshot lists the files its tree holds that the index does not track:
// not a staged new file, an ignored one or one withheld as a credential.
func TestSnapshotListsUntrackedFiles(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write(".gitignore", "ignored.txt\n")
	git("add", ".gitignore")
	git("commit", "-q", "-m", "init")
	write("staged.txt", "s\n")
	git("add", "staged.txt")
	write("notes/scratch.md", "n\n")
	write("ignored.txt", "i\n")
	write(".env", "TOKEN=x\n")
	snapshot, err := CaptureWorkingTree(repo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snapshot.Untracked, []string{"notes/scratch.md"}) {
		t.Fatalf("untracked = %v (withheld %v)", snapshot.Untracked, snapshot.Withheld)
	}
	head, err := Run(repo, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	write(".gitignore", "ignored.txt\nmore\n")
	changed, err := CaptureWorkingTree(repo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	added, err := AddedPaths(repo, head, []string{snapshot.Tree, head, changed.Tree, snapshot.Tree})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || !slices.Equal(added[snapshot.Tree], []string{"notes/scratch.md", "staged.txt"}) {
		t.Fatalf("added = %v", added)
	}
}
