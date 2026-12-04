package cli

import (
	"strings"
	"testing"
)

func TestHeadMoverBeforePush(t *testing.T) {
	for _, tc := range []struct {
		command, want string
	}{
		{`git push`, ""},
		{`git commit -m x && git push`, "git commit"},
		{`git add -A && git commit -qm "fix: a; b" && git push origin HEAD`, "git commit"},
		{`git commit -m x; git push`, "git commit"},
		{"git commit -m x\ngit push", "git commit"},
		{`git -C . commit -m x && git push`, "git commit"},
		{`git merge --ff-only topic && git push`, "git merge"},
		{`git pull --rebase && git push`, "git pull"},
		{`git rebase origin/main && git push --force-with-lease`, "git rebase"},
		{`git reset --hard origin/main && git push`, "git reset"},
		{`git checkout main && git push`, "git checkout"},
		{`git checkout -b topic origin/main && git push -u origin topic`, "git checkout"},
		{`git commit -m x && gh pr create --fill`, "git commit"},
		{`slopcop override --reason x && git commit -m y && git push`, "git commit"},
		// An alias or -c may make a subcommand anything.
		{`git ci -m x && git push`, "git ci"},
		{`git -c alias.ci=commit ci -m x && git push`, "git -c alias.ci=commit ci -m x"},
		{`git stash branch topic stash@{0} && git push -u origin topic`, "git stash"},
		{`env git commit -am fix && git push`, "git commit"},
		{`env -i GIT_AUTHOR_NAME=x git commit -am fix && git push`, "git commit"},
		{`git fetch --update-head-ok upstream main:main && git push origin main`, "git fetch --update-head-ok"},
		{`env -u GIT_INDEX_FILE git commit -am fix && git push`, "git commit"},
		{`env --chdir=. git commit -am fix && git push`, "git commit"},
		{`git commit -am fix && env git push`, "git commit"},
		{`git commit -am fix && env -u X git push origin HEAD`, "git commit"},
		{`env -- git commit -am fix && git push`, "git commit"},
		{`git fetch -u upstream main:main && git push origin main`, "git fetch --update-head-ok"},
		// Commands that leave HEAD's commit alone.
		{`env FOO=1 git status && git push`, ""},
		{`git commit -m "say git push" && echo done`, ""},
		{`git stash && git push`, ""},
		{`git stash pop && git push`, ""},
		{`git add -A && git status && git push`, ""},
		{`git fetch origin && git push`, ""},
		{`git checkout -b topic && git push -u origin topic`, ""},
		{`git switch -c topic && git push -u origin topic`, ""},
		{`slopcop override --reason x && git push`, ""},
		{`cd sub && git push`, ""},
		{`make && git push`, ""},
		// After the push, a commit changes nothing the push sends.
		{`git push && git commit --allow-empty -m next`, ""},
		{`git commit -m x`, ""},
	} {
		if got := headMoverBeforePush(tc.command); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.command, got, tc.want)
		}
	}
}

// The gate judges a line before it runs, so a commit-then-push line is judged
// on the tree the commit will create, not on HEAD before it: refused whether
// or not that HEAD was approved when the new tree was not. A line it cannot
// replay is refused and says to push on its own. Where SlopCop guards nothing
// it is left alone.
func TestGateRefusesCommitThenPush(t *testing.T) {
	unapproved, _ := overrideGateRepo(t)
	approved, tree := overrideGateRepo(t)
	gitAt(t, approved, "update-ref", "refs/slopcop/reviewed/"+tree, tree)
	command := `git add -A && git commit -qm "fix" && git push origin HEAD`
	for name, repo := range map[string]string{"unapproved HEAD": unapproved, "approved HEAD": approved} {
		writeFile(t, repo, "new.txt", "new\n")
		blocked, stderr := runGateHook(t, repo, command)
		if !blocked {
			t.Fatalf("%s: commit-then-push of an unchecked tree let through", name)
		}
		if !strings.Contains(stderr, "that `git commit` on this line will create") {
			t.Errorf("%s: stderr does not name the tree the commit creates: %s", name, stderr)
		}
		blocked, stderr = runGateHook(t, repo, `git commit -qm "fix" --amend && git push origin HEAD`)
		if !blocked {
			t.Fatalf("%s: amend-then-push let through", name)
		}
		for _, want := range []string{"runs `git commit` before it pushes", "Run the push as its own command"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("%s: stderr lacks %q: %s", name, want, stderr)
			}
		}
	}
	// The same push on its own is judged on HEAD as before.
	if blocked, stderr := runGateHook(t, approved, `git push origin HEAD`); blocked {
		t.Fatalf("approved push on its own blocked: %s", stderr)
	}
	if blocked, stderr := runGateHook(t, approved, `git checkout -b topic && git push -u origin topic`); blocked {
		t.Fatalf("new branch at an approved HEAD blocked: %s", stderr)
	}
	unguarded := testInitRepo(t)
	if blocked, stderr := runGateHook(t, unguarded, command); blocked {
		t.Fatalf("unguarded checkout blocked: %s", stderr)
	}
}
