package cli

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// A push sends commits, and they are not always HEAD's: `git push origin
// refs/tags/v1.2.3` sends the commit the tag names, and when that commit is
// already on the remote it sends no new code at all, as when a release tags a
// merged commit. Where a git push names what it sends with explicit refspecs,
// the gate judges each source commit: one the remote already has passes, and
// any other needs a passing check of its own tree. A push whose words do not
// say what it sends (no refspec, --all, --tags, a glob, a variable, a wrapper)
// is judged on HEAD's tree, as before.

// pushSends is what one git push names to send: the remote and the source of
// each refspec. A deletion has no source.
type pushSends struct {
	remote string
	srcs   []string
}

// commitID matches a word that may be an abbreviated or full commit id.
var commitID = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

// pushValueOptions are git push options whose value is the next word.
var pushValueOptions = map[string]bool{"-o": true, "--push-option": true}

// pushPlainOptions are git push options that do not change which refs or
// commits it sends. A force and --follow-tags are left to HEAD, as
// pushesOnlyPublished leaves them.
var pushPlainOptions = map[string]bool{
	"--no-force-with-lease": true, "--no-force-if-includes": true, "-u": true, "--set-upstream": true,
	"-n": true, "--dry-run": true, "-q": true, "--quiet": true, "-v": true, "--verbose": true,
	"--progress": true, "--no-progress": true, "--verify": true, "--no-verify": true,
	"--atomic": true, "--no-atomic": true, "--porcelain": true, "--signed": true, "--no-signed": true,
	"--thin": true, "--no-thin": true, "-4": true, "-6": true, "--ipv4": true, "--ipv6": true,
	"--no-follow-tags": true, "--recurse-submodules=no": true,
	"--recurse-submodules=check": true, "--no-recurse-submodules": true,
}

// gitPlainGlobals are git's global options that leave a push's refs alone,
// by whether they take the next word as a value.
var gitPlainGlobals = map[string]bool{
	"-C": true, "--git-dir": true, "--work-tree": true,
	"--no-pager": false, "-P": false, "--no-optional-locks": false, "--no-replace-objects": false,
}

// readPushSends reads what a git command's arguments (after git) push, or nil
// when they do not say: then the push is judged on HEAD's tree.
func readPushSends(args argv) *pushSends {
	if slices.Contains(args.dyn, true) {
		return nil
	}
	words := args.vals
	i := 0
	for ; i < len(words) && strings.HasPrefix(words[i], "-"); i++ {
		word := words[i]
		takesValue, known := gitPlainGlobals[word]
		switch {
		case known && takesValue:
			i++
		case known, strings.HasPrefix(word, "--git-dir="), strings.HasPrefix(word, "--work-tree="):
		default:
			// -c may set push.default, remote.*.push or an alias.
			return nil
		}
	}
	if i >= len(words) || words[i] != "push" {
		return nil
	}
	var positional []string
	deleting := false
	for i++; i < len(words); i++ {
		word := words[i]
		switch {
		case word == "--":
			positional = append(positional, words[i+1:]...)
			i = len(words)
		case !strings.HasPrefix(word, "-") || word == "-":
			positional = append(positional, word)
		case pushValueOptions[word]:
			i++
		case pushPlainOptions[word], strings.HasPrefix(word, "--push-option="), strings.HasPrefix(word, "--signed="):
		case word == "-d" || word == "--delete":
			deleting = true
		case !strings.HasPrefix(word, "--") && strings.Trim(word[1:], "nqvu46d") == "":
			// Bundled short flags: -du.
			deleting = deleting || strings.Contains(word, "d")
		default:
			// --all, --tags, --mirror, --prune, --repo, --exec, ...
			return nil
		}
	}
	if len(positional) < 2 {
		// No refspec: what it sends depends on push.default and the
		// branch's upstream, so HEAD stands for it.
		return nil
	}
	sends := &pushSends{remote: positional[0]}
	refspecs := positional[1:]
	for j := 0; j < len(refspecs); j++ {
		spec := refspecs[j]
		if spec == "tag" && j+1 < len(refspecs) {
			// git push origin tag v1 is refs/tags/v1:refs/tags/v1.
			j++
			spec = "refs/tags/" + refspecs[j]
		}
		if deleting {
			continue
		}
		src, dst, colon := strings.Cut(spec, ":")
		switch {
		case strings.HasPrefix(spec, "+"):
			// A forced spec is left to HEAD.
			return nil
		case !colon && commitID.MatchString(src):
			// A commit with no destination names no ref to update.
			return nil
		case src == "" && dst == "":
			// : pushes the matching branches, which this does not list.
			return nil
		case src == "":
			// :dst deletes dst.
			continue
		case strings.ContainsAny(src, "*^~"):
			// A glob pushes refs this does not list; a revision
			// expression is left to HEAD.
			return nil
		case src == "@":
			src = "HEAD"
		}
		sends.srcs = append(sends.srcs, src)
	}
	return sends
}

// unreviewedSource is a push blocked on a commit other than HEAD, which an
// override on the same line, approving HEAD's tree, does not approve.
type unreviewedSource struct{ error }

// gateSends judges what a push from root sends: HEAD's tree when head is set,
// as gateTree does, and each source the readable pushes name.
func gateSends(root string, head bool, sends []pushSends) error {
	if head {
		if err := gateTree(root); err != nil {
			return err
		}
	}
	armed, ok := armedRoot(root)
	if !ok {
		return nil
	}
	for _, s := range sends {
		for _, src := range s.srcs {
			if err := gateSource(armed, s.remote, src); err != nil {
				return err
			}
		}
	}
	return nil
}

// gateSource judges one source a push sends to remote: a commit the remote
// already has sends no new code and passes; HEAD is judged as gateTree does;
// any other commit needs a passing check of its own tree.
func gateSource(root, remote, src string) error {
	// Read as the push sends it: a replace ref could swap a tag's target.
	out, err := gitx.RunBytes(root, asPushed(), "rev-parse", "--verify", "--quiet", "--end-of-options", src+"^{commit}")
	commit := strings.TrimSpace(string(out))
	if err != nil || commit == "" {
		// Not a commit here (git push will refuse it, or it names a tree
		// or blob): judged on HEAD as before.
		return gateTree(root)
	}
	if onRemote(root, remote, commit) {
		return nil
	}
	if head, err := gitx.Run(root, "rev-parse", "--verify", "HEAD^{commit}"); err == nil && head == commit {
		return gateTree(root)
	}
	// The tree the push sends, not a replacement's.
	out, err = gitx.RunBytes(root, asPushed(), "rev-parse", "--verify", commit+"^{tree}")
	tree := strings.TrimSpace(string(out))
	if err == nil && tree == "" {
		err = errors.New("no tree")
	}
	if err != nil {
		return unreviewedSource{fmt.Errorf("slopcop: push blocked: cannot read the tree of %s (commit %s) that this push sends from %s: %w", src, commit, root, err)}
	}
	reviewed, err := gitx.Run(root, "rev-parse", "--verify", "--quiet", "refs/slopcop/reviewed/"+tree)
	if err == nil && reviewed == tree {
		if err := treeReviewStands(root, tree, fmt.Sprintf("the tree %s of %s (commit %s)", tree, src, commit)); err != nil {
			return unreviewedSource{err}
		}
		return nil
	}
	return unreviewedSource{fmt.Errorf("slopcop: push blocked: this push sends %s (commit %s), which the remote %s does not have yet, and its tree %s in %s has no passing slopcop check. The gate judges the commits a push sends, not HEAD: check out that commit, run `slopcop check` there until it approves the tree (see the slopcop skill), then push; or push a commit that passed, or one the remote already has", src, commit, remote, tree, root)}
}

// onRemote reports whether every repository a push to remote reaches already
// has commit, so the push sends no new commits. As for pushesOnlyPublished,
// it asks each push URL (ls-remote, see hasCommits) rather than trusting
// local remote-tracking refs, which a command line can write. A remote given
// as a URL, or one not configured, is not looked up, since a pushInsteadOf
// may rewrite it where ls-remote would not.
func onRemote(root, remote, commit string) bool {
	if remote == "" || strings.ContainsAny(remote, "/:*?[\\") {
		return false
	}
	urls, err := gitx.Run(root, "remote", "get-url", "--push", "--all", "--", remote)
	if err != nil || urls == "" {
		return false
	}
	for url := range strings.SplitSeq(urls, "\n") {
		if !hasCommits(root, url, []string{commit}) {
			return false
		}
	}
	return true
}

// sendsQuiet are commands that may sit on a line beside its pushes without
// moving a ref the pushes name: cd, and filters of their output.
var sendsQuiet = map[string]bool{"cd": true, "pushd": true, "popd": true, "tail": true, "head": true, "grep": true, "cat": true}

// onlyPushes reports whether every command on a line is a plain push or one
// of sendsQuiet. The gate reads refs before the line runs, so only then do
// the sources it resolves stay what the pushes send: `git tag -f v1 HEAD &&
// git push --force origin v1` moves v1 first. It reads the line's syntax
// tree, so a quote in a comment cannot hide a command.
func onlyPushes(command string) bool {
	cmds, err := parseShell(command, false)
	if err != nil {
		return false
	}
	for _, c := range cmds {
		if len(c.words) == 0 && len(c.assigns) == 0 {
			continue
		}
		if len(c.words) == 0 || len(c.assigns) > 0 || c.dyn[0] || c.byUnknownPath() {
			return false
		}
		name := c.name()
		switch {
		case (name == "git" || name == "gh") && pushWords(name, c.args().vals):
		case sendsQuiet[name] && len(c.redirs) == 0:
			// A filter that redirects may write a ref file:
			// cat .git/refs/heads/x > .git/refs/tags/v1.
		default:
			return false
		}
	}
	return true
}

// errUnreviewedSource reports whether err blocks a commit other than HEAD.
func errUnreviewedSource(err error) bool {
	var u unreviewedSource
	return errors.As(err, &u)
}
