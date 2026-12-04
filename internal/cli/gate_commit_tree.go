package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"mvdan.cc/sh/v3/syntax"
)

// A line that commits and then pushes (`git commit -am x && git push`) runs
// after the gate judges it, so HEAD's tree is not what the push sends. When
// the gate can tell, before the line runs, exactly which tree the commit will
// create, it judges that tree instead (#347). It follows only a line it can
// model exactly, and refuses any other, as it did before:
//
//   - every command up to the last push is joined by &&, so a command that
//     fails stops the push, and each is one the gate reads word for word,
//     with no expansion, redirection (other than 2>&1), cd or git -C;
//   - before the commit, only `git add` of literal paths, -A or -u, and
//     `git status`; after it, only `git status`, `git push` of HEAD and
//     `gh pr create`;
//   - the commit takes no pathspec, --amend, --only, --include, --patch,
//     --allow-empty or other option that changes what it commits;
//   - no merge, cherry-pick, revert or rebase is in progress;
//   - when the line stages files (git add or -a), no changed or untracked
//     file has a filter attribute, since its clean filter may give other
//     bytes the second time.
//
// The gate replays the adds, and -a, on a copy of the index with new objects
// in a temporary directory, so the user's index and object store stay as
// they are, and judges the tree `git write-tree` gives.
//
// A commit hook could still change what the commit holds: a pre-commit hook
// that formats and stages files, or a post-commit hook that amends. The gate
// judges a tool call once, before any of it runs, so nothing would judge the
// push again after such a hook. A repository with any hook that runs during
// a commit is therefore refused as before.

// commitLine is a command line that commits and then pushes, read as the gate
// can replay it.
type commitLine struct {
	// adds are the arguments of each `git add` before the commit, after add.
	adds [][]string
	// all says the commit stages tracked changes first (-a).
	all bool
	// refspecs are the refspecs the pushes name, each to be HEAD or the
	// branch HEAD is on.
	refspecs []string
	// pushes counts the pushes and pull requests the line runs after the
	// commit.
	pushes int
}

// commitHooks are the hooks git may run while it commits, any of which could
// change what the commit holds or which commit HEAD is.
var commitHooks = []string{"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit", "post-index-change", "reference-transaction"}

// safeGitConfig are the -c keys that change nothing a commit holds or a push
// sends.
var safeGitConfig = map[string]bool{"user.name": true, "user.email": true, "commit.gpgsign": true}

// statusFlag matches the git status options that only shape its output.
var statusFlag = regexp.MustCompile(`^(-[sb]+|--short|--branch|--porcelain(=v[12])?)$`)

// gateCommitThenPush judges a line that runs mover, a command that may move
// HEAD, before it pushes from roots: on the tree a commit on it will create
// when the gate can predict that tree, and refused otherwise.
func gateCommitThenPush(cwd, command string, roots []string, mover string) error {
	line, why := readCommitLine(command)
	if line == nil {
		return errors.New(commitThenPushText(mover, why))
	}
	root, tree, err := predictCommitTree(cwd, line, roots)
	if err != nil {
		return errors.New(commitThenPushText(mover, err.Error()))
	}
	return judgeTree(root, tree, "the tree "+tree+" that `git commit` on this line will create")
}

// readCommitLine reads command as a line whose commit the gate can replay,
// or gives nil and why it cannot.
func readCommitLine(command string) (*commitLine, string) {
	file, err := shellParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) != 1 {
		return nil, "it is more than one command chain"
	}
	var chain []*syntax.Stmt
	if !andChain(file.Stmts[0], &chain) {
		return nil, "its commands are not all joined by &&"
	}
	last := -1
	for i, s := range chain {
		if pushCommand(command[s.Pos().Offset():s.End().Offset()]) {
			last = i
		}
	}
	line := &commitLine{}
	commits := 0
	for _, s := range chain[:last+1] {
		words, ok := literalCommand(s)
		if !ok {
			return nil, "a command before the push has an expansion, a redirection or something else the gate does not replay"
		}
		name, sub, args, ok := gitWords(words)
		switch {
		case !ok:
			return nil, "a command before the push is not one the gate replays: `" + strings.Join(words, " ") + "`"
		case name == "gh":
			if sub != "pr" || len(args) == 0 || args[0] != "create" || commits == 0 {
				return nil, "a command before the push is not one the gate replays: `" + strings.Join(words, " ") + "`"
			}
			line.pushes++
		case sub == "status":
			if slices.ContainsFunc(args, func(a string) bool { return !statusFlag.MatchString(a) }) {
				return nil, "`git status` has options the gate does not know"
			}
		case sub == "add":
			if commits > 0 || !literalAdd(args) {
				return nil, "`git add` there is not before the commit with only -A, -u and literal paths"
			}
			line.adds = append(line.adds, args)
		case sub == "commit":
			commits++
			all, why := readCommitArgs(args)
			if why != "" {
				return nil, why
			}
			line.all = all
		case sub == "push":
			if commits == 0 {
				return nil, "it pushes before it commits"
			}
			refspecs, ok := readHeadPush(args)
			if !ok {
				return nil, "a push there may send something other than HEAD"
			}
			line.refspecs = append(line.refspecs, refspecs...)
			line.pushes++
		default:
			return nil, "a command before the push is not one the gate replays: `" + strings.Join(words, " ") + "`"
		}
	}
	if commits != 1 {
		return nil, "it does not commit exactly once before the push"
	}
	return line, ""
}

// andChain flattens s, a chain of commands joined by &&, into chain, and
// reports whether it is one: no ;, ||, pipe, &, ! or compound command.
func andChain(s *syntax.Stmt, chain *[]*syntax.Stmt) bool {
	if s.Negated || s.Background || s.Coprocess {
		return false
	}
	if b, ok := s.Cmd.(*syntax.BinaryCmd); ok {
		return b.Op == syntax.AndStmt && len(s.Redirs) == 0 && andChain(b.X, chain) && andChain(b.Y, chain)
	}
	*chain = append(*chain, s)
	return true
}

// literalCommand is a simple command's words when the shell will run them
// as written: no assignment, expansion, glob or redirection but 2>&1.
func literalCommand(s *syntax.Stmt) ([]string, bool) {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) > 0 || len(call.Args) == 0 {
		return nil, false
	}
	for _, r := range s.Redirs {
		if r.Op != syntax.DplOut || r.N == nil || r.N.Value != "2" {
			return nil, false
		}
		if w, ok := literalWord(r.Word); !ok || w != "1" {
			return nil, false
		}
	}
	words := make([]string, len(call.Args))
	for i, w := range call.Args {
		if words[i], ok = literalWord(w); !ok {
			return nil, false
		}
	}
	return words, true
}

// literalWord is the text a word gives when it holds only literal text and
// quotes: no expansion, glob, brace, tilde or backslash outside quotes.
func literalWord(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(p.Value, "\\*?[]{}~") {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", false
				}
				text, ok := unescapeDouble(lit.Value)
				if !ok {
					return "", false
				}
				b.WriteString(text)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// unescapeDouble removes the backslashes bash removes inside double quotes,
// those before $, `, " and \. A backslash before a newline is refused.
func unescapeDouble(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '$', '`', '"', '\\':
				i++
			case '\n':
				return "", false
			}
		}
		b.WriteByte(s[i])
	}
	return b.String(), true
}

// gitWords splits a git or gh command into its name, subcommand and the
// subcommand's arguments. A git command may set only safeGitConfig keys
// with -c before its subcommand; any other global option is refused.
func gitWords(words []string) (name, sub string, args []string, ok bool) {
	if len(words) < 2 || words[0] != "git" && words[0] != "gh" {
		return "", "", nil, false
	}
	if words[0] == "gh" {
		return "gh", words[1], words[2:], true
	}
	i := 1
	for ; i < len(words) && strings.HasPrefix(words[i], "-"); i += 2 {
		if words[i] != "-c" || i+1 >= len(words) {
			return "", "", nil, false
		}
		key, _, _ := strings.Cut(words[i+1], "=")
		if !safeGitConfig[strings.ToLower(key)] {
			return "", "", nil, false
		}
	}
	if i >= len(words) {
		return "", "", nil, false
	}
	return "git", words[i], words[i+1:], true
}

// literalAdd reports whether git add arguments stage only what the gate can
// replay: -A, -u and paths with no pathspec magic or glob.
func literalAdd(args []string) bool {
	paths := false
	for _, a := range args {
		switch {
		case !paths && (a == "-A" || a == "--all" || a == "-u" || a == "--update"):
		case !paths && a == "--":
			paths = true
		case !paths && strings.HasPrefix(a, "-"):
			return false
		case a == "" || strings.HasPrefix(a, ":") || strings.ContainsAny(a, "*?[]\\"):
			return false
		}
	}
	return true
}

// readCommitArgs reads git commit's arguments: whether they stage tracked
// changes first (-a), or why the gate cannot predict the commit's tree.
func readCommitArgs(args []string) (all bool, why string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			name, _, glued := strings.Cut(a, "=")
			switch name {
			case "--all":
				all = true
			case "--quiet", "--signoff", "--no-signoff", "--no-verify", "--verbose", "--no-edit", "--no-status", "--status", "--gpg-sign", "--no-gpg-sign":
			case "--message", "--author", "--date", "--cleanup":
				if !glued {
					i++
				}
			default:
				return false, "`git commit " + a + "` is not an option the gate replays"
			}
			continue
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return false, "`git commit` names paths"
		}
		// Bundled short options: -am msg, -qm msg, -m"msg", -S<key>.
	short:
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 'a':
				all = true
			case 'q', 's', 'n', 'v':
			case 'm':
				if j == len(a)-1 {
					i++
				}
				break short
			case 'S':
				break short
			default:
				return false, "`git commit " + a + "` is not an option the gate replays"
			}
		}
	}
	return all, ""
}

// readHeadPush reads git push's arguments as a push of HEAD: no refspec, as
// a push on its own is judged on HEAD, or HEAD or a branch name with an
// optional destination, checked against HEAD by predictCommitTree. It gives
// the refspecs named.
func readHeadPush(args []string) ([]string, bool) {
	var positional []string
	for _, a := range args {
		switch a {
		case "-u", "--set-upstream", "-q", "--quiet", "-v", "--verbose", "--force-with-lease", "--no-verify":
			continue
		}
		if strings.HasPrefix(a, "-") {
			return nil, false
		}
		positional = append(positional, a)
	}
	switch len(positional) {
	case 0, 1:
		return nil, true
	case 2:
		src, dst, _ := strings.Cut(positional[1], ":")
		if src == "" || strings.HasPrefix(src, "+") || strings.ContainsAny(src+dst, "*^~") {
			return nil, false
		}
		return []string{src}, true
	}
	return nil, false
}

// predictCommitTree is the checkout the line commits in and the tree its
// commit will create, or why the gate cannot tell.
func predictCommitTree(cwd string, line *commitLine, roots []string) (string, string, error) {
	root, err := gitx.Toplevel(cwd)
	if err != nil {
		return "", "", errors.New("the gate cannot find the checkout it commits in")
	}
	for _, r := range roots {
		if top, err := gitx.Toplevel(r); err != nil || top != root {
			return "", "", errors.New("it pushes from another checkout than it commits in")
		}
	}
	gitPath := func(name string) (string, error) {
		p, err := gitx.Run(root, "rev-parse", "--git-path", name)
		if err == nil && !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		return p, err
	}
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		p, err := gitPath(name)
		if err != nil {
			return "", "", err
		}
		if _, err := os.Lstat(p); err == nil {
			return "", "", errors.New("a merge, cherry-pick, revert or rebase is in progress")
		}
	}
	hooks, err := gitPath("hooks")
	if err != nil {
		return "", "", err
	}
	for _, name := range commitHooks {
		if _, err := os.Lstat(filepath.Join(hooks, name)); err == nil {
			return "", "", fmt.Errorf("the repository has a %s hook, which may change what the commit holds after the gate has judged the line", name)
		}
	}
	// A pre-push hook cannot change what its own push sends, but it can
	// commit or move the branch before a later push on the line.
	if line.pushes > 1 {
		if _, err := os.Lstat(filepath.Join(hooks, "pre-push")); err == nil {
			return "", "", errors.New("the repository has a pre-push hook, which may move HEAD before the line's next push")
		}
	}
	if out, _ := gitx.Run(root, "config", "--get-regexp", `^hook\.`); out != "" {
		return "", "", errors.New("git config sets hooks, which may change what the commit holds after the gate has judged the line")
	}
	// Staging runs a file's clean filter, and a filter that gives other
	// bytes the next time (a timestamp, say) would make the line commit
	// another tree than the replay's. A plain commit stages nothing.
	if len(line.adds) > 0 || line.all {
		if path, err := filteredChange(root); err != nil {
			return "", "", err
		} else if path != "" {
			return "", "", fmt.Errorf("%s has a filter attribute, and the gate cannot tell its clean filter gives the same bytes when the line stages it again", path)
		}
	}
	if len(line.refspecs) > 0 {
		branch := gitx.CurrentBranch(root)
		for _, src := range line.refspecs {
			if src != "HEAD" && src != "@" && (branch == "" || src != branch && src != "refs/heads/"+branch) {
				return "", "", fmt.Errorf("the push sends %s, not HEAD", src)
			}
		}
	}

	env, cleanup, err := gitx.ScratchObjectsEnv(root)
	if err != nil {
		return "", "", err
	}
	defer cleanup()
	dir, err := os.MkdirTemp("", "slopcop-commit-index-")
	if err != nil {
		return "", "", fmt.Errorf("create temporary index: %w", err)
	}
	defer os.RemoveAll(dir)
	index, err := gitPath("index")
	if err != nil {
		return "", "", err
	}
	scratch := filepath.Join(dir, "index")
	if err := copyIndex(index, scratch); err != nil {
		return "", "", err
	}
	env = gitx.WithEnv(env, "GIT_INDEX_FILE", scratch)
	// Each git add runs where the line runs it, so its paths and -A read
	// the same files.
	for _, args := range line.adds {
		if _, err := gitx.RunBytes(cwd, env, append([]string{"add"}, args...)...); err != nil {
			return "", "", fmt.Errorf("replaying it failed: %v", err)
		}
	}
	if line.all {
		// commit -a stages every tracked change in the checkout.
		if _, err := gitx.RunBytes(root, env, "add", "-u", "--", ":/"); err != nil {
			return "", "", fmt.Errorf("replaying it failed: %v", err)
		}
	}
	out, err := gitx.RunBytes(root, env, "write-tree")
	if err != nil {
		return "", "", fmt.Errorf("the index cannot be written as a tree: %v", err)
	}
	return root, strings.TrimSpace(string(out)), nil
}

// copyIndex copies the index at from to to, keeping its modification time:
// git reads an entry whose file changed in the same second the index was
// written as possibly changed (racily clean) by comparing with that time, so
// a copy written later would hide such a change. The time is taken before the
// read, so a write in between leaves it older, which only makes git check
// more files. A missing index, as before the first add, is left missing.
func copyIndex(from, to string) error {
	info, err := os.Stat(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the index: %w", err)
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("read the index: %w", err)
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		return fmt.Errorf("copy the index: %w", err)
	}
	if err := os.Chtimes(to, info.ModTime(), info.ModTime()); err != nil {
		return fmt.Errorf("copy the index: %w", err)
	}
	return nil
}

// filteredChange is a file the line may stage, one changed in the working
// tree or not yet tracked, that has a filter attribute, or "" when none
// has. A filter configured for files the line leaves alone, such as
// git-lfs installed for every repository, does not count.
func filteredChange(root string) (string, error) {
	paths, err := gitx.RunBytes(root, nil, "ls-files", "-z", "-m", "-o", "--exclude-standard")
	if err != nil || len(paths) == 0 {
		return "", err
	}
	out, err := gitx.RunInput(root, nil, paths, "check-attr", "-z", "--stdin", "filter")
	if err != nil {
		return "", err
	}
	// Each answer is path, attribute and value, each ended by a NUL.
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		if value := fields[i+2]; value != "unspecified" && value != "unset" {
			return fields[i], nil
		}
	}
	return "", nil
}
