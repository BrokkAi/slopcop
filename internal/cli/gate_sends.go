package cli

import (
	"errors"
	"fmt"
	"path/filepath"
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
// is judged on HEAD's tree, as before. --tags sends every local tag, which
// the gate lists; a plain `git tag <name>` on the same line makes a tag the
// gate cannot resolve yet, so it judges the commit that tag will name.

// pushSends is what one git push names to send: the remote and the source of
// each refspec, and whether --tags adds every local tag. A deletion has no
// source.
type pushSends struct {
	remote string
	srcs   []string
	tags   bool
}

// plannedTag is a tag a plain `git tag` on the line creates before a push
// may send it: its name, the directory it runs in, and the commit it will
// name there (HEAD or a commit id).
type plannedTag struct {
	name, dir, rev string
}

// tagCreateFlags are git tag options that leave which commit the tag names
// alone, by whether they take the next word as a value.
var tagCreateFlags = map[string]bool{
	"-a": false, "--annotate": false, "-s": false, "--sign": false, "--no-sign": false,
	"-m": true, "--message": true, "-F": true, "--file": true, "-u": true, "--local-user": true,
	"--cleanup": true,
}

// readTagCreate reads a plain `git tag [-a] [-m msg] <name> [<commit>]` from
// a git command's arguments (after git): it creates name at HEAD, or at a
// commit id, and moves no ref that already exists, since without -f git tag
// refuses an existing name. Anything else (a global option, -f, -d, a list,
// any other start point, a word the shell expands) returns nil. The start
// point is only HEAD or a commit id, full or abbreviated, which no other
// command the gate allows beside a push can move, save a tag the line makes
// under the same name (see gatePlannedTag). A branch or other ref name is not
// read: a push on the line may move a remote-tracking branch such as
// origin/main before git tag reads it.
func readTagCreate(args argv) *plannedTag {
	if slices.Contains(args.dyn, true) {
		return nil
	}
	words := args.vals
	if len(words) == 0 || words[0] != "tag" {
		return nil
	}
	var positional []string
	for i := 1; i < len(words); i++ {
		word := words[i]
		takesValue, known := tagCreateFlags[word]
		switch {
		case word == "--":
			positional = append(positional, words[i+1:]...)
			i = len(words)
		case !strings.HasPrefix(word, "-"):
			positional = append(positional, word)
		case known && takesValue:
			i++
		case known, strings.HasPrefix(word, "--message="), strings.HasPrefix(word, "--file="),
			strings.HasPrefix(word, "--local-user="), strings.HasPrefix(word, "--cleanup="),
			len(word) > 2 && (strings.HasPrefix(word, "-m") || strings.HasPrefix(word, "-F")) && !strings.HasPrefix(word, "--"):
			// -mmessage, -Ffile.
		default:
			// -f, -d, -l, -v, --contains, ...
			return nil
		}
	}
	tag := &plannedTag{rev: "HEAD"}
	switch len(positional) {
	case 2:
		rev := positional[1]
		switch {
		case rev == "HEAD", rev == "@":
		case commitID.MatchString(rev):
			// A full or abbreviated id. git reads it as a ref
			// first, and a tag the line makes may take its name
			// (git tag cafe HEAD && git tag v1 cafe): gatePlannedTag
			// refuses that, and reads any other the way git tag will.
			tag.rev = rev
		default:
			return nil
		}
		fallthrough
	case 1:
		tag.name = positional[0]
	default:
		return nil
	}
	if tag.name == "" || strings.HasPrefix(tag.name, "-") {
		return nil
	}
	return tag
}

// names reports whether a push source names this tag.
func (t plannedTag) names(src string) bool {
	return src == t.name || src == "tags/"+t.name || src == "refs/tags/"+t.name
}

// commitID matches a word that may be an abbreviated or full commit id.
var commitID = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

// pushValueOptions are git push options whose value is the next word.
var pushValueOptions = map[string]bool{"-o": true, "--push-option": true}

// pushPlainOptions are git push options that do not change which refs or
// commits it sends. A force is left to HEAD, as pushesOnlyPublished leaves
// it.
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
	deleting, tags := false, false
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
		case word == "--tags":
			// Every local tag, which gateSends lists.
			tags = true
		case word == "--follow-tags":
			// Adds annotated tags of commits the refspecs already
			// send, so the commits judged stay the same.
		case !strings.HasPrefix(word, "--") && strings.Trim(word[1:], "nqvu46d") == "":
			// Bundled short flags: -du.
			deleting = deleting || strings.Contains(word, "d")
		default:
			// --all, --tags, --mirror, --prune, --repo, --exec, ...
			return nil
		}
	}
	if deleting && tags {
		return nil
	}
	if len(positional) < 2 && !(tags && len(positional) == 1) {
		// No refspec: what it sends depends on push.default and the
		// branch's upstream, so HEAD stands for it. With --tags and no
		// refspec, git pushes refs/tags/* alone.
		return nil
	}
	sends := &pushSends{remote: positional[0], tags: tags}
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
// as gateTree does, and each source the readable pushes name. tags are the
// tags `git tag` makes on the line, which a push may name before they exist.
func gateSends(root string, head bool, sends []pushSends, tags []plannedTag) error {
	if head {
		if err := gateTree(root); err != nil {
			return err
		}
	}
	armed, ok := armedRoot(root)
	if !ok {
		return nil
	}
	tags = tagsIn(armed, tags)
	for _, s := range sends {
		for _, src := range s.srcs {
			planned := false
			for _, t := range tags {
				if !t.names(src) {
					continue
				}
				planned = true
				if err := gatePlannedTag(armed, s.remote, t, tags); err != nil {
					return err
				}
			}
			if planned && !resolves(armed, src) {
				// The tag does not exist yet; what it will name was
				// judged. Where it exists, git tag fails and the push
				// may send it as it is, so that is judged too.
				continue
			}
			if err := gateSource(armed, s.remote, src); err != nil {
				return err
			}
		}
		if s.tags {
			if err := gateAllTags(armed, s.remote, tags); err != nil {
				return err
			}
		}
	}
	return nil
}

// tagsIn keeps the planned tags made in root's repository, from any of its
// checkouts, and those made where the gate cannot tell: a tag made in
// another repository is not one a push from root sends.
func tagsIn(root string, tags []plannedTag) []plannedTag {
	common := func(dir string) string {
		out, err := gitx.Run(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return ""
		}
		if real, err := filepath.EvalSymlinks(out); err == nil {
			return real
		}
		return out
	}
	mine := common(root)
	var kept []plannedTag
	for _, t := range tags {
		if t.dir == unknownDir || t.dir == "" || mine == "" {
			kept = append(kept, t)
			continue
		}
		if theirs := common(t.dir); theirs == "" || theirs == mine {
			kept = append(kept, t)
		}
	}
	return kept
}

// resolves reports whether src names a commit in root now.
func resolves(root, src string) bool {
	out, err := gitx.RunBytes(root, asPushed(), "rev-parse", "--verify", "--quiet", "--end-of-options", src+"^{commit}")
	return err == nil && strings.TrimSpace(string(out)) != ""
}

// gatePlannedTag judges the commit a tag made on the line will name: HEAD or
// a commit id, read in the directory git tag runs in, which may be another
// checkout of the same repository. planned are all the tags the line makes:
// git reads a commit id as a ref name first, so one of them named like the id
// could change what it names by the time git tag runs.
func gatePlannedTag(root, remote string, t plannedTag, planned []plannedTag) error {
	// Where the gate cannot pin down the commit, it blocks rather than
	// judge HEAD, which need not be what the tag names.
	unsure := func(why string) error {
		return unreviewedSource{fmt.Errorf("slopcop: push blocked: this line makes the tag %s and may push it, and the gate cannot tell which commit it will name: %s. Make the tag as its own command first, then push it", t.name, why)}
	}
	if t.dir == unknownDir || t.dir == "" {
		return unsure("it runs in a directory that depends on the shell")
	}
	if t.rev != "HEAD" {
		for _, other := range planned {
			if other.names(t.rev) {
				return unsure("the line also makes a tag named " + other.name + ", which git may read " + t.rev + " as")
			}
		}
	}
	// Nothing else the gate allows on the line moves a ref, so git tag
	// reads the id as rev-parse does now. An id that names no commit, or
	// more than one, fails here as it will there.
	out, err := gitx.RunBytes(t.dir, asPushed(), "rev-parse", "--verify", "--quiet", "--end-of-options", t.rev+"^{commit}")
	commit := strings.TrimSpace(string(out))
	if err != nil || commit == "" {
		return unsure(t.rev + " names no single commit here")
	}
	return gateCommit(root, remote, "the tag "+t.name+" this line makes", commit)
}

// gateAllTags judges a push --tags: every local tag, and every tag the line
// makes. It asks the remote once for all of them, then judges each tagged
// commit the remote lacks.
func gateAllTags(root, remote string, planned []plannedTag) error {
	refs, err := gitx.Run(root, "for-each-ref", "--format=%(refname)", "refs/tags/")
	if err != nil {
		return gateTree(root)
	}
	var names, commits []string
	if refs != "" {
		all := strings.Split(refs, "\n")
		// Each name starts with refs/, so none reads as an option.
		args := []string{"rev-parse"}
		for _, name := range all {
			args = append(args, name+"^{commit}")
		}
		out, err := gitx.RunBytes(root, asPushed(), args...)
		commits = strings.Fields(string(out))
		names = all
		if err != nil || len(commits) != len(all) {
			// Some tag names a tree or blob: that one is judged on
			// HEAD, and every other on its commit.
			names, commits = nil, nil
			for _, name := range all {
				out, err := gitx.RunBytes(root, asPushed(), "rev-parse", "--verify", "--quiet", name+"^{commit}")
				commit := strings.TrimSpace(string(out))
				if err != nil || commit == "" {
					if err := gateTree(root); err != nil {
						return err
					}
					continue
				}
				names = append(names, name)
				commits = append(commits, commit)
			}
		}
	}
	for _, t := range planned {
		if err := gatePlannedTag(root, remote, t, planned); err != nil {
			return err
		}
	}
	if len(commits) == 0 {
		return nil
	}
	missing := offRemote(root, remote, commits)
	for i, commit := range commits {
		if !missing[commit] {
			continue
		}
		if err := gateUnpublished(root, remote, names[i], commit); err != nil {
			return err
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
	return gateCommit(root, remote, src, commit)
}

// gateCommit judges commit, which a push sends to remote as src.
func gateCommit(root, remote, src, commit string) error {
	if onRemote(root, remote, commit) {
		return nil
	}
	return gateUnpublished(root, remote, src, commit)
}

// gateUnpublished judges a commit the remote lacks: HEAD as gateTree does,
// any other on a passing check of its own tree.
func gateUnpublished(root, remote, src, commit string) error {
	if head, err := gitx.Run(root, "rev-parse", "--verify", "HEAD^{commit}"); err == nil && head == commit {
		return gateTree(root)
	}
	// The tree the push sends, not a replacement's.
	out, err := gitx.RunBytes(root, asPushed(), "rev-parse", "--verify", commit+"^{tree}")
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
// has every commit, so the push sends no new commits. As for pushesOnlyPublished,
// it asks each push URL (ls-remote, see hasCommits) rather than trusting
// local remote-tracking refs, which a command line can write. A remote given
// as a URL, or one not configured, is not looked up, since a pushInsteadOf
// may rewrite it where ls-remote would not.
func onRemote(root, remote string, commits ...string) bool {
	return len(offRemote(root, remote, commits)) == 0
}

// offRemote is the set of commits some repository a push to remote reaches
// lacks, asking each push URL once (see onRemote). Where it cannot ask, every
// commit counts as missing.
func offRemote(root, remote string, commits []string) map[string]bool {
	all := map[string]bool{}
	for _, c := range commits {
		all[c] = true
	}
	if remote == "" || strings.ContainsAny(remote, "/:*?[\\") {
		return all
	}
	urls, err := gitx.Run(root, "remote", "get-url", "--push", "--all", "--", remote)
	if err != nil || urls == "" {
		return all
	}
	missing := map[string]bool{}
	for url := range strings.SplitSeq(urls, "\n") {
		lacks, ok := lacksCommits(root, url, commits)
		if !ok {
			return all
		}
		for c := range lacks {
			missing[c] = true
		}
	}
	return missing
}

// sendsQuiet are commands that may sit on a line beside its pushes without
// moving a ref the pushes name: cd, and filters of their output. A plain
// `git tag <name>` may too (see readTagCreate): it makes a new tag, whose
// commit gateSends judges.
var sendsQuiet = map[string]bool{"cd": true, "pushd": true, "popd": true, "tail": true, "head": true, "grep": true, "cat": true}

// onlyPushes reports whether every command on a line is a plain push or one
// of sendsQuiet. The gate reads refs before the line runs, so only then do
// the sources it resolves stay what the pushes send: `git tag -f v1 HEAD &&
// git push --force origin v1` moves v1 first. It reads the line's syntax
// tree, so a quote in a comment cannot hide a command.
func onlyPushes(command string) bool {
	others, ok := besidePushes(command)
	return ok && len(others) == 0
}

// besidePushes names each command on a line that is neither a plain push nor
// one of sendsQuiet, the commands that keep onlyPushes from holding, in the
// order the line runs them and each once. ok is false when the line does not
// parse.
func besidePushes(command string) (others []string, ok bool) {
	cmds, err := parseShell(command, false)
	if err != nil {
		return nil, false
	}
	add := func(name string) {
		if !slices.Contains(others, name) {
			others = append(others, name)
		}
	}
	for _, c := range cmds {
		if len(c.words) == 0 && len(c.assigns) == 0 {
			continue
		}
		if len(c.words) == 0 || len(c.assigns) > 0 || c.dyn[0] || c.byUnknownPath() {
			add("a command the shell expands or sets variables for")
			continue
		}
		name := c.name()
		args := c.args()
		switch {
		case (name == "git" || name == "gh") && pushWords(name, args.vals):
		case name == "git" && len(c.redirs) == 0 && readTagCreate(args) != nil:
		case sendsQuiet[name] && len(c.redirs) == 0:
			// A filter that redirects may write a ref file:
			// cat .git/refs/heads/x > .git/refs/tags/v1.
		case name == "git" && len(args.vals) > 0 && !args.dyn[0]:
			add("git " + args.vals[0])
		default:
			add(name)
		}
	}
	return others, true
}

// headFallbackHint explains why a line whose pushes name what they send was
// judged on HEAD's tree instead: other commands run beside the pushes (#350).
// It is empty when no push on the line names what it sends, or nothing else
// runs.
func headFallbackHint(command string, sends []pushSends) string {
	named := slices.ContainsFunc(sends, func(s pushSends) bool { return len(s.srcs) > 0 || s.tags })
	if !named {
		return ""
	}
	others, ok := besidePushes(command)
	if !ok || len(others) == 0 {
		return ""
	}
	hint := fmt.Sprintf("The gate judged HEAD's tree, not what the push sends, because this line also runs %s, which may move the refs the push names. Run the push as its own command: then a push of a commit the remote already has, such as a release tag of a merged commit, passes without a check", strings.Join(others, ", "))
	if slices.Contains(others, "git tag") {
		hint += ". A plain `git tag <name>` may go before it with &&, naming HEAD or a commit id, not a branch name"
	}
	return hint
}

// errUnreviewedSource reports whether err blocks a commit other than HEAD.
func errUnreviewedSource(err error) bool {
	var u unreviewedSource
	return errors.As(err, &u)
}
