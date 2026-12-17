package cli

import (
	"fmt"
	"slices"
	"strings"
)

// The push gate runs before the hooked command line does, so it judges the
// repository as the line finds it. A line that commits and then pushes
// (`git commit -m x && git push`) would be judged on HEAD before the commit:
// blocked where that HEAD was never checked, and let through, with the new
// commit unchecked, where it was. Such a line is refused wherever the gate is
// armed, with the same advice: run the push as its own command.

// gitKeepsHead is the git subcommands that never change which commit HEAD
// is, so a push after them sends what the gate judged. Any other subcommand,
// an alias or an expansion among them, may commit, merge, rebase, reset or
// check out something else first.
var gitKeepsHead = map[string]bool{
	"add": true, "rm": true, "mv": true, "restore": true, "status": true, "log": true, "diff": true,
	"show": true, "fetch": true, "rev-parse": true, "branch": true, "remote": true, "ls-files": true,
	"describe": true, "tag": true, "blame": true, "grep": true, "shortlog": true, "for-each-ref": true,
	"cat-file": true, "merge-base": true, "rev-list": true, "ls-remote": true,
	"config": true, "help": true, "version": true, "notes": true, "worktree": true, "clean": true,
	"gc": true, "fsck": true, "lfs": true, "show-ref": true, "reflog": true, "range-diff": true,
	"format-patch": true, "archive": true, "check-ignore": true, "check-attr": true,
	"count-objects": true, "var": true, "submodule": true, "init": true, "clone": true, "push": true,
}

// headMoverBeforePush names the first command on a line that may change
// HEAD before the line pushes or opens a pull request, as it is written
// (`git commit`), or "" when none does. Commands after the last push do not
// count, nor does a command other than git: the gate does not guess what a
// script commits.
func headMoverBeforePush(command string) string {
	cmds, err := parseShell(command, false)
	if err != nil {
		return ""
	}
	mover := ""
	said := newIndirect(command, cmds)
	for _, cmd := range cmds {
		if len(cmd.words) == 0 {
			continue
		}
		name := cmd.name()
		// A push behind a wrapper (env git push) counts as one, as the
		// gate's own push match does, and so does one under another
		// subcommand (git subtree push); quoted text, such as a commit
		// message, does not.
		place, _ := said.gitPush(cmd)
		if (name == "git" || name == "gh") && pushWords(name, cmd.args().vals) || gitPush.MatchString(cmd.masked) || ghPRCreate.MatchString(cmd.masked) || place != pushNone {
			if mover != "" {
				return mover
			}
			continue
		}
		args := cmd.args()
		if name == "env" {
			// env [-i] [NAME=value ...] git ...: judge the git it runs.
			name, args = envCommand(args)
		}
		if name != "git" || mover != "" {
			continue
		}
		i, ok := gitSubcommand(args)
		switch {
		case !ok:
			mover = "git " + strings.Join(args.vals, " ")
		case i == len(args.vals):
		case args.vals[i] == "fetch" && slices.ContainsFunc(args.vals[i+1:], updatesHead):
			// It may fetch into the branch HEAD is on.
			mover = "git fetch --update-head-ok"
		case gitKeepsHead[args.vals[i]] || newBranchHere(args.vals[i], args.vals[i+1:]) || stashKeepsHead(args.vals[i], args.vals[i+1:]):
		default:
			mover = "git " + args.vals[i]
		}
	}
	return ""
}

// envCommand is the command env runs and its arguments, past env's options
// (-u NAME and -C DIR with their values) and NAME=value words. -S, which
// splits a string into the command, or an option it does not know gives
// "env" itself, which a caller reads as no git.
func envCommand(args argv) (string, argv) {
	for i := 0; i < len(args.vals); i++ {
		a := args.vals[i]
		switch {
		case args.dyn[i]:
			return "env", argv{}
		case a == "-u" || a == "--unset" || a == "-C" || a == "--chdir":
			i++
		case a == "--":
			if i+1 < len(args.vals) && !args.dyn[i+1] {
				return bare(args.vals[i+1]), argv{vals: args.vals[i+2:], dyn: args.dyn[i+2:]}
			}
			return "env", argv{}
		case a == "-i" || a == "--ignore-environment" || a == "-0" || a == "--null" || a == "-" ||
			strings.HasPrefix(a, "--unset=") || strings.HasPrefix(a, "--chdir=") ||
			len(a) > 2 && (strings.HasPrefix(a, "-u") || strings.HasPrefix(a, "-C")):
		case strings.HasPrefix(a, "-"):
			return "env", argv{}
		case strings.Contains(a, "="):
		default:
			return bare(a), argv{vals: args.vals[i+1:], dyn: args.dyn[i+1:]}
		}
	}
	return "env", argv{}
}

// updatesHead reports whether a git fetch option lets it update the branch
// HEAD is on: --update-head-ok, or -u alone or among short flags.
func updatesHead(a string) bool {
	return a == "--update-head-ok" || len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsRune(a[1:], 'u')
}

// stashKeepsHead reports whether a git stash command leaves HEAD's commit as
// it is: every form but `git stash branch`, which checks out the commit the
// stash was made on.
func stashKeepsHead(sub string, args []string) bool {
	return sub == "stash" && (len(args) == 0 || args[0] != "branch")
}

// newBranchHere reports whether a checkout or switch only starts a new
// branch at HEAD (`git checkout -b topic`, `git switch -c topic`), which
// leaves HEAD's commit as it is.
func newBranchHere(sub string, args []string) bool {
	if sub != "checkout" && sub != "switch" || len(args) != 2 {
		return false
	}
	switch args[0] {
	case "-b", "-B":
		return true
	case "-c", "-C":
		return sub == "switch"
	}
	return false
}

// commitThenPushText refuses a line that changes HEAD before it pushes, in a
// way the gate cannot follow: why says how.
func commitThenPushText(mover, why string) string {
	return fmt.Sprintf("slopcop: push blocked: this command line runs `%s` before it pushes, and the push gate judges the repository before the line runs, so it would judge HEAD as it was before `%s`, not what the push sends. The gate judges the tree a commit on the line will create only when it can replay the line exactly (`git add` of -A, -u or literal paths, then `git commit` or `git commit -a` with no paths, --amend or hooks, then `git push` of HEAD, all joined by &&), and here %s. Run the push as its own command: first the rest of the line, then, once `slopcop check` approves the committed tree, `git push` (or `gh pr create`) on its own", mover, mover, why)
}
