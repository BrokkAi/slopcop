package cli

import (
	"path/filepath"
	"slices"
	"testing"
)

// saysPush reports whether any command on a line pushes in a form only
// indirect reads.
func saysPush(t *testing.T, line string) bool {
	t.Helper()
	cmds, err := parseShell(line, false)
	if err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return slices.ContainsFunc(cmds, newIndirect(line, cmds).pushes)
}

// TestGateIndirectPushes covers the pushes that do not put the word push in
// git's subcommand position, or do not name git as the command.
func TestGateIndirectPushes(t *testing.T) {
	// A variable the lines read as unset, whatever the tests inherit.
	for _, name := range []string{"G", "O", "A", "ACTION", "FLAGS", "TOOL", "DOCKER"} {
		t.Setenv(name, "")
	}
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		// A subcommand that pushes under another name.
		{"git subtree push --prefix dist origin gh-pages", true},
		{"git subtree -P dist push origin gh-pages", true},
		{"git -C site subtree --prefix=dist push origin gh-pages", true},
		{"git lfs push origin main", true},
		{"env git lfs push origin main", true},
		{"git subtree add --prefix push https://example.com/x.git main", false},
		{"git subtree pull --prefix dist origin push-fix", false},
		{"git lfs fetch origin push-fix", false},
		{"git lfs ls-files", false},
		// An alias the same line sets, then uses.
		{"git config alias.p push && git p", true},
		{"git config --global alias.P 'push origin HEAD' && git p", true},
		{"git config set alias.pub 'subtree push --prefix dist' && git pub origin gh-pages", true},
		{"git config alias.a b && git config alias.b push && git a", true},
		{`git config alias.p '!git push' && git p`, true},
		{"git -c alias.p=push p", true},
		{"git config alias.p push", false},
		{"git config alias.st status && git st", false},
		{"git config alias.sp 'stash push' && git sp", false},
		{"git config --get alias.p && git p", false},
		// A value pattern after a key that is read sets nothing.
		{"git config --get alias.p push && git p", false},
		{"git config get alias.p push && git p", false},
		{"git config --unset alias.p push; git p", false},
		{"git config --file .gitconfig --add alias.p push && git p", true},
		// A git binary named through an expansion.
		{"G=git; $G push", true},
		{`G="git -C ."; $G push`, true},
		{`"$(which git)" push`, true},
		{"$(command -v git) push origin HEAD", true},
		{"${GIT:-git} push", true},
		{"export GIT=/usr/bin/git; \"$GIT\" push -u origin topic", true},
		{"G=$(which git); $G -C . push", true},
		{"G=git; $G lfs push origin main", true},
		{"G=git; $G status", false},
		{"$DOCKER push registry.example.com/app:1", false},
		// The subcommand from stdin or an expansion.
		{"echo push | xargs git", true},
		{"printf 'push\\norigin\\n' | xargs git -C .", true},
		{"echo push | xargs -I{} git {} origin HEAD", true},
		{"xargs git <<< 'push origin HEAD'", true},
		{"git ${ACTION:-push} origin HEAD", true},
		{"git $(echo push) origin HEAD", true},
		{"A=push; git $A origin HEAD", true},
		{"git $FLAGS push", true},
		{"O=--no-pager; git $O push", true},
		{"git ls-files -m | xargs git add", false},
		{"git ls-files | grep push | xargs git add", false},
		{"git ls-files | xargs git", false},
		{"A=status; git $A", false},
		{`git "$@"`, false},
		// --exec is --upload-pack under another name, as is clone's -u.
		{"git ls-remote --exec='git push origin HEAD; git-upload-pack' .", true},
		{"git clone -u 'git push origin HEAD; git-upload-pack' . copy", true},
		{"git ls-remote --exec 'git push origin HEAD; git-upload-pack' .", true},
		{"git ls-remote --exec=git-upload-pack . refs/heads/main", false},
		{"git commit -m '--exec: handle git push errors'", false},
		// A hook the line writes, then triggers.
		{"cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\ngit push origin HEAD\nEOF\ngit commit -m x", true},
		{"echo 'git push origin HEAD' >> .husky/pre-commit && git commit -m x", true},
		{"tee \"$(git rev-parse --git-path hooks)/post-checkout\" <<'EOF'\ngit push origin HEAD\nEOF\ngit switch -", true},
		{"cat >& .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\ngit push origin HEAD\nEOF\ngit commit -m x", true},
		{"cat > .git/hooks/pre-commit <<'EOF' && git commit -m x\n#!/bin/sh\ngit push origin HEAD\nEOF", true},
		{"cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\ngit push origin HEAD\nEOF", false},
		// So does a substitution in an unquoted heredoc's body.
		{"cat > .git/hooks/pre-commit <<EOF\n#!/bin/sh\ncd \"$(git rev-parse --show-toplevel)\"\ngit push origin HEAD\nEOF", false},
		{"cat > .git/hooks/pre-commit <<EOF\n#!/bin/sh\ncd \"$(git rev-parse --show-toplevel)\"\ngit push origin HEAD\nEOF\ngit commit -m x", true},
		// The substitution that names the hook's directory runs before the
		// write, so it is no trigger.
		{"cat > \"$(git rev-parse --git-path hooks)/pre-commit\" <<'EOF'\n#!/bin/sh\ngit push origin HEAD\nEOF", false},
		{"git status; cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\ngit push origin HEAD\nEOF", false},
		{"cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\ngo vet ./...\nEOF\ngit commit -m x", false},
		{"cat > docs/hooks.md <<'EOF'\nA pre-push hook runs before git push.\nEOF\ngit add docs && git commit -m x", false},
		{"cat .git/hooks/pre-push; git status", false},
	} {
		if got := pushCommand(tc.cmd); got != tc.want {
			t.Errorf("%q: got %v, want %v", tc.cmd, got, tc.want)
		}
	}
	// Ordinary lines no indirect form reads as a push. Whether the gate lets
	// them through is for the whole-line match to say.
	for _, line := range []string{
		"git stash push -m wip && go test ./...",
		"git status; go build ./cmd/push",
		`git commit -m "Tighten the push gate" && go test ./...`,
		"git log --oneline -3 && npm test -- push",
		"git add internal/push.go && git commit -m 'explain git push'",
		"git config push.default simple && git status",
		"git checkout -b push-fix && git fetch origin",
		"git -c alias.p=push status",
		"O=--no-pager; git $O log --grep push",
		`"$(git rev-parse --show-toplevel)/tools/release" push`,
	} {
		if saysPush(t, line) {
			t.Errorf("%q: read as an indirect push", line)
		}
	}
}

// TestGateIndirectPushTargets covers where the gate places an indirect push:
// a git command in the repository its words name, judged on HEAD's tree, and
// any other form as a push it cannot follow.
func TestGateIndirectPushTargets(t *testing.T) {
	for _, name := range []string{"G", "O", "ACTION"} {
		t.Setenv(name, "")
	}
	cwd, other := t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		cmd    string
		target string
		unsure string
	}{
		{"git subtree push --prefix dist origin gh-pages", cwd, ""},
		{"git -C " + other + " lfs push origin main", other, ""},
		{"git --git-dir=" + other + "/.git lfs push origin main", other, ""},
		{"cd " + other + " && git config alias.p push && git p", other, ""},
		{"git config alias.p 'subtree push --prefix dist' && git -C " + other + " p origin gh-pages", other, ""},
		{"git -C " + other + " ${ACTION:-push} origin HEAD", other, ""},
		{"git --git-dir=" + other + "/.git ${ACTION:-push} origin HEAD", other, ""},
		{"git --git-dir " + other + "/.git $(echo push) origin HEAD", other, ""},
		// Shell code in an alias, and options in an expansion, may name
		// another repository.
		{"git config alias.p '!git -C " + other + " lfs push origin main' && git p", cwd, unsureShell},
		{"git -c alias.p='!git -C " + other + " push origin HEAD' p", cwd, unsureShell},
		{"git config alias.p '-C " + other + " push' && git p", cwd, unsureShell},
		{`O="-C ` + other + `"; git $O push`, cwd, unsureShell},
		{"git $(echo -C " + other + " push) origin HEAD", cwd, unsureShell},
		{"G=git; $G push", cwd, unsureShell},
		{"echo push | xargs git", cwd, unsureShell},
		{"cat > .git/hooks/pre-commit <<'EOF'\ngit push origin HEAD\nEOF\ngit commit -m x", cwd, unsureShell},
	} {
		plan := evalTargets(cwd, tc.cmd)
		want, _ := filepath.EvalSymlinks(tc.target)
		got := make([]string, len(plan.targets))
		for i, target := range plan.targets {
			got[i], _ = filepath.EvalSymlinks(target)
		}
		if !slices.Equal(got, []string{want}) || plan.unsure != tc.unsure {
			t.Errorf("%q: targets %v unsure %q, want [%s] unsure %q", tc.cmd, got, plan.unsure, want, tc.unsure)
		}
		if tc.unsure == "" && (!plan.head[plan.targets[0]] || len(plan.sends[plan.targets[0]]) > 0) {
			t.Errorf("%q: not judged on HEAD's tree", tc.cmd)
		}
	}
}

// TestGateIndirectPushAfterCommit covers a commit before a push under another
// subcommand: the gate judges the repository before the line runs, so the
// commit is named as what moves HEAD first.
func TestGateIndirectPushAfterCommit(t *testing.T) {
	for cmd, want := range map[string]string{
		"git commit -m x && git subtree push --prefix dist origin gh-pages": "git commit",
		"git config alias.p push && git commit -m x && git p":               "git commit",
		"git add . && git lfs push origin main":                             "",
		"git commit -m x && git lfs ls-files":                               "",
	} {
		if got := headMoverBeforePush(cmd); got != want {
			t.Errorf("%q: got %q, want %q", cmd, got, want)
		}
	}
}
