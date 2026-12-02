package gitx

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixtureConfig keeps the fixtures byte-for-byte what the test wrote,
// whatever the machine's global config says: Git for Windows defaults to
// core.autocrlf=true and core.symlinks=false.
func fixtureConfig() []string {
	return []string{
		"core.autocrlf=false",
		"core.symlinks=" + strconv.FormatBool(symlinkError() == nil),
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main", ".")
	for _, setting := range fixtureConfig() {
		key, value, _ := strings.Cut(setting, "=")
		git(t, dir, "config", key, value)
	}
	git(t, dir, "config", "user.email", "test@example.com")
	git(t, dir, "config", "user.name", "Test")
	return dir
}

func cloneFixture(t *testing.T, from, to string, flags ...string) {
	t.Helper()
	args := append([]string{"clone", "-q"}, flags...)
	for _, setting := range fixtureConfig() {
		args = append(args, "-c", setting)
	}
	if out, err := exec.Command("git", append(args, from, to)...).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
}

var symlinkProbe struct {
	once sync.Once
	err  error
}

// symlinkError reports why this process cannot create symlinks, or nil if it
// can. Windows needs SeCreateSymbolicLinkPrivilege (admin or Developer Mode).
func symlinkError() error {
	symlinkProbe.once.Do(func() {
		dir, err := os.MkdirTemp("", "slopcop-symlink-probe")
		if err != nil {
			symlinkProbe.err = err
			return
		}
		defer os.RemoveAll(dir)
		symlinkProbe.err = os.Symlink("target", filepath.Join(dir, "link"))
	})
	return symlinkProbe.err
}

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCaptureWorkingTreeAndCommitIdentity(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, ".gitignore", "ignored/\n")
	writeFile(t, root, "edit.txt", "before\n")
	writeFile(t, root, "delete.txt", "gone\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	writeFile(t, root, "edit.txt", "staged\n")
	git(t, root, "add", "edit.txt")
	writeFile(t, root, "edit.txt", "worktree\n")
	if err := os.Remove(filepath.Join(root, "delete.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "new.txt", "new\n")
	writeFile(t, root, "ignored/output", "ignored\n")
	writeFile(t, root, "ignored/policy.rqlp", "policy\n")
	indexBefore := git(t, root, "ls-files", "-s")
	stagedBefore := git(t, root, "diff", "--cached")

	snapshot, err := CaptureWorkingTree(root, []string{"ignored/policy.rqlp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := git(t, root, "ls-files", "-s"); got != indexBefore {
		t.Errorf("index changed: %q vs %q", got, indexBefore)
	}
	if got := git(t, root, "diff", "--cached"); got != stagedBefore {
		t.Errorf("staged diff changed: %q vs %q", got, stagedBefore)
	}
	if snapshot.Tree == snapshot.PatchTree {
		t.Fatal("ignored policy must change PatchTree")
	}
	paths := git(t, root, "ls-tree", "-r", "--name-only", snapshot.Tree)
	for _, want := range []string{".gitignore", "edit.txt", "new.txt"} {
		if !strings.Contains("\n"+paths+"\n", "\n"+want+"\n") {
			t.Errorf("Tree missing %s: %q", want, paths)
		}
	}
	for _, unwanted := range []string{"delete.txt", "ignored/output", "ignored/policy.rqlp"} {
		if strings.Contains("\n"+paths+"\n", "\n"+unwanted+"\n") {
			t.Errorf("Tree unexpectedly contains %s: %q", unwanted, paths)
		}
	}
	if got := git(t, root, "show", snapshot.Tree+":edit.txt"); got != "worktree" {
		t.Errorf("Tree has edit %q", got)
	}
	if got := git(t, root, "show", snapshot.PatchTree+":ignored/policy.rqlp"); got != "policy" {
		t.Errorf("PatchTree has policy %q", got)
	}
	change, err := TreePatch(root, base, snapshot.Tree)
	if err != nil || change.Files != 3 {
		t.Errorf("TreePatch files = %d, err = %v", change.Files, err)
	}
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "captured")
	if got := git(t, root, "rev-parse", "HEAD^{tree}"); got != snapshot.Tree {
		t.Errorf("committed tree = %s, captured = %s", got, snapshot.Tree)
	}
}

func TestTreePatchEmptyForBaseTree(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "file", "content\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	tree := git(t, root, "rev-parse", "HEAD^{tree}")
	change, err := TreePatch(root, base, tree)
	if err != nil || change.Files != 0 || len(change.Patch) != 0 {
		t.Fatalf("TreePatch(base, tree) = %+v, %v", change, err)
	}
}

func TestWorkingTreePatchRoundTripsTheWorkingTree(t *testing.T) {
	root := initRepo(t)
	symlinks := symlinkError() == nil
	if !symlinks {
		t.Logf("skipping the symlink cases: %v", symlinkError())
	}
	writeFile(t, root, ".gitignore", ".slopcop/\nbuild/\n")
	writeFile(t, root, "src/a.txt", "one\n")
	writeFile(t, root, "src/del.txt", "delete me\n")
	writeFile(t, root, "src/moved.bin", "binary\x00one")
	writeFile(t, root, "src/mod.bin", "binary\x00keep")
	if symlinks {
		if err := os.Symlink("target-one", filepath.Join(root, "src", "link")); err != nil {
			t.Fatal(err)
		}
	}
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")

	writeFile(t, root, "src/a.txt", "two\n")
	// Stage one content, then change the file again: the patch has to ship the
	// worktree state, not the index.
	git(t, root, "add", "src/a.txt")
	writeFile(t, root, "src/a.txt", "three\n")
	if err := os.Remove(filepath.Join(root, "src/del.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(
		filepath.Join(root, "src/moved.bin"),
		filepath.Join(root, "src/renamed.bin"),
	); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "src/mod.bin", "binary\x00changed")
	if symlinks {
		if err := os.Remove(filepath.Join(root, "src", "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("target-two", filepath.Join(root, "src", "link")); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "src/new.txt", "untracked\n")
	if err := os.Chmod(filepath.Join(root, "src", "new.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "src/é.txt", "unicode\n")
	writeFile(t, root, "build/out.log", "ignored\n")
	writeFile(t, root, ".slopcop/policies/local.rqlp", "(policy :id \"local\")\n")

	statusBefore := git(t, root, "status", "--porcelain")
	change, err := WorkingTreePatch(root, base, []string{".slopcop/policies/local.rqlp"})
	if err != nil {
		t.Fatalf("WorkingTreePatch: %v", err)
	}
	if change.Files == 0 {
		t.Fatal("expected changed files")
	}
	patch := string(change.Patch)
	required := []string{
		"diff --git a/src/a.txt b/src/a.txt",
		"diff --git a/src/del.txt b/src/del.txt",
		"diff --git a/src/new.txt b/src/new.txt",
		"diff --git a/src/é.txt b/src/é.txt",
		"rename from src/moved.bin",
		"rename to src/renamed.bin",
		"diff --git a/src/mod.bin b/src/mod.bin",
		"diff --git a/.slopcop/policies/local.rqlp b/.slopcop/policies/local.rqlp",
	}
	if symlinks {
		required = append(required, "diff --git a/src/link b/src/link")
	}
	for _, required := range required {
		if !strings.Contains(patch, required) {
			t.Errorf("patch is missing %q", required)
		}
	}
	if strings.Contains(patch, "out.log") {
		t.Error("patch must not carry files an ignore rule excludes")
	}
	if after := git(t, root, "status", "--porcelain"); after != statusBefore {
		t.Errorf("working tree changed while building the patch:\n%s\nvs\n%s", statusBefore, after)
	}

	clone := filepath.Join(t.TempDir(), "clone")
	cloneFixture(t, root, clone, "--no-hardlinks")
	git(t, clone, "checkout", "-q", base)
	apply := exec.Command("git", "-C", clone, "apply", "--binary", "-")
	apply.Stdin = bytes.NewReader(change.Patch)
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply patch: %v\n%s", err, out)
	}
	if got := readFile(t, clone, "src/a.txt"); got != "three\n" {
		t.Errorf("src/a.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(clone, "src/del.txt")); !os.IsNotExist(err) {
		t.Error("src/del.txt should be deleted")
	}
	if got := readFile(t, clone, "src/renamed.bin"); got != "binary\x00one" {
		t.Errorf("src/renamed.bin = %q", got)
	}
	if got := readFile(t, clone, "src/mod.bin"); got != "binary\x00changed" {
		t.Errorf("src/mod.bin = %q", got)
	}
	if got := readFile(t, clone, "src/new.txt"); got != "untracked\n" {
		t.Errorf("src/new.txt = %q", got)
	}
	if got := readFile(t, clone, "src/é.txt"); got != "unicode\n" {
		t.Errorf("src/é.txt = %q", got)
	}
	if got := readFile(t, clone, ".slopcop/policies/local.rqlp"); got != "(policy :id \"local\")\n" {
		t.Errorf("policy file = %q", got)
	}
	if _, err := os.Stat(filepath.Join(clone, "build/out.log")); !os.IsNotExist(err) {
		t.Error("ignored build output must not be applied")
	}
	compareWorkTreeToClone(t, root, clone, base, []string{".slopcop/policies/local.rqlp"})
}

// compareWorkTreeToClone checks the applied clone against the source worktree
// for every tracked and untracked non-ignored file, plus deletions and the
// selected policy file. This is the "send the source as it is" contract.
func compareWorkTreeToClone(t *testing.T, root, clone, base string, extra []string) {
	t.Helper()
	paths := append(
		gitNUL(t, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard"),
		extra...,
	)
	present := make(map[string]bool, len(paths))
	for _, name := range paths {
		if name == "" || present[name] {
			continue
		}
		source := filepath.Join(root, filepath.FromSlash(name))
		applied := filepath.Join(clone, filepath.FromSlash(name))
		sourceInfo, err := os.Lstat(source)
		if os.IsNotExist(err) {
			// Deleted from the worktree; checked against the base tree below.
			continue
		}
		if err != nil {
			t.Errorf("source %s: %v", name, err)
			continue
		}
		present[name] = true
		appliedInfo, err := os.Lstat(applied)
		if err != nil {
			t.Errorf("applied clone is missing %s: %v", name, err)
			continue
		}
		if sourceInfo.Mode()&os.ModeSymlink != 0 || appliedInfo.Mode()&os.ModeSymlink != 0 {
			want, err := os.Readlink(source)
			if err != nil {
				t.Errorf("readlink %s: %v", name, err)
				continue
			}
			got, err := os.Readlink(applied)
			if err != nil || got != want {
				t.Errorf("symlink %s = %q (%v), want %q", name, got, err, want)
			}
			continue
		}
		want, err := os.ReadFile(source)
		if err != nil {
			t.Errorf("read %s: %v", name, err)
			continue
		}
		got, err := os.ReadFile(applied)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("file %s differs from the working tree (%v)", name, err)
		}
		if (sourceInfo.Mode()&0o111 != 0) != (appliedInfo.Mode()&0o111 != 0) {
			t.Errorf("file %s executable bit was not carried", name)
		}
	}
	for _, name := range gitNUL(t, root, "ls-tree", "-r", "-z", "--name-only", base) {
		if name == "" || present[name] {
			continue
		}
		if _, err := os.Lstat(filepath.Join(clone, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("deleted file %s is still present in the applied clone", name)
		}
	}
}

func gitNUL(t *testing.T, dir string, args ...string) []string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	var values []string
	for _, value := range bytes.Split(out, []byte{0}) {
		if len(value) > 0 {
			values = append(values, string(value))
		}
	}
	return values
}

// Git for Windows defaults to core.filemode=false and core.symlinks=false, so
// the filesystem cannot say a file is executable or a link: the committed
// mode has to survive unless the user changed it.
func TestWorkingTreePatchKeepsModesTheFilesystemCannotExpress(t *testing.T) {
	root := initRepo(t)
	git(t, root, "config", "core.filemode", "false")
	git(t, root, "config", "core.symlinks", "false")
	writeFile(t, root, "run.sh", "#!/bin/sh\n")
	writeFile(t, root, "link", "target")
	git(t, root, "add", "-A")
	git(t, root, "update-index", "--chmod=+x", "run.sh")
	link := git(t, root, "hash-object", "-w", "link")
	git(t, root, "update-index", "--cacheinfo", "120000,"+link+",link")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")

	change, err := WorkingTreePatch(root, base, nil)
	if err != nil {
		t.Fatalf("WorkingTreePatch: %v", err)
	}
	if change.Files != 0 {
		t.Fatalf("unchanged tree produced a patch:\n%s", change.Patch)
	}

	writeFile(t, root, "run.sh", "#!/bin/sh\necho changed\n")
	change, err = WorkingTreePatch(root, base, nil)
	if err != nil {
		t.Fatalf("WorkingTreePatch: %v", err)
	}
	patch := string(change.Patch)
	if change.Files != 1 || !strings.Contains(patch, "index ") || strings.Contains(patch, "mode") {
		t.Fatalf("an edit to an executable must carry content only:\n%s", patch)
	}
}

// A sparse checkout leaves the files outside its cone off the disk. The patch
// carries the change as `git status` sees it, never those files as deletions,
// with either index format; committed work outside the cone still travels.
func TestWorkingTreePatchLeavesOutWhatASparseCheckoutSkips(t *testing.T) {
	for _, sparseIndex := range []bool{false, true} {
		name := "full index"
		if sparseIndex {
			name = "sparse index"
		}
		t.Run(name, func(t *testing.T) {
			root := initRepo(t)
			writeFile(t, root, "in/a.txt", "one\n")
			writeFile(t, root, "out/b.txt", "two\n")
			writeFile(t, root, "out/c.txt", "three\n")
			git(t, root, "add", "-A")
			git(t, root, "commit", "-qm", "base")
			base := git(t, root, "rev-parse", "HEAD")
			writeFile(t, root, "out/b.txt", "two, committed\n")
			git(t, root, "commit", "-qam", "outside the cone")
			args := []string{"sparse-checkout", "set"}
			if sparseIndex {
				args = append(args, "--sparse-index")
			}
			git(t, root, append(args, "in")...)
			if _, err := os.Stat(filepath.Join(root, "out", "c.txt")); !os.IsNotExist(err) {
				t.Fatalf("the sparse checkout left out/c.txt on disk: %v", err)
			}
			writeFile(t, root, "in/a.txt", "one, edited\n")

			change, err := WorkingTreePatch(root, base, nil)
			if err != nil {
				t.Fatalf("WorkingTreePatch: %v", err)
			}
			patch := string(change.Patch)
			if change.Files != 2 ||
				!strings.Contains(patch, "diff --git a/in/a.txt b/in/a.txt\n") ||
				!strings.Contains(patch, "diff --git a/out/b.txt b/out/b.txt\n") {
				t.Fatalf("want in/a.txt and out/b.txt only, got %d file(s):\n%s", change.Files, patch)
			}
			if strings.Contains(patch, "deleted file") {
				t.Fatalf("the patch deletes a file the sparse checkout skips:\n%s", patch)
			}
		})
	}
}

// A file someone marked skip-worktree by hand, to keep their edits to it out
// of commits, stays out of the patch as it stays out of `git status`. A
// selected policy file carries its edit whatever its bit: the service
// evaluates it, and git refuses to add a marked path.
func TestWorkingTreePatchKeepsSkipWorktreeExceptForPolicyFiles(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "config.local", "a=1\n")
	writeFile(t, root, ".slopcop/policies/x.rqlp", "(policy :id \"x\")\n")
	writeFile(t, root, "src/app.txt", "one\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	git(t, root, "update-index", "--skip-worktree", "config.local", ".slopcop/policies/x.rqlp")
	writeFile(t, root, "config.local", "a=2, kept local\n")
	writeFile(t, root, ".slopcop/policies/x.rqlp", "(policy :id \"x\" :name \"edited\")\n")
	writeFile(t, root, "src/app.txt", "one, edited\n")

	change, err := WorkingTreePatch(root, base, []string{".slopcop/policies/x.rqlp"})
	if err != nil {
		t.Fatalf("WorkingTreePatch: %v", err)
	}
	patch := string(change.Patch)
	if change.Files != 2 ||
		!strings.Contains(patch, "diff --git a/src/app.txt b/src/app.txt\n") ||
		!strings.Contains(patch, "diff --git a/.slopcop/policies/x.rqlp b/.slopcop/policies/x.rqlp\n") {
		t.Fatalf("want src/app.txt and the policy file, got %d file(s):\n%s", change.Files, patch)
	}
}

func TestWorkingTreePatchEmptyForCleanTree(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "src/a.txt", "one\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")

	change, err := WorkingTreePatch(root, base, nil)
	if err != nil {
		t.Fatalf("WorkingTreePatch: %v", err)
	}
	if change.Files != 0 || len(change.Patch) != 0 {
		t.Fatalf("clean tree produced %d files and %d bytes", change.Files, len(change.Patch))
	}
}

func TestUpstreamBaseAndPatchIncludeUnpushedWork(t *testing.T) {
	origin := filepath.Join(t.TempDir(), "origin.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", origin).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	work := filepath.Join(t.TempDir(), "work")
	cloneFixture(t, origin, work)
	git(t, work, "config", "user.email", "test@example.com")
	git(t, work, "config", "user.name", "Test")
	writeFile(t, work, "src/base.txt", "base\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-qm", "base")
	git(t, work, "push", "-q", "-u", "origin", "main")
	pushed := git(t, work, "rev-parse", "HEAD")

	writeFile(t, work, "src/committed.txt", "unpushed commit\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-qm", "unpushed")
	writeFile(t, work, "src/dirty.txt", "uncommitted\n")

	base, ok, err := UpstreamBase(work)
	if err != nil {
		t.Fatalf("UpstreamBase: %v", err)
	}
	if !ok {
		t.Fatal("expected an upstream base")
	}
	if base != pushed {
		t.Fatalf("base = %s, want %s", base, pushed)
	}
	change, err := WorkingTreePatch(work, base, nil)
	if err != nil {
		t.Fatalf("WorkingTreePatch: %v", err)
	}
	patch := string(change.Patch)
	for _, required := range []string{"src/committed.txt", "src/dirty.txt"} {
		if !strings.Contains(patch, required) {
			t.Errorf("patch is missing %q", required)
		}
	}
}

func TestCanonicalRepoURL(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"git@github.com:BrokkAi/slopcop.git", "https://github.com/BrokkAi/slopcop"},
		{"ssh://git@github.com/BrokkAi/slopcop.git", "https://github.com/BrokkAi/slopcop"},
		{"https://gitlab.com/group/sub/repo.git/", "https://gitlab.com/group/sub/repo"},
		{"https://user:secret@bitbucket.org/team/repo.git", "https://bitbucket.org/team/repo"},
		{"git@GitHub.com:Owner/Repo.git", "https://github.com/Owner/Repo"},
	}
	for _, tc := range cases {
		got, err := CanonicalRepoURL(tc.raw)
		if err != nil {
			t.Errorf("CanonicalRepoURL(%q): %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("CanonicalRepoURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	for _, raw := range []string{"", "not a url", "/tmp/repo"} {
		if got, err := CanonicalRepoURL(raw); err == nil {
			t.Errorf("CanonicalRepoURL(%q) = %q, want an error", raw, got)
		}
	}
}

func TestRemoteDefaultBranchFollowsARename(t *testing.T) {
	origin := filepath.Join(t.TempDir(), "origin.git")
	git(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", origin)
	work := t.TempDir()
	git(t, work, "clone", "-q", origin, ".")
	git(t, work, "config", "user.email", "test@example.com")
	git(t, work, "config", "user.name", "Test")
	writeFile(t, work, "a.txt", "a\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-qm", "a")
	git(t, work, "push", "-q", "origin", "main")
	git(t, work, "remote", "set-head", "origin", "--auto")

	if branch, ok := RemoteDefaultBranch(context.Background(), work); !ok || branch != "main" {
		t.Fatalf("RemoteDefaultBranch = %q, %v; want main", branch, ok)
	}
	if head := OriginHead(work); head != "origin/main" {
		t.Fatalf("OriginHead = %q, want origin/main", head)
	}

	git(t, origin, "branch", "-m", "main", "master")
	if branch, ok := RemoteDefaultBranch(context.Background(), work); !ok || branch != "master" {
		t.Fatalf("after the rename, RemoteDefaultBranch = %q, %v; want master", branch, ok)
	}
	if head := OriginHead(work); head != "origin/main" {
		t.Fatalf("a rename on origin moved the local origin/HEAD to %q", head)
	}

	if _, ok := RemoteDefaultBranch(context.Background(), t.TempDir()); ok {
		t.Fatal("a directory with no origin named a default branch")
	}
}

func TestTreePatchDeletionsCarryNoContent(t *testing.T) {
	root := initRepo(t)
	text := strings.Repeat("old text line\n", 2000)
	writeFile(t, root, "text.txt", text)
	writeFile(t, root, "data.bin", "\x00"+strings.Repeat("binary", 2000))
	writeFile(t, root, "empty.txt", "")
	writeFile(t, root, "tool.sh", "#!/bin/sh\necho old tool\n")
	writeFile(t, root, "kept.txt", "before\n")
	git(t, root, "add", "-A")
	git(t, root, "update-index", "--chmod=+x", "tool.sh")
	git(t, root, "commit", "-qm", "base")
	base := git(t, root, "rev-parse", "HEAD")
	for _, name := range []string{"text.txt", "data.bin", "empty.txt", "tool.sh"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "kept.txt", "after\n")
	snapshot, err := CaptureWorkingTree(root, nil, nil)
	if err != nil {
		t.Fatalf("CaptureWorkingTree: %v", err)
	}
	change, err := TreePatch(root, base, snapshot.Tree)
	if err != nil {
		t.Fatalf("TreePatch: %v", err)
	}
	if change.Files != 5 {
		t.Errorf("Files = %d; want 5", change.Files)
	}
	patch := string(change.Patch)
	if strings.Contains(patch, "old text line") || strings.Contains(patch, "old tool") || len(patch) > 2000 {
		t.Errorf("deletions carry their old content (%d bytes):\n%s", len(patch), patch)
	}
	if !strings.Contains(patch, "-before\n+after\n") {
		t.Errorf("an edit lost its hunk:\n%s", patch)
	}

	clone := filepath.Join(t.TempDir(), "clone")
	cloneFixture(t, root, clone)
	git(t, clone, "checkout", "-q", base)
	apply := func() ([]byte, error) {
		command := exec.Command("git", "-C", clone, "apply", "--binary", "-")
		command.Stdin = bytes.NewReader(change.Patch)
		return command.CombinedOutput()
	}
	// A deletion still applies only to the content it names.
	writeFile(t, clone, "text.txt", text+"edited\n")
	if output, err := apply(); err == nil {
		t.Fatalf("patch deleted a file whose content differs from the base:\n%s", output)
	}
	writeFile(t, clone, "text.txt", text)
	if output, err := apply(); err != nil {
		t.Fatalf("apply: %v\n%s", err, output)
	}
	for _, name := range []string{"text.txt", "data.bin", "empty.txt", "tool.sh"} {
		if _, err := os.Lstat(filepath.Join(clone, name)); !os.IsNotExist(err) {
			t.Errorf("%s survived the patch (stat err %v)", name, err)
		}
	}
	if got := readFile(t, clone, "kept.txt"); got != "after\n" {
		t.Errorf("kept.txt = %q", got)
	}
}

func TestCompactDeletionsKeepsOtherSections(t *testing.T) {
	zero := strings.Repeat("0", 40)
	old := strings.Repeat("a", 40)
	gitlink := "diff --git a/sub b/sub\ndeleted file mode 160000\nindex " + old + ".." + zero + "\n--- a/sub\n+++ /dev/null\n@@ -1 +0,0 @@\n-Subproject commit " + old + "\n"
	edit := "diff --git a/x b/x\nindex " + old + ".." + strings.Repeat("b", 40) + " 100644\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-deleted file mode 100644\n+diff --git a/y b/y\n"
	for _, patch := range []string{gitlink, edit, gitlink + edit} {
		if got := string(compactDeletions([]byte(patch))); got != patch {
			t.Errorf("compactDeletions rewrote\n%s\ninto\n%s", patch, got)
		}
	}
}

// A snapshot names the branch it was taken on, so a check that outlives a
// branch switch still knows which branch's change it captured.
func TestSnapshotNamesTheCheckedOutBranch(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "a.txt", "one\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "base")
	snapshot, err := CaptureWorkingTree(root, nil, nil)
	if err != nil || snapshot.Branch != "main" {
		t.Fatalf("snapshot on main = %+v, %v", snapshot, err)
	}
	git(t, root, "checkout", "-q", "-b", "feature/x")
	if snapshot, err = CaptureWorkingTree(root, nil, nil); err != nil || snapshot.Branch != "feature/x" {
		t.Fatalf("snapshot on feature/x = %+v, %v", snapshot, err)
	}
	git(t, root, "checkout", "-q", "--detach")
	if snapshot, err = CaptureWorkingTree(root, nil, nil); err != nil || snapshot.Branch != "" || CurrentBranch(root) != "" {
		t.Fatalf("snapshot of a detached HEAD = %+v, %v", snapshot, err)
	}
}
