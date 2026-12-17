package cli

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// pushIn finds a push where a command's own words spell git push or gh pr
// create, or where code the line runs does. The pushes read here say it
// another way, in forms an agent may plausibly write:
//
//   - git pushes under another subcommand: git subtree push, git lfs push, or
//     an alias the same line sets (git config alias.p push && git p);
//   - the subcommand is an expansion that names a push, or follows one that
//     holds only options: git ${ACTION:-push}, git $(echo push), git $O push;
//   - the command's name is an expansion that may be git: G=git; $G push,
//     "$(which git)" push;
//   - xargs or parallel hands git its subcommand: echo push | xargs git;
//   - the line writes a push into a git hook and then runs git or gh, which
//     may run the hook.
//
// It stays a prompt guard, with known limits. An alias or a hook set by an
// earlier command line, or in a configuration file, is not read. Neither is a
// hook the line copies or links into place, or writes from an interpreter. A
// variable's value is read from the line's own assignments and the hook's
// environment, as text.

// indirect is what a command line says that decides whether a command on it
// pushes without spelling it.
type indirect struct {
	// src is the line.
	src string
	// values are the values the line assigns each variable, as written.
	values map[string][]string
	// aliases are the git aliases the line sets to a push, in lower case,
	// and where each pushes from.
	aliases map[string]pushPlace
	// hookEnd is where the first command's own words end that writes text
	// naming a push to a git hook, or -1. A command inside it, such as the
	// substitution that names the hook's directory, runs before the write;
	// one after it, on the line that opens its heredoc too, runs after.
	hookEnd int
	// hookBodies are where that command's heredoc bodies start and end. A
	// substitution in an unquoted one runs before the write as well.
	hookBodies [][2]int
}

// pushPlace is where a git command that pushes runs its push.
type pushPlace int

const (
	// pushNone is no push.
	pushNone pushPlace = iota
	// pushHere is the repository the command's own -C and --git-dir name.
	pushHere
	// pushAnywhere is a repository this cannot read: shell code in an alias
	// (!git -C other push) or options in an expansion may name another.
	pushAnywhere
)

var (
	// pushWord matches the word push, as a subcommand an expansion gives
	// would read: ${ACTION:-push}, $(echo push).
	pushWord = regexp.MustCompile(`\bpush\b`)
	// gitProgram matches git as a program's name: git, /usr/bin/git, which git,
	// and the default in ${GIT:-git}. Not .git, git-lfs or legit.
	gitProgram = regexp.MustCompile(`(?:^|[^\w.-]|:-)git(?:$|[^\w.-])`)
	// plainName matches a command name with no expansion left in it.
	plainName = regexp.MustCompile(`^[\w.+-]+$`)
	// expansionName matches the variable a $NAME or ${NAME...} expansion
	// reads, and plainExpansionWord a word that is one such expansion alone.
	expansionName      = regexp.MustCompile(`\$\{?([A-Za-z_]\w*)`)
	plainExpansionWord = regexp.MustCompile(`^\$(?:[A-Za-z_]\w*|\{[A-Za-z_]\w*\})$`)
	// optionInText matches an option among the words an expansion holds.
	optionInText = regexp.MustCompile(`(?:^|\s)-\w`)
	// aliasKey matches the configuration key of a git alias.
	aliasKey = regexp.MustCompile(`(?i)^alias\.([^=]+)$`)
	// hookDir matches a file in a directory git or a hook manager runs hooks
	// from: .git/hooks, .husky, .githooks.
	hookDir = regexp.MustCompile(`(?:^|/)(?:\.git/(?:.*/)?hooks|\.husky|\.githooks)/[^/]+$`)
)

// declKeywords are the builtins whose arguments are assignments.
var declKeywords = map[string]bool{"export": true, "declare": true, "typeset": true, "local": true, "readonly": true}

// gitHooks are the hooks git runs on this side of a push.
var gitHooks = map[string]bool{
	"applypatch-msg": true, "pre-applypatch": true, "post-applypatch": true, "pre-commit": true,
	"pre-merge-commit": true, "prepare-commit-msg": true, "commit-msg": true, "post-commit": true,
	"pre-rebase": true, "post-checkout": true, "post-merge": true, "pre-push": true, "pre-auto-gc": true,
	"post-rewrite": true, "reference-transaction": true, "post-index-change": true,
	"sendemail-validate": true, "fsmonitor-watchman": true,
}

// configReads are git config's options that make it read, list, edit or
// remove settings instead of setting one. Its verbs that do (get, unset,
// list) are plain words, as a key is.
var configReads = map[string]bool{
	"--get": true, "--get-all": true, "--get-regexp": true, "--get-urlmatch": true, "--get-color": true,
	"--get-colorbool": true, "--unset": true, "--unset-all": true, "--list": true, "-l": true,
	"--edit": true, "-e": true, "--rename-section": true, "--remove-section": true,
}

// configValueOptions are git config's options that take the next word as
// their value.
var configValueOptions = map[string]bool{"-f": true, "--file": true, "--blob": true, "--type": true, "--default": true, "--comment": true}

// subtreeValueOptions are git subtree's options that take the next word as
// their value.
var subtreeValueOptions = map[string]bool{
	"-P": true, "--prefix": true, "-m": true, "--message": true, "-b": true, "--branch": true,
	"--annotate": true, "--onto": true,
}

// newIndirect reads a command line's commands for what its pushes may hang
// on: the variables it assigns, the git aliases it sets and the hooks it
// writes.
func newIndirect(src string, cmds []*shellCmd) *indirect {
	in := &indirect{src: src, values: map[string][]string{}, aliases: map[string]pushPlace{}, hookEnd: -1}
	hookAt := -1
	for _, cmd := range cmds {
		assigns := cmd.assigns
		if len(cmd.words) > 0 && declKeywords[cmd.words[0]] {
			assigns = cmd.words[1:]
		}
		for _, a := range assigns {
			if name, value, ok := strings.Cut(a, "="); ok {
				name, _, _ = strings.Cut(name, "[")
				in.values[name] = append(in.values[name], value)
			}
		}
		if in.writesPushHook(cmd) && (hookAt < 0 || cmd.at < hookAt) {
			hookAt, in.hookEnd, in.hookBodies = cmd.at, cmd.end, cmd.heredocSpans
		}
	}
	// An alias may name another the line sets, so they are read until none
	// of them changes.
	set := in.aliasesSet(cmds)
	for range set {
		for _, alias := range set {
			in.aliases[alias.name] = max(in.aliases[alias.name], in.aliasPlace(alias))
		}
	}
	return in
}

// pushes reports whether a command pushes in a form pushIn's patterns do not
// read.
func (in *indirect) pushes(cmd *shellCmd) bool {
	place, _ := in.gitPush(cmd)
	return place != pushNone || in.runsPush(cmd)
}

// gitPush is where a command named git pushes from, and which of its
// arguments is the subcommand: a plain push, or one under another subcommand,
// an alias or an expansion (see argsPush).
func (in *indirect) gitPush(cmd *shellCmd) (pushPlace, int) {
	if len(cmd.words) == 0 || cmd.dyn[0] || cmd.name() != "git" {
		return pushNone, 0
	}
	return in.argsPush(cmd.args())
}

// runsPush reports whether a command may push from a repository its words do
// not name: its name is an expansion that may be git, it is a wrapper that
// runs git with a subcommand that pushes or that xargs or parallel reads
// from stdin, it is git with an alias or options this cannot read, or it is a
// git or gh command after the line wrote a push into a hook.
func (in *indirect) runsPush(cmd *shellCmd) bool {
	if len(cmd.words) == 0 {
		return false
	}
	name := cmd.name()
	switch {
	case cmd.dyn[0]:
		return in.expandedGitPushes(cmd)
	case wrappers[name]:
		j := slices.IndexFunc(cmd.words[1:], func(w string) bool { return path.Base(filepath.ToSlash(w)) == "git" })
		if j < 0 {
			return false
		}
		args := argv{vals: cmd.words[j+2:], dyn: cmd.dyn[j+2:]}
		if place, _ := in.argsPush(args); place != pushNone {
			return true
		}
		// xargs git, xargs -I{} git {} origin: the subcommand is a word of
		// stdin, which the line names if it is a push.
		i, ok := gitSubcommand(args)
		fed := ok && (i == len(args.vals) || strings.Contains(args.vals[i], "{}"))
		return (name == "xargs" || name == "parallel") && fed && pushWord.MatchString(in.src)
	case name == "git" || name == "gh":
		if place, _ := in.gitPush(cmd); place == pushAnywhere {
			return true
		}
		return in.hookEnd >= 0 && cmd.at >= in.hookEnd && !slices.ContainsFunc(in.hookBodies, func(body [2]int) bool {
			return body[0] <= cmd.at && cmd.at < body[1]
		})
	}
	return false
}

// expandedGitPushes reports whether a command whose name is an expansion may
// be git with arguments that push: G=git; $G push, "$(which git)" push,
// ${GIT:-git} push. A path whose last part is a plain name is that program
// ("$(git rev-parse --show-toplevel)/tools/release" push), not git.
func (in *indirect) expandedGitPushes(cmd *shellCmd) bool {
	base := path.Base(filepath.ToSlash(cmd.words[0]))
	if plainName.MatchString(base) {
		return false
	}
	args := cmd.args()
	for _, text := range in.texts(base) {
		at := gitProgram.FindStringIndex(text)
		if at == nil {
			continue
		}
		with := args
		if !strings.ContainsAny(text, "$`(){}") {
			// A value's own words after git come first: G="git -C ."; $G push.
			_, rest, _ := strings.Cut(text[at[0]:], "git")
			extra := strings.Fields(rest)
			with = argv{vals: append(extra, args.vals...), dyn: append(make([]bool, len(extra)), args.dyn...)}
		}
		if place, _ := in.argsPush(with); place != pushNone {
			return true
		}
	}
	return false
}

// argsPush is where git's arguments push from, and which of them is the
// subcommand: past its global options, and any expansion that holds only
// options, the subcommand is push, an expansion that names push, subtree or
// lfs with push, or an alias the line sets to one of these. It is pushNone
// when they do not push.
func (in *indirect) argsPush(args argv) (pushPlace, int) {
	place, i := pushHere, 0
	for ; i < len(args.vals); i++ {
		a := args.vals[i]
		if !strings.HasPrefix(a, "-") {
			if !args.dyn[i] || !in.onlyOptions(a) {
				break
			}
			// The options an expansion holds may be -C or --git-dir.
			place = pushAnywhere
			continue
		}
		if gitValueOptions[a] {
			i++
		}
	}
	if i >= len(args.vals) {
		return pushNone, 0
	}
	sub, rest := bare(args.vals[i]), args.sub(i+1, len(args.vals))
	pushes := false
	switch {
	case args.dyn[i]:
		texts := in.texts(sub)
		pushes = slices.ContainsFunc(texts, pushWord.MatchString)
		if slices.ContainsFunc(texts, optionInText.MatchString) {
			// $(echo -C other push): options with the subcommand.
			place = pushAnywhere
		}
	case sub == "push":
		pushes = true
	case sub == "subtree":
		pushes = in.verbIsPush(rest, subtreeValueOptions)
	case sub == "lfs":
		pushes = in.verbIsPush(rest, nil)
	default:
		alias := in.aliases[strings.ToLower(sub)]
		pushes, place = alias != pushNone, max(place, alias)
	}
	if !pushes {
		return pushNone, 0
	}
	return place, i
}

// verbIsPush reports whether the first word past a subcommand's options is
// push, or an expansion that names it. valued are the options that take the
// next word as their value.
func (in *indirect) verbIsPush(args argv, valued map[string]bool) bool {
	for i := 0; i < len(args.vals); i++ {
		a := args.vals[i]
		switch {
		case args.dyn[i]:
			return in.holds(a, pushWord)
		case valued[a]:
			i++
		case !strings.HasPrefix(a, "-"):
			return bare(a) == "push"
		}
	}
	return false
}

// texts are what a word may hold once the shell expands it: the word as
// written, and the values of the variables it names, as the line assigns them
// or the environment holds them, with the variables those name in turn.
func (in *indirect) texts(word string) []string {
	const most = 64
	texts, seen := []string{word}, map[string]bool{}
	for at := 0; at < len(texts) && len(texts) < most; at++ {
		for _, m := range expansionName.FindAllStringSubmatch(texts[at], -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				texts = append(texts, in.valuesOf(m[1])...)
			}
		}
	}
	return texts
}

// valuesOf are the values a variable may hold: those the line assigns it, and
// the one the hook inherits.
func (in *indirect) valuesOf(name string) []string {
	values := slices.Clone(in.values[name])
	if v, ok := os.LookupEnv(name); ok {
		values = append(values, v)
	}
	return values
}

// holds reports whether a word may hold text that pattern matches.
func (in *indirect) holds(word string, pattern *regexp.Regexp) bool {
	return slices.ContainsFunc(in.texts(word), pattern.MatchString)
}

// onlyOptions reports whether a word is one variable's expansion that holds
// nothing or only options, so git's subcommand comes after it: O=--no-pager;
// git $O push. A variable the line does not set and the hook does not
// inherit expands to nothing.
func (in *indirect) onlyOptions(word string) bool {
	if !plainExpansionWord.MatchString(word) {
		return false
	}
	name := strings.Trim(word, "${}")
	return !slices.ContainsFunc(in.valuesOf(name), func(v string) bool {
		return v != "" && !strings.HasPrefix(v, "-")
	})
}

// gitAlias is a git alias a command line sets.
type gitAlias struct {
	name, value string
	// dyn says the value holds an expansion.
	dyn bool
}

// aliasesSet are the git aliases a line's git commands set: git config
// alias.p push, with config's options or its set verb before the key, and
// git -c alias.p=push.
func (in *indirect) aliasesSet(cmds []*shellCmd) []gitAlias {
	var set []gitAlias
	for _, cmd := range cmds {
		if cmd.name() != "git" {
			continue
		}
		args := cmd.args()
		// Among git's global options: -c alias.p=push, or -calias.p=push.
		for i := 0; i < len(args.vals) && strings.HasPrefix(args.vals[i], "-"); i++ {
			a := args.vals[i]
			setting := strings.TrimPrefix(a, "-c")
			switch {
			case a == "-c" && i+1 < len(args.vals):
				i++
				setting = args.vals[i]
			case gitValueOptions[a]:
				i++
				continue
			case strings.HasPrefix(a, "--") || setting == a:
				continue
			}
			key, value, ok := strings.Cut(setting, "=")
			if m := aliasKey.FindStringSubmatch(key); ok && m != nil {
				set = append(set, gitAlias{name: strings.ToLower(m[1]), value: value, dyn: args.dyn[i]})
			}
		}
		i, ok := gitSubcommand(args)
		if !ok || i >= len(args.vals) || args.vals[i] != "config" {
			continue
		}
		// git config [options] [set] alias.p push. A command that reads,
		// lists or removes (--get alias.p push, where push is a pattern for
		// the value) sets nothing.
		for k := i + 1; k+1 < len(args.vals); k++ {
			a := args.vals[k]
			if configReads[a] || !strings.HasPrefix(a, "-") && a != "set" {
				if m := aliasKey.FindStringSubmatch(a); m != nil && !args.dyn[k] {
					set = append(set, gitAlias{name: strings.ToLower(m[1]), value: args.vals[k+1], dyn: args.dyn[k+1]})
				}
				break
			}
			if configValueOptions[a] {
				k++
			}
		}
	}
	return set
}

// aliasPlace is where an alias's value pushes from, or pushNone: git
// arguments that push do so where the command using the alias says. Shell
// code (!git -C other push), an expansion that names push, and arguments
// that start with an option may push from anywhere.
func (in *indirect) aliasPlace(alias gitAlias) pushPlace {
	if alias.dyn || strings.HasPrefix(alias.value, "!") {
		if in.holds(alias.value, pushWord) {
			return pushAnywhere
		}
		return pushNone
	}
	words := strings.Fields(alias.value)
	place, _ := in.argsPush(argv{vals: words, dyn: make([]bool, len(words))})
	if place != pushNone && strings.HasPrefix(words[0], "-") {
		return pushAnywhere
	}
	return place
}

// writesPushHook reports whether a command writes text that names a push to
// a git hook: a redirection to one (cat > .git/hooks/pre-commit <<EOF), or
// tee with one. The text is the command's own words and heredocs, or what a
// pipe carries on a line that names a push.
func (in *indirect) writesPushHook(cmd *shellCmd) bool {
	files := cmd.outs
	if cmd.name() == "tee" {
		files = append(slices.Clone(files), cmd.args().vals...)
	}
	if !slices.ContainsFunc(files, hookFile) {
		return false
	}
	return namesPush(cmd.raw+"\n"+cmd.stdin()) || (cmd.pipe || cmd.heredocExpands) && pipedPush.MatchString(in.src)
}

// hookFile reports whether a path names a git hook: a file in .git/hooks,
// .husky or .githooks, or one with a hook's name in a directory an expansion
// gives ("$(git rev-parse --git-path hooks)/pre-commit").
func hookFile(file string) bool {
	file = filepath.ToSlash(file)
	return hookDir.MatchString(file) || strings.ContainsAny(file, "$`") && gitHooks[path.Base(file)]
}
