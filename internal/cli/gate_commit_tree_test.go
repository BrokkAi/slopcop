package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// commitTreeRepo is an armed checkout on branch main with a committed file,
// a staged edit to it, an unstaged edit to another tracked file and a new
// untracked file, so each way of committing makes a different tree.
func commitTreeRepo(t *testing.T) string {
	t.Helper()
	repo, _ := overrideGateRepo(t)
	gitAt(t, repo, "checkout", "-q", "-B", "main")
	writeFile(t, repo, "staged.txt", "one\n")
	writeFile(t, repo, "tracked.txt", "one\n")
	gitAt(t, repo, "add", "-A")
	gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "base")
	writeFile(t, repo, "staged.txt", "two\n")
	gitAt(t, repo, "add", "staged.txt")
	writeFile(t, repo, "tracked.txt", "two\n")
	writeFile(t, repo, "new.txt", "new\n")
	// A filter no changed file uses, as git-lfs installs for every
	// repository, changes nothing the gate replays.
	gitAt(t, repo, "config", "filter.lfs.process", "git-lfs filter-process")
	gitAt(t, repo, "config", "filter.lfs.clean", "git-lfs clean -- %f")
	return repo
}

// treeAfter is the tree committing in repo creates after `git add` of each
// of adds, on a copy of the index, to approve before the line runs.
func treeAfter(t *testing.T, repo string, adds ...[]string) string {
	t.Helper()
	index := filepath.Join(t.TempDir(), "index")
	if err := copyIndex(filepath.Join(repo, ".git", "index"), index); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, add := range adds {
		run(append([]string{"add"}, add...)...)
	}
	return run("write-tree")
}

// approveTree records a passing check of tree in repo.
func approveTree(t *testing.T, repo, tree string) {
	t.Helper()
	gitAt(t, repo, "update-ref", "refs/slopcop/reviewed/"+tree, tree)
}

// A line that commits and pushes is judged on the tree the commit will
// create, which the gate replays on a copy of the index (#347): it passes
// when that tree is approved, and is refused when only HEAD's or another
// tree is.
func TestGateJudgesTreeSameLineCommitCreates(t *testing.T) {
	for _, tc := range []struct {
		command string
		adds    [][]string
	}{
		{`git commit -m x && git push`, nil},
		{`git commit -qm "fix: a; b" && git push origin HEAD`, nil},
		{`git commit -m 'x' && git push -u origin main`, nil},
		{`git commit -m x && git push origin HEAD:refs/heads/topic 2>&1`, nil},
		{`git -c commit.gpgsign=false commit -m x && git push && gh pr create --fill`, nil},
		{`git commit -m x && git push && echo "pushed $(date)"`, nil},
		{`git commit -am x && git push`, [][]string{{"-u"}}},
		{`git commit -a -s -m x && git push`, [][]string{{"-u"}}},
		{`git commit --all --message=x && git push`, [][]string{{"-u"}}},
		{`git add -A && git commit -m x && git push origin HEAD`, [][]string{{"-A"}}},
		{`git add . && git status --short && git commit -m x && git push`, [][]string{{"."}}},
		{`git add new.txt && git commit -m x && git push`, [][]string{{"new.txt"}}},
		{`git add -- new.txt tracked.txt && git commit -m x && git push`, [][]string{{"new.txt", "tracked.txt"}}},
		{`git add new.txt && git commit -am x && git push`, [][]string{{"new.txt"}, {"-u"}}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			repo := commitTreeRepo(t)
			head := gitAt(t, repo, "rev-parse", "HEAD^{tree}")
			approveTree(t, repo, head)
			tree := treeAfter(t, repo, tc.adds...)
			if tree == head {
				t.Fatal("the commit would change nothing")
			}
			if blocked, stderr := runGateHook(t, repo, tc.command); !blocked || !strings.Contains(stderr, "the tree "+tree+" that `git commit` on this line will create") {
				t.Fatalf("unchecked tree %s: blocked %v: %s", tree, blocked, stderr)
			}
			index, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			objects := looseObjects(t, repo)
			approveTree(t, repo, tree)
			if blocked, stderr := runGateHook(t, repo, tc.command); blocked {
				t.Fatalf("approved tree %s blocked: %s", tree, stderr)
			}
			// The replay leaves the index and the object store alone.
			after, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(index, after) {
				t.Error("the gate changed the index")
			}
			if got := looseObjects(t, repo); got != objects {
				t.Errorf("the gate wrote objects: %d before, %d after", objects, got)
			}
			// Running the line up to its push commits the tree judged.
			if got := runBeforePush(t, repo, tc.command); got != tree {
				t.Errorf("the line committed %s, the gate judged %s", got, tree)
			}
		})
	}
}

// runBeforePush runs command in repo up to its first push, with no global
// git config, and gives the tree HEAD then has.
func runBeforePush(t *testing.T, repo, command string) string {
	t.Helper()
	before, _, ok := strings.Cut(command, " && git push")
	if !ok {
		t.Fatalf("%q has no push", command)
	}
	cmd := exec.Command("sh", "-c", before)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v: %s", before, err, out)
	}
	return gitAt(t, repo, "rev-parse", "HEAD^{tree}")
}

// looseObjects counts the files in repo's object store.
func looseObjects(t *testing.T, repo string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(repo, ".git", "objects"), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A line the gate cannot replay exactly is refused as before, even where
// every tree it might commit is approved.
func TestGateRefusesCommitItCannotReplay(t *testing.T) {
	for _, tc := range []struct{ command, why string }{
		{`git commit --amend -m x && git push`, "--amend"},
		{`git commit -m x staged.txt && git push`, "names paths"},
		{`git commit -m x -- staged.txt && git push`, "--"},
		{`git commit -o -m x staged.txt && git push`, "-o"},
		{`git commit --only -m x && git push`, "--only"},
		{`git commit -i -m x tracked.txt && git push`, "-i"},
		{`git commit --include -m x && git push`, "--include"},
		{`git commit -p -m x && git push`, "-p"},
		{`git commit --interactive && git push`, "--interactive"},
		{`git commit --allow-empty -m x && git push`, "--allow-empty"},
		{`git commit -F msg.txt && git push`, "-F"},
		{`git commit --fixup HEAD && git push`, "--fixup"},
		{`git -c core.hooksPath=/tmp/h commit -m x && git push`, "not one the gate replays"},
		{`git --config-env=core.hooksPath=H commit -m x && git push`, "not one the gate replays"},
		{`git -C . commit -m x && git push`, "not one the gate replays"},
		{`git commit -m x; git push`, "joined by &&"},
		{"git commit -m x\ngit push", "more than one"},
		{`git commit -m x || git push`, "joined by &&"},
		{`git commit -m x && git push | tail -1`, "joined by &&"},
		{`git commit -m x && git push > log.txt`, "expansion, a redirection"},
		{`touch new2.txt && git commit -am x && git push`, "`touch new2.txt`"},
		{`cd . && git commit -m x && git push`, "`cd .`"},
		{`git commit -m "$(make fmt)" && git push`, "expansion"},
		{"git commit -m \"`make fmt`\" && git push", "expansion"},
		{`git commit -m x && make && git push`, "`make`"},
		{`git add '*.txt' && git commit -m x && git push`, "literal paths"},
		{`git add *.txt && git commit -m x && git push`, "expansion"},
		{`git add :/ && git commit -m x && git push`, "literal paths"},
		{`git add -f new.txt && git commit -m x && git push`, "literal paths"},
		{`git add missing.txt && git commit -m x && git push`, "replaying it failed"},
		{`git commit -m x && git add new.txt && git push`, "literal paths"},
		{`GIT_INDEX_FILE=/tmp/i git commit -m x && git push`, "expansion, a redirection"},
		{`env git commit -m x && git push`, "not one the gate replays"},
		{`git commit -m x && git push origin other`, "sends other"},
		{`git commit -m x && git push origin +HEAD`, "other than HEAD"},
		{`git commit -m x && git push --all`, "other than HEAD"},
		{`git commit -m x && git push --tags origin`, "other than HEAD"},
		{`git commit -m x && git push origin HEAD main`, "other than HEAD"},
		{`git commit -m x && git -c push.default=matching push`, "not one the gate replays"},
		{`git push && git commit -m x && git push`, "pushes before it commits"},
		{`git commit -m x && git commit -am y && git push`, "exactly once"},
		{`git commit -m x && git status --output=s.txt && git push`, "git status"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			repo := commitTreeRepo(t)
			for _, tree := range []string{gitAt(t, repo, "rev-parse", "HEAD^{tree}"), treeAfter(t, repo), treeAfter(t, repo, []string{"-A"})} {
				approveTree(t, repo, tree)
			}
			blocked, stderr := runGateHook(t, repo, tc.command)
			if !blocked {
				t.Fatal("let through")
			}
			for _, want := range []string{"Run the push as its own command", tc.why} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr lacks %q: %s", want, stderr)
				}
			}
		})
	}
}

// What the repository is doing can change what a commit holds after the
// gate judged the line: a commit hook, which runs only once the line does,
// or a merge in progress. The gate refuses those as before.
func TestGateRefusesCommitWhoseTreeRepositoryMayChange(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		set       func(t *testing.T, repo string)
	}{
		{"pre-commit hook", "pre-commit hook", func(t *testing.T, repo string) {
			writeFile(t, repo, ".git/hooks/pre-commit", "#!/bin/sh\n")
		}},
		{"post-commit hook", "post-commit hook", func(t *testing.T, repo string) {
			writeFile(t, repo, ".git/hooks/post-commit", "#!/bin/sh\n")
		}},
		{"core.hooksPath", "commit-msg hook", func(t *testing.T, repo string) {
			hooks := t.TempDir()
			writeFile(t, hooks, "commit-msg", "#!/bin/sh\n")
			gitAt(t, repo, "config", "core.hooksPath", hooks)
		}},
		{"hook in config", "git config sets hooks", func(t *testing.T, repo string) {
			gitAt(t, repo, "config", "hook.fmt.command", "make fmt")
		}},
		{"clean filter", "tracked.txt has a filter attribute", func(t *testing.T, repo string) {
			gitAt(t, repo, "config", "filter.stamp.clean", "cat")
			writeFile(t, repo, ".git/info/attributes", "tracked.txt filter=stamp\n")
		}},
		{"merge in progress", "merge, cherry-pick, revert or rebase is in progress", func(t *testing.T, repo string) {
			writeFile(t, repo, ".git/MERGE_HEAD", gitAt(t, repo, "rev-parse", "HEAD")+"\n")
		}},
		{"rebase in progress", "merge, cherry-pick, revert or rebase is in progress", func(t *testing.T, repo string) {
			writeFile(t, repo, ".git/rebase-merge/head-name", "refs/heads/main\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := commitTreeRepo(t)
			approveTree(t, repo, treeAfter(t, repo, []string{"-u"}))
			command := `git commit -am x && git push`
			if blocked, stderr := runGateHook(t, repo, command); blocked {
				t.Fatalf("approved tree blocked before the change: %s", stderr)
			}
			tc.set(t, repo)
			blocked, stderr := runGateHook(t, repo, command)
			if !blocked {
				t.Fatal("let through")
			}
			for _, want := range []string{"Run the push as its own command", tc.why} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr lacks %q: %s", want, stderr)
				}
			}
		})
	}
}

// A repository with no commit yet commits its index as the first tree.
func TestGateJudgesFirstCommitTree(t *testing.T) {
	repo := testInitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, ".git", "slopcop"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "a.txt", "a\n")
	command := `git add -A && git commit -m init && git push -u origin HEAD`
	if blocked, _ := runGateHook(t, repo, command); !blocked {
		t.Fatal("unchecked first commit let through")
	}
	approveTree(t, repo, treeAfter(t, repo, []string{"-A"}))
	if blocked, stderr := runGateHook(t, repo, command); blocked {
		t.Fatalf("approved first commit blocked: %s", stderr)
	}
}

// A pre-push hook cannot change what its own push sends, so one push after
// the commit stays allowed; it can move HEAD before a second one, so a line
// with two is refused.
func TestGatePrePushHookAndLaterPushes(t *testing.T) {
	repo := commitTreeRepo(t)
	approveTree(t, repo, treeAfter(t, repo))
	writeFile(t, repo, ".git/hooks/pre-push", "#!/bin/sh\n")
	if blocked, stderr := runGateHook(t, repo, `git commit -m x && git push -u origin HEAD`); blocked {
		t.Fatalf("one push blocked: %s", stderr)
	}
	blocked, stderr := runGateHook(t, repo, `git commit -m x && git push -u origin HEAD && gh pr create --fill`)
	if !blocked || !strings.Contains(stderr, "pre-push hook") {
		t.Fatalf("second push after a pre-push hook: blocked %v: %s", blocked, stderr)
	}
}
