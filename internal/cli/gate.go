package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/spf13/cobra"
	"mvdan.cc/sh/v3/syntax"
)

// shellWord is one shell word: quoted parts, backslash escapes such as
// `my\ repo`, and plain characters, run together.
const shellWord = `(?:"[^"]*"|'[^']*'|\\.|[^\s"'\\])+`

// gitPush matches git whose subcommand is push, allowing git's global options
// before it: -C dir and -c key=value, the long options that take a separate
// value, flags such as --no-pager or --git-dir=dir, and -p, -P, -v and -h. Any other word before
// push is a different subcommand (git commit -m "push", git stash push).
var gitPush = regexp.MustCompile(`\bgit(?:\s+(?:-[Cc]\s+` + shellWord + `|--(?:git-dir|work-tree|namespace|config-env)\s+` + shellWord + `|--[-\w]+(?:=` + shellWord + `)?|-[pPvh]))*\s+push(?:\s|$)`)

// ghPRCreate matches gh pr create.
var ghPRCreate = regexp.MustCompile(`\bgh\b[^\n;&|]*\bpr\s+create\b`)

// pushCommand recognizes the git push and gh pr create forms that checkpoint
// guarded, in any command of a chained command line. It is deliberately
// conservative: this is a prompt guard, not a security boundary, so an
// unquoted `echo git push` still counts. Text the shell does not run as a
// command does not: a quoted argument (git commit -m "git push", a sed
// script), a heredoc body that is only data, a comment. Code the line runs
// does: bash -c and eval code, a heredoc fed to a shell, a command
// substitution, a pipe into a shell, and interpreter code that spawns a
// process and names git push. So does text a command writes to a file that
// another command on the line may run (see scanCarried).
func pushCommand(command string) bool {
	return pushIn(command, 0)
}

// namesPush reports whether text names a push anywhere, quoted or not.
func namesPush(text string) bool {
	return gitPush.MatchString(text) || ghPRCreate.MatchString(text) || pipedPush.MatchString(text)
}

// pushIn is pushCommand for a command line or code a shell in one runs.
func pushIn(command string, depth int) bool {
	return pushScan(command, depth, true)
}

// pushScan is pushIn. Without carried, it leaves out the pushes found only
// in text one command writes to a file and another may run, so that the gate
// can say that is why it read a line as a push (see carriedHint).
func pushScan(command string, depth int, carried bool) bool {
	if depth > 8 {
		return namesPush(command)
	}
	cmds, err := parseShell(command, false)
	if err != nil && namesPush(command) {
		// A line the parser cannot read is matched whole, and the
		// statements before its error, which the shell runs, are judged
		// below.
		return true
	}
	// quiet says every command so far only reads its words as text: an
	// inert command, or interpreter code that starts no process. Quoted
	// text is skipped only on a quiet line; anywhere else a command could
	// run what another one wrote, so the line is read for where the text
	// that names a push goes.
	quiet := true
	// reach reports whether such text may reach a command that could run
	// it: sink, or any command that is not quiet.
	var scan *carriedScan
	reach := func(sink *shellCmd) bool {
		if !carried {
			return false
		}
		if scan == nil {
			scan = scanCarried(command)
		}
		_, ok := scan.reaches(sink)
		return ok
	}
	// assigned says the line sets a variable on its own, and unread that the
	// subcommand of a git or gh command is in an expansion, which that
	// variable may make a push: O=--no-pager; git $O push.
	assigned, unread := false, false
	said := newIndirect(command, cmds)
	for _, cmd := range cmds {
		body := cmd.stdin()
		// A heredoc whose end is unclear may hide a push.
		if cmd.unsure && (gitPush.MatchString(body) || ghPRCreate.MatchString(body)) {
			return true
		}
		// A push its own words do not spell: git subtree push, $G push.
		if said.pushes(cmd) {
			return true
		}
		// Quoted text and a heredoc of data are skipped only for commands
		// known not to run their arguments; any other command is matched
		// on its whole text, as make ARGS="git push" may run it. A code
		// runner's heredoc or here-string is left to pushRuns, as is an
		// interpreter's quoted code, which pushes only if it starts a
		// process, unless the environment or an option loads other code.
		inert := inertCommand(cmd)
		plain := plainInterpreter(cmd)
		text := cmd.masked
		switch {
		case inert, plain:
		case runsCode(cmd.runner()):
			text = cmd.raw
		default:
			text = cmd.raw + "\n" + body
		}
		if gitPush.MatchString(text) || ghPRCreate.MatchString(text) || quotedPush(cmd) ||
			pushRuns(cmd, body, command, depth, carried, reach) {
			return true
		}
		// A command that may run what a pipe carries (sed -n e, awk)
		// sees the line as a text match does.
		if cmd.pipe && !inert && pipedPush.MatchString(command) {
			return true
		}
		quiet = quiet && quietCommand(cmd, body)
		assigned = assigned || len(cmd.words) == 0 && len(cmd.assigns) > 0
		unread = unread || unreadSubcommand(cmd)
	}
	if !pipedPush.MatchString(command) {
		return false
	}
	return assigned && unread || !quiet && reach(nil)
}

// quietCommand reports whether a command only reads its words and stdin as
// text: an inert command, a builtin that changes no file a later command could
// run, an assignment alone, or interpreter code that starts no process. Any
// other command may run a file the line wrote: printf ... > x; chmod +x x; ./x.
func quietCommand(cmd *shellCmd, body string) bool {
	if inertCommand(cmd) {
		return true
	}
	if len(cmd.words) == 0 {
		// An assignment alone runs nothing. But a later command may run a
		// value that names a push (git rebase --exec "$x"), and the shell
		// or a program may read a command from the variable.
		return !slices.ContainsFunc(cmd.assigns, func(a string) bool { return namesPush(a) || steersCommands(a) })
	}
	name := cmd.name()
	return !cmd.byUnknownPath() &&
		(quietBuiltins[name] || (plainInterpreter(cmd) || interpreter(name) && !editInterpreter(name) && !preloadsCode(name, cmd.args().vals)) && !interpreterSpawns(name, interpreterText(cmd, body)))
}

// toolVariable matches the variables that name a program to run, where to
// find one or options for one: PATH, GIT_PAGER, VISUAL, NODE_OPTIONS.
var toolVariable = regexp.MustCompile(`^(?:PATH|IFS|SHELL|VISUAL|BROWSER|LESSOPEN|LESSCLOSE|NODE_OPTIONS|PERL5OPT|RUBYOPT|PYTHONSTARTUP)$|^(?:GIT|GH|SSH|LD|DYLD)_|(?:EDITOR|PAGER)$`)

// steersCommands reports whether an assignment, NAME=value, may change what
// later commands on the line run: one to a variable the shell or a program
// takes a command from, or to one already in the environment, which every
// program the line runs then gets.
func steersCommands(assign string) bool {
	name, _, _ := strings.Cut(assign, "=")
	name, _, _ = strings.Cut(name, "[")
	_, inherited := os.LookupEnv(name)
	return inherited || codeVariables[name] || toolVariable.MatchString(name)
}

// unreadSubcommand reports whether a git or gh command's subcommand, or an
// option before it, holds an expansion, so it may be any subcommand.
func unreadSubcommand(cmd *shellCmd) bool {
	args := cmd.args()
	switch cmd.name() {
	case "git":
		_, ok := gitSubcommand(args)
		return !ok
	case "gh":
		return slices.Contains(args.dyn[:min(2, len(args.dyn))], true)
	}
	return false
}

// interpreterText is the text an interpreter's code is matched in: the
// command as written, its stdin and its -c or -e code as the shell gives it,
// with $'...' escapes decoded.
func interpreterText(cmd *shellCmd, body string) string {
	code, _, _, _, _ := codeArgs(cmd.args(), interpreterCodeOption(cmd.name()), interpreterValueShort(cmd.name()), interpreterValueLong, true)
	return cmd.raw + "\n" + body + "\n" + code
}

// interactiveArgs reports whether an interpreter's options read stdin as
// code after its -c code or script: python -i, node -i or --interactive.
func interactiveArgs(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return a == "--interactive" || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "i")
	})
}

// interpreterStartupVar names the variable whose options an interpreter reads,
// which may preload code (NODE_OPTIONS=--require ./x.js).
var interpreterStartupVar = map[string]string{"node": "NODE_OPTIONS", "perl": "PERL5OPT", "ruby": "RUBYOPT"}

// editInterpreter reports whether an interpreter is one whose code the gate
// reads for a process call: Python or Node, which edit scripts use. Perl and
// Ruby start processes in too many forms (backticks, open with a pipe), so
// their code is matched as text.
func editInterpreter(name string) bool {
	return interpreter(name) && (strings.HasPrefix(name, "python") || name == "node")
}

// plainInterpreter reports whether a command is an interpreter whose code the
// line shows whole: no option or startup variable, set on the command or
// inherited, loads other code, and no word or heredoc holds an expansion
// ("$code", "$1").
func plainInterpreter(cmd *shellCmd) bool {
	_, _, inline, script, _ := codeArgs(cmd.args(), interpreterCodeOption(cmd.name()), interpreterValueShort(cmd.name()), interpreterValueLong, true)
	if (!inline && !script || interactiveArgs(cmd.args().vals)) && (len(cmd.heredocs)+len(cmd.hereStrings) == 0 || cmd.pipe || cmd.stdinFile) {
		// Code from stdin that is no heredoc or here-string the line
		// shows: a pipe, or a file (python3 - < tools/x.py), read as
		// code, or after -c code with -i.
		return false
	}
	if slices.ContainsFunc(cmd.hereStrings, func(h string) bool { return strings.ContainsAny(h, "$`") }) {
		// <<< "$code": code the shell fills in.
		return false
	}
	return editInterpreter(cmd.name()) && !preloadsCode(cmd.name(), cmd.args().vals) &&
		os.Getenv(interpreterStartupVar[cmd.name()]) == "" &&
		!slices.Contains(cmd.dyn, true) && !cmd.heredocExpands && !cmd.unsure &&
		!slices.ContainsFunc(cmd.assigns, func(a string) bool {
			name, _, _ := strings.Cut(a, "=")
			return slices.Contains(startupVars, name)
		})
}

// quotedPush reports whether a git or gh command pushes once the shell
// removes its quotes: git "push" origin HEAD, gh "pr" create.
func quotedPush(cmd *shellCmd) bool {
	return pushWords(cmd.name(), cmd.args().vals)
}

// pushWords reports whether a command's name and unquoted arguments push.
func pushWords(name string, args []string) bool {
	switch name {
	case "git":
		i := 0
		for i < len(args) && strings.HasPrefix(args[i], "-") {
			if gitValueOptions[args[i]] {
				i++
			}
			i++
		}
		return i < len(args) && bare(args[i]) == "push"
	case "gh":
		return len(args) >= 2 && bare(args[0]) == "pr" && bare(args[1]) == "create"
	}
	return false
}

// bare is a word without backslashes. On Windows the readers keep a
// backslash before an ordinary character, as a path separator, but bash
// removes it: git pu\sh is a push.
func bare(word string) string {
	if !backslashSeparates {
		return word
	}
	return strings.ReplaceAll(word, `\`, "")
}

// quietBuiltins change no file a later command could run. rm only removes
// one, as an edit script's cleanup does.
var quietBuiltins = map[string]bool{"cd": true, "pushd": true, "popd": true, "true": true, "false": true, "test": true, "[": true, "pwd": true, "rm": true}

// inertCommands never run their arguments or stdin as code, so a push in
// their quoted arguments or heredoc is only text.
var inertCommands = map[string]bool{"git": true, "gh": true, "echo": true, "printf": true}

// inertCommand reports whether a command only reads its arguments as text
// or paths: git, gh, echo, printf, the search tools and readers, and sed
// with no script that runs a command.
func inertCommand(cmd *shellCmd) bool {
	if len(cmd.assigns) > 0 || len(cmd.words) == 0 || cmd.dyn[0] || cmd.byUnknownPath() {
		// GIT_EDITOR='...' git commit runs the editor as shell code, and
		// ./cat may be a script the line wrote.
		return false
	}
	name, args := cmd.name(), cmd.args().vals
	switch {
	case name == "git":
		// A -c setting can run shell code: an alias, core.editor,
		// core.sshCommand.
		return !gitRunsArgument(cmd.args()) && !slices.ContainsFunc(args, func(a string) bool {
			return a == "-c" || strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--") || strings.HasPrefix(a, "!")
		})
	case inertCommands[name], searchCommands[name], readCommands[name]:
		return true
	case name == "sed":
		if len(optionValues(args, "f", "--file")) > 0 {
			return false
		}
		for i := range patternArgs(args, "e", "--expression") {
			if sedRuns(sedScript(args[i])) {
				return false
			}
		}
		return true
	}
	return false
}

// expandedOption matches a word that may be a long option with a value, whose
// name holds an expansion: $o=value, --open-files-in-$o=value.
var expandedOption = regexp.MustCompile(`^(?:-[\w-]*)?\$[^\s=]*=`)

// gitRunsArgument reports whether a git command runs one of its arguments as
// a command: git rebase --exec, git bisect run, git submodule foreach, git
// for-each-repo, git filter-branch, git difftool --extcmd, git grep -O, and
// --upload-pack or --receive-pack, with their other names: --exec for
// ls-remote, archive, fetch-pack, send-pack and push, and -u for clone.
func gitRunsArgument(args argv) bool {
	i, ok := gitSubcommand(args)
	if !ok || i == len(args.vals) {
		return false
	}
	named := func(words ...string) bool {
		return slices.ContainsFunc(args.vals[i+1:], func(a string) bool {
			return slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(a, w) })
		})
	}
	// An expansion may be the option or word that runs one: git rebase $o.
	has := func(words ...string) bool {
		return slices.Contains(args.dyn[i+1:], true) || named(words...)
	}
	// --upload-pack (fetch, clone, ls-remote) names the program run at the
	// other end, which for a local path is this machine. An option whose name
	// holds an expansion may be any of these: "$o=git push".
	if named("--upload-pack", "--receive-pack") || slices.ContainsFunc(args.vals[i+1:], func(a string) bool {
		return expandedOption.MatchString(a) && namesPush(a)
	}) {
		return true
	}
	switch args.vals[i] {
	case "grep":
		// Its expansions are paths and patterns far more often than -O.
		return named("-O", "--open-files-in-pager")
	case "ls-remote", "archive", "fetch-pack", "send-pack", "push":
		// --exec is the same option under another name. It is read only
		// here, and as the option itself: git commit -m "--exec: ..." names
		// it in a message.
		return slices.ContainsFunc(args.vals[i+1:], func(a string) bool {
			return a == "--exec" || strings.HasPrefix(a, "--exec=")
		})
	case "clone":
		// -u is clone's short --upload-pack.
		return named("-u")
	case "rebase":
		return has("-x", "--exec")
	case "difftool":
		return has("-x", "--extcmd")
	case "bisect":
		return has("run")
	case "submodule":
		return has("foreach")
	case "filter-branch", "for-each-repo":
		return true
	}
	return false
}

// runner is the name of the command that runs the code: the command's own,
// or for a wrapper such as sudo or env, the shell, interpreter or eval it
// runs, if any.
func (c *shellCmd) runner() string {
	name := c.name()
	if !wrappers[name] {
		return name
	}
	for _, w := range c.words[1:] {
		w = path.Base(filepath.ToSlash(w))
		if w == "eval" || shells[w] || interpreter(w) {
			return w
		}
	}
	return name
}

// pushRuns reports whether one command runs code that pushes: a shell's -c
// code, heredoc or eval arguments, a shell reading a pipe from a line that
// names a push, or interpreter code that spawns git push. line is the whole
// command line, and reach reports whether text on it that names a push may
// reach a command that runs a file (see pushScan).
func pushRuns(cmd *shellCmd, body, line string, depth int, carried bool, reach func(*shellCmd) bool) bool {
	if len(cmd.words) == 0 || cmd.words[0] == "" {
		return false
	}
	if cmd.words[0] == "source" || cmd.words[0] == "." {
		// source runs a file, stdin included, as shell code, and the
		// file may be one the line wrote.
		return pipedPush.MatchString(cmd.raw+"\n"+body) || pipedPush.MatchString(line) && reach(cmd)
	}
	args := cmd.args()
	name := cmd.name()
	if wrappers[name] {
		// sudo -u me sh -c ..., env X=1 bash -c ...: the code runner is
		// further on, after the wrapper's options and their values.
		j := slices.IndexFunc(cmd.words, func(w string) bool {
			w = path.Base(filepath.ToSlash(w))
			return w == "eval" || shells[w] || interpreter(w)
		})
		if j < 0 {
			return false
		}
		name, args = path.Base(filepath.ToSlash(cmd.words[j])), argv{vals: cmd.words[j+1:], dyn: cmd.dyn[j+1:]}
	}
	raw := pipedPush.MatchString
	switch {
	case name == "eval":
		return pushScan(strings.Join(args.vals, " "), depth+1, carried)
	case shells[name]:
		code, _, inline, script, _ := codeArgs(args, shellCodeOption, "oO", map[string]bool{"--rcfile": true, "--init-file": true}, false)
		if inline {
			// The code may run its stdin: a pipe, or a here-string or
			// heredoc in body.
			return pushScan(code, depth+1, carried) || cmd.pipe && raw(line) || raw(body)
		}
		for _, code := range append(slices.Clone(cmd.heredocs), cmd.hereStrings...) {
			if pushScan(code, depth+1, carried) {
				return true
			}
		}
		// A script file may be one the line wrote: printf ... > x.sh; sh
		// x.sh. The shell expands an unquoted heredoc before the code
		// runs, so $(printf 'git push') in it is code too.
		return (cmd.pipe || cmd.heredocExpands) && raw(line) || script && raw(line) && reach(cmd)
	case interpreter(name):
		// The whole command, not only the -c value, so glued code such
		// as -c"..." counts too.
		code := interpreterText(cmd, body)
		_, _, _, script, _ := codeArgs(args, interpreterCodeOption(name), interpreterValueShort(name), interpreterValueLong, true)
		if script && (raw(line) || interpreterPush.MatchString(line)) && writtenScriptRuns(name, args, line, cmd.at) && reach(cmd) {
			// A script file may be one the line wrote, with a push as a
			// command string or a list of arguments.
			return true
		}
		// Code that runs a process may run what a pipe carries.
		return interpreterSpawns(name, code) && (interpreterPush.MatchString(code) || cmd.pipe && raw(line))
	}
	return false
}

// interpreterValueLong are the long options of an interpreter that take the
// next word as their value.
var interpreterValueLong = map[string]bool{"--require": true, "--import": true}

// interpreterSpawns reports whether code an interpreter runs may start
// another program. Perl and Ruby are matched with spawnsProcess. Python and
// JavaScript are matched with scriptSpawns, which leaves out the backticks,
// qx and %x that start a process only in Perl and Ruby. An edit script's
// data often holds those, as Go source and Markdown do.
// Code that loads a module this cannot read, as a local file may be, may
// start one too.
func interpreterSpawns(name, code string) bool {
	switch {
	case name == "perl" || name == "ruby":
		return spawnsProcess.MatchString(code) || perlRubyLoads.MatchString(code)
	case name == "node":
		return scriptSpawns.MatchString(code) || loadsUnknown(nodeImport, nodeModules, code)
	}
	return scriptSpawns.MatchString(code) || loadsUnknown(pythonImport, pythonModules, code)
}

// loadsUnknown reports whether code imports a module outside known, a set of
// standard modules that start no process themselves. pattern's groups hold
// module names, several of them comma-separated for Python.
func loadsUnknown(pattern *regexp.Regexp, known map[string]bool, code string) bool {
	for _, m := range pattern.FindAllStringSubmatch(code, -1) {
		for _, list := range m[1:] {
			for _, mod := range strings.Split(list, ",") {
				mod, _, _ = strings.Cut(strings.TrimSpace(mod), " ")
				mod = strings.TrimPrefix(mod, "node:")
				if strings.HasPrefix(mod, ".") || strings.HasPrefix(mod, "/") {
					// A relative or absolute path: a local file.
					return true
				}
				mod, _, _ = strings.Cut(mod, ".")
				if mod, _, _ = strings.Cut(mod, "/"); mod != "" && !known[mod] {
					return true
				}
			}
		}
	}
	return false
}

// pythonImport matches a Python import's module names: import a, b as c or
// from a.b import c, where a statement starts (a line, after ; or :, or -c
// code), not in a one-line string an edit script replaces. A relative import
// (from . import x) names a local module, read as an unknown one.
var pythonImport = regexp.MustCompile(`(?:(?m:^)|[;:]|-c\s*\$?["'])[ \t]*(?:import\s+([\w.]+(?:\s+as\s+\w+)?(?:\s*,\s*[\w.]+(?:\s+as\s+\w+)?)*)|from\s+(\.*[\w.]*)\s+import\b)`)

// nodeImport matches a module a JavaScript require or import names.
var nodeImport = regexp.MustCompile(`\brequire\s*\(\s*['"]([^'"]*)['"]|\bfrom\s+['"]([^'"]*)['"]|\bimport\s*\(\s*['"]([^'"]*)['"]|\bimport\s+['"]([^'"]*)['"]`)

// pythonModules and nodeModules are standard modules an edit script uses
// that start no process; os's calls that do are matched by scriptSpawns.
var (
	pythonModules = map[string]bool{
		"re": true, "os": true, "sys": true, "json": true, "pathlib": true, "io": true, "textwrap": true,
		"glob": true, "fnmatch": true, "difflib": true, "string": true, "collections": true, "itertools": true,
		"functools": true, "typing": true, "datetime": true, "time": true, "math": true, "csv": true,
		"tempfile": true, "shutil": true, "fileinput": true, "codecs": true, "unicodedata": true,
		"dataclasses": true, "enum": true, "hashlib": true, "base64": true, "struct": true, "copy": true,
		"pprint": true, "random": true, "operator": true, "argparse": true, "ast": true, "tokenize": true,
		"keyword": true, "html": true, "tomllib": true, "__future__": true,
	}
	nodeModules = map[string]bool{
		"fs": true, "path": true, "os": true, "util": true, "url": true, "assert": true, "crypto": true,
		"buffer": true, "events": true, "readline": true, "string_decoder": true, "zlib": true,
	}
)

// perlRubyLoads matches Perl or Ruby code that loads code from a file.
var perlRubyLoads = regexp.MustCompile(`\brequire(?:_relative)?\b|\bload\s*\(?\s*['"]|\buse\s+[A-Z]|\bdo\s*\(?\s*['"]`)

// scriptSpawns matches Python or JavaScript code that starts another program:
// a call to a process API, or code built where this cannot read it (eval,
// getattr, an import by a variable's name). A process function imported by
// name or read as an attribute may be called under an alias (from os import
// execvp as run, launch = o.system), so the import or attribute counts.
var scriptSpawns = regexp.MustCompile(`subprocess|child_process|popen|Popen|\bpty\b|pexpect|plumbum|\bimport\s+sh\b|\bfrom\s+sh\s+import\b|\bzx\b|posix_spawn|\bspawn\w*\s*\(|\bexec\w*\s*\(|\bsystem\s*\(|\bimport\b(?:\s*\([^)]*|(?:[^\n;\\]|\\.|\\\n)*)(?:\b(?:system|popen\w*|exec\w*|spawn\w*|fork\w*|startfile)\b|\*)|\.\s*(?:system|popen\w*|exec\w*|spawn\w*|fork\w*|startfile|posix_spawn\w*)\b|getattr\s*\(|__import__|__dict__|\bvars\s*\(|importlib|\beval\s*\(|\bFunction\s*\(|\b(?:require|import)\s*\(\s*[^'"\s)]|process\s*\.\s*(?:binding|dlopen)|['"]vm['"]|\bctypes\b|\bcffi\b`)

// ansiQuote matches a $'...' quote, whose backslash escapes the shell turns
// into characters: a here-string written through one may hold a call to
// start a process that the line does not show. A quoted heredoc's text, and
// a backslash in a Windows path in it, is written as it stands.
var ansiQuote = regexp.MustCompile(`\$'`)

// writtenScriptRuns reports whether an interpreter's script file, run at
// offset at in line, may start a process. Only a script the line writes from a
// heredoc before it runs is read (cat > edit.py <<'EOF' ... EOF; python3
// edit.py; see heredocWrites); any other may be one on disk that runs
// anything, as may code an option preloads. A script the line writes is
// judged by the line's text, unless a $'...' quote or an unquoted heredoc's
// expansion may hide part of it.
func writtenScriptRuns(name string, args argv, line string, at int) bool {
	if preloadsCode(name, args.vals) {
		return true
	}
	script := ""
	for i := 0; i < len(args.vals); i++ {
		a := args.vals[i]
		if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
			script = a
			break
		}
		if takesOperand(strings.Replace(a, "+", "-", 1), interpreterValueShort(name), interpreterValueLong) {
			i++
		}
	}
	if script == "" || !heredocWrites(line, script, at) || interpreterSpawns(name, line) || ansiQuote.MatchString(line) {
		return true
	}
	cmds, err := parseShell(line, false)
	return err != nil || slices.ContainsFunc(cmds, func(c *shellCmd) bool { return c.heredocExpands || c.unsure })
}

// movesDir are the words that may run a command that changes directory.
var movesDir = map[string]bool{"cd": true, "pushd": true, "popd": true, "eval": true, "source": true, ".": true}

// heredocWrites reports whether, before offset before, a line surely writes
// the file script whole from a heredoc or here-string with cat > script, and
// nothing else before then names it, writes a file the shell names only as it
// runs, or changes directory. The write must run whatever came before it: a
// statement of the line's top-level list, or the first command of one joined
// by && or ||. Text from a file (cat other.py > script, cat <<< x < other.py),
// an append (>>), a copy, a write that may not run (false && cat > script),
// one after the run, or a command between the write and the run that may
// change files (git restore .) may leave code the line does not show.
func heredocWrites(line, script string, before int) bool {
	file, err := shellParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return false
	}
	c := &cmdCollector{src: line}
	want := path.Clean(filepath.ToSlash(script))
	base := path.Base(want)
	// sure are the statements that run whatever came before them.
	sure := map[*syntax.Stmt]bool{}
	for _, s := range file.Stmts {
		for !s.Negated && !s.Background {
			b, ok := s.Cmd.(*syntax.BinaryCmd)
			if !ok || b.Op != syntax.AndStmt && b.Op != syntax.OrStmt {
				sure[s] = true
				break
			}
			s = b.X
		}
	}
	written, other := -1, false
	// busy are where the commands start that may change files, such as
	// git restore . after the write.
	var busy []int
	syntax.Walk(file, func(n syntax.Node) bool {
		if _, ok := n.(*syntax.FuncDecl); ok && int(n.Pos().Offset()) < before {
			// A call may change directory.
			other = true
		}
		s, ok := n.(*syntax.Stmt)
		if !ok || int(s.Pos().Offset()) >= before {
			return true
		}
		x, ok := s.Cmd.(*syntax.CallExpr)
		if !ok {
			// A compound command: the statements in it are read.
			return true
		}
		var words, outs []string
		for _, w := range x.Args {
			text, _ := c.word(w)
			words = append(words, text)
		}
		if slices.ContainsFunc(words, func(w string) bool { return movesDir[w] }) && !path.IsAbs(want) {
			// The run may read the script from another directory
			// (command cd tools, eval cd tools).
			other = true
		}
		fed, names, stdin := false, false, false
		for _, r := range s.Redirs {
			if r.Op == syntax.Hdoc || r.Op == syntax.DashHdoc || r.Op == syntax.WordHdoc {
				// <<< "$code" is text the shell fills in, not text the
				// line shows.
				if _, dyn := c.word(r.Word); r.Op == syntax.WordHdoc && dyn {
					stdin = true
				}
				fed = true
				continue
			}
			text, dyn := c.word(r.Word)
			if (r.N == nil || r.N.Value == "0") && (r.Op == syntax.RdrIn || r.Op == syntax.RdrInOut || r.Op == syntax.DplIn) {
				// < file after the heredoc is what cat reads.
				stdin = true
			}
			switch {
			case dyn && r.Op != syntax.RdrIn:
				// > "$f" may write the script.
				other = true
			case r.Op == syntax.RdrOut || r.Op == syntax.RdrClob:
				outs = append(outs, path.Clean(filepath.ToSlash(text)))
			default:
				names = names || strings.Contains(text, base)
			}
		}
		for _, w := range append(slices.Clone(words), outs...) {
			names = names || strings.Contains(w, base)
		}
		switch {
		case names && sure[s] && fed && !stdin && len(x.Assigns) == 0 && slices.Equal(words, []string{"cat"}) && slices.Equal(outs, []string{want}):
			written = int(s.Pos().Offset())
		case names:
			other = true
		case len(words) == 0 || !harmlessBetween[words[0]] || len(outs) > 0 || len(x.Assigns) > 0:
			busy = append(busy, int(s.Pos().Offset()))
		}
		return true
	})
	return written >= 0 && !other && !slices.ContainsFunc(busy, func(at int) bool { return at > written })
}

// harmlessBetween are the commands that may stand between a script's write
// and its run without changing a file.
var harmlessBetween = map[string]bool{"echo": true, "printf": true, "true": true, ":": true, "pwd": true, "ls": true}

// preloadsCode reports whether an interpreter's options run code from a
// file or module besides the code the line gives it: node -r, --require,
// --import or --loader, ruby -r, perl -M or -m, python -m.
func preloadsCode(name string, args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		switch {
		case name == "node":
			return strings.HasPrefix(a, "-r") || strings.HasPrefix(a, "--require") || strings.HasPrefix(a, "--import") ||
				strings.HasPrefix(a, "--loader") || strings.HasPrefix(a, "--experimental-loader")
		case name == "ruby":
			return strings.HasPrefix(a, "-r")
		case name == "perl":
			return strings.HasPrefix(a, "-M") || strings.HasPrefix(a, "-m")
		}
		return strings.HasPrefix(name, "python") && strings.HasPrefix(a, "-m")
	})
}

// pipedPush matches a push anywhere in a line whose text a command may run,
// quoted or not: echo "git push" | sh, printf '...\ngit push' > x; ./x. The
// git word stands alone (not git-lfs) or after a printf \n.
var pipedPush = regexp.MustCompile(`(?:^|[^\w.-]|\\n)git\s[^\n|]*\bpush\b|(?:^|[^\w.-]|\\n)gh\s[^\n|]*\bpr\s+create\b`)

// spawnsProcess matches interpreter code that runs another program.
var spawnsProcess = regexp.MustCompile(`subprocess|os\.system|popen|Popen|spawn|child_process|execSync|execFile|\bexec[lv]?p?e?\b|\bsystem\b|readpipe|['"]\|-['"]|['"]-\|['"]|Open3|IO\.popen|%x|qx|` + "`")

// interpreterPush matches git push in interpreter code, as a command string
// (global options such as -C dir included) or as a list of arguments, and
// gh pr create the same way.
var interpreterPush = regexp.MustCompile(`\bgit\b[^'"\n]*\bpush\b|['"]git['"](?:\s*,\s*['"][^'"\n]*['"])*?\s*,\s*['"]push['"]|\bgh\b[^'"\n]*\bpr\s+create\b|['"]gh['"]\s*,\s*['"]pr['"]\s*,\s*['"]create['"]`)

// overrideWord and acceptWord match the override subcommand and its --accept
// flag as shellWords gives them, which may run on into a shell operator, as in
// `--accept;`, and may keep the $ of an ANSI-C quote, as in $'--accept'.
var (
	overrideWord = regexp.MustCompile("^\\$?override(?:$|[;&|()<>`])")
	acceptWord   = regexp.MustCompile("^\\$?--accept(?:$|=|[;&|()<>`])")
)

// commandSubsts returns the code of each outermost command or process
// substitution the shell runs on a line, and whether the parser read it: a
// backtick in single quotes is text, not one.
func commandSubsts(command string) ([]string, bool) {
	file, err := shellParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return nil, false
	}
	var codes []string
	syntax.Walk(file, func(n syntax.Node) bool {
		var stmts []*syntax.Stmt
		switch n := n.(type) {
		case *syntax.CmdSubst:
			stmts = n.Stmts
		case *syntax.ProcSubst:
			stmts = n.Stmts
		default:
			return true
		}
		var code []string
		for _, st := range stmts {
			code = append(code, command[st.Pos().Offset():st.End().Offset()])
		}
		codes = append(codes, strings.Join(code, "\n"))
		return false
	})
	return codes, true
}

// acceptsProposal reports whether a command accepts a proposed override. An
// agent proposes an override with --propose and a person accepts it; the
// hook refuses the agent's own --accept so that the decision stays theirs.
// Like forgedApproval, it guards against an agent's shortcut, not an attacker.
func acceptsProposal(command string) bool {
	// The shell drops a backslash-newline, joining the word around it. The
	// line is read whole, not split at separators that may sit in quotes: an
	// unrelated command beside it that names all three is blocked too.
	var slopcop, override, accept bool
	words := shellWords(strings.ReplaceAll(withoutDataHeredocs(command), "\\\n", ""))
	// The substitutions the shell runs are judged alone, those in a
	// reason included.
	substs, parsed := commandSubsts(command)
	for _, code := range substs {
		if acceptsProposal(code) {
			return true
		}
	}
	// reasons counts the --reason values of the slopcop override commands
	// the parser reads, which are text slopcop records. A value given to
	// any other command (printf --reason ... | sh, eval) is judged as code.
	reasons := map[string]int{}
	if parsed {
		cmds, _ := parseShell(command, false)
		for _, c := range cmds {
			if len(c.words) < 2 || !strings.Contains(strings.ToLower(c.name()), "slopcop") || !slices.Contains(c.words, "override") {
				continue
			}
			for i, w := range c.words {
				switch {
				case w == "--reason" && i+1 < len(c.words):
					reasons[c.words[i+1]]++
				case strings.HasPrefix(w, "--reason="):
					reasons[w]++
				}
			}
		}
	}
	for i, word := range words {
		reason := (i > 0 && words[i-1] == "--reason" || strings.HasPrefix(word, "--reason=")) && reasons[word] > 0
		switch {
		case reason && strings.ContainsAny(word, " \t\n"):
			// slopcop override's --reason is text it records, so a reason
			// may quote `override --accept`. Its substitutions were judged
			// above.
			reasons[word]--
		case strings.ContainsAny(word, " \t\n"):
			// A quoted word with spaces is an argument value, such as a
			// reason, or a command for a shell (bash -c '...') judged alone.
			if acceptsProposal(word) {
				return true
			}
			if strings.Contains(strings.ToLower(word), "slopcop") {
				slopcop = true
			}
		case acceptWord.MatchString(word):
			accept = true
		case overrideWord.MatchString(word):
			override = true
		case strings.Contains(strings.ToLower(word), "slopcop"):
			// slopcop, ./bin/slopcop, slopcop.exe, brokk_slopcop
			slopcop = true
		}
	}
	return slopcop && override && accept
}

// withoutDataHeredocs is a command line with its heredoc bodies blanked when
// they are only data: every command on the line is quiet (see quietCommand),
// so none runs a body as code, nor a file the line wrote from one. An
// interpreter's script file counts only when the line writes it from a heredoc
// and nothing on the line starts a process (cat > edit.py <<'EOF' ... EOF;
// python3 edit.py). Otherwise, as with a heredoc fed to a shell, a body whose
// end is unclear, or a line the parser cannot read, the line stays whole.
// Substitutions in a body are judged on their own before this.
func withoutDataHeredocs(command string) string {
	cmds, err := parseShell(command, false)
	if err != nil {
		return command
	}
	var spans [][2]int
	for _, cmd := range cmds {
		if cmd.unsure || !quietCommand(cmd, cmd.stdin()) {
			return command
		}
		if name := cmd.name(); interpreter(name) {
			_, _, _, script, _ := codeArgs(cmd.args(), interpreterCodeOption(name), interpreterValueShort(name), interpreterValueLong, true)
			if script && writtenScriptRuns(name, cmd.args(), command, cmd.at) {
				return command
			}
		}
		spans = append(spans, cmd.heredocSpans...)
	}
	b := []byte(command)
	for _, s := range spans {
		for i := s[0]; i < s[1] && i < len(b); i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	return string(b)
}

// acceptByAgentText is the reason an agent's `slopcop override --accept` is
// blocked.
const acceptByAgentText = "slopcop: blocked: only the user accepts a proposed override, so an agent may not run `slopcop override --accept`. Ask the user to run the command `slopcop override --propose` printed, `slopcop override --accept --root <checkout>`, themselves (in Claude Code they type it after `!`, never as `! cd <checkout> && ...`, which does not run slopcop), and wait for them"

// unsureTargetText is the reason a push is blocked when the gate cannot read
// which repository it would push, by why.
var unsureTargetText = map[string]string{
	unsureShell:   "slopcop: push blocked: the gate cannot tell which repository this push runs in, because a directory on the command line depends on the shell ($VAR, unless the line first sets it once, on its own, to a plain path; $(...), cd -, popd), or the push or a cd runs in code the gate does not follow (a function, eval, source, trap, bash -c, a script the line writes). Push with a command it can read, on its own: run it from the repository, or use `cd <path> && git push` or `git -C <path> push`",
	unsureLimit:   "slopcop: push blocked: this command line is too long or deeply nested for the gate to follow where its push runs. Push with a simpler command, on its own: run it from the repository, or use `cd <path> && git push` or `git -C <path> push`",
	unsureMissing: "slopcop: push blocked: a directory this push runs in does not exist yet, so the gate cannot judge what it would push; the same command makes it, as git worktree add, git clone or cp -r do. Make the directory first, then push from it as a command of its own",
}

// shellTools are the tool names a PreToolUse payload gives a shell command:
// Bash from Claude Code, Codex and Copilot CLI (which names its shell tool
// Bash for a hook under Claude Code's event names), and run_terminal_command
// from Grok, which runs the gate from the repository's Claude Code settings.
var shellTools = map[string]bool{"Bash": true, "run_terminal_command": true}

// githubPushTool matches the GitHub MCP tools that open a pull request or
// push files without git, under any server name.
var githubPushTool = regexp.MustCompile(`^mcp__.+__(create_pull_request|push_files)$`)

// gateInput is the part of a PreToolUse payload needed to identify a push and
// the working directory from which it would run.
type gateInput struct {
	CWD       string `json:"cwd"`
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
		// Workdir is where OpenCode's bash tool runs the command.
		Workdir string `json:"workdir"`
	} `json:"tool_input"`
	// Command and WorkspaceRoots are Cursor's beforeShellExecution
	// payload, which names the command line and the directory it runs in
	// but no tool.
	Command        string   `json:"command"`
	WorkspaceRoots []string `json:"workspace_roots"`
}

// fromCursor reads a Cursor beforeShellExecution payload as a shell tool
// call. Cursor runs that hook before every command its agent runs in the
// shell, and only then; without a cwd the command runs in the first
// workspace root.
func (input gateInput) fromCursor() gateInput {
	input.ToolName = "Bash"
	input.ToolInput.Command = input.Command
	if input.CWD == "" && len(input.WorkspaceRoots) > 0 {
		input.CWD = input.WorkspaceRoots[0]
	}
	return input
}

// openCodeGitHubPushTool matches the GitHub MCP tools that open a pull
// request or push files as OpenCode names an MCP tool: its server's name and
// the tool's, each with characters other than letters, digits, _ and -
// replaced by _, joined by _ (packages/opencode/src/mcp/catalog.ts).
var openCodeGitHubPushTool = regexp.MustCompile(`^[A-Za-z0-9_-]+_(create_pull_request|push_files)$`)

// fromOpenCode reads a payload SlopCop's OpenCode plugin sends before a tool
// runs, which holds OpenCode's tool name and arguments, as the Claude Code
// payload the gate judges. OpenCode's shell tool is bash, and runs its
// command in its workdir argument, resolved against the session's
// directory, when it has one.
func (in gateInput) fromOpenCode() gateInput {
	switch {
	case in.ToolName == "bash":
		in.ToolName = "Bash"
		if workdir := in.ToolInput.Workdir; workdir != "" && in.CWD != "" {
			in.CWD = openCodeWorkdir(in.CWD, workdir)
		}
	case openCodeGitHubPushTool.MatchString(in.ToolName):
		match := openCodeGitHubPushTool.FindStringSubmatch(in.ToolName)
		in.ToolName = "mcp__opencode__" + match[1]
	default:
		// No other OpenCode tool pushes; a name that matched one of
		// Claude Code's would be another tool.
		in.ToolName = ""
	}
	return in
}

// openCodeDrivePath matches the forms of a Windows drive's root that
// OpenCode reads in a path from a POSIX shell: /c:/, /c/, /cygdrive/c/ and
// /mnt/c/ (FSUtil.windowsPath, packages/core/src/fs-util.ts at v1.18.26).
var openCodeDrivePath = regexp.MustCompile(`^/(?:([a-zA-Z]):(?:[\\/]|$)|([a-zA-Z])(?:/|$)|cygdrive/([a-zA-Z])(?:/|$)|mnt/([a-zA-Z])(?:/|$))`)

// openCodeWindowsPath is a path as OpenCode reads it on Windows: a POSIX
// drive path such as /c/repo is C:/repo.
func openCodeWindowsPath(path string) string {
	match := openCodeDrivePath.FindStringSubmatch(path)
	if match == nil {
		return path
	}
	return strings.ToUpper(match[1]+match[2]+match[3]+match[4]) + ":/" + path[len(match[0]):]
}

// openCodeWorkdir is the directory OpenCode's bash tool runs a command in
// for its workdir argument, resolved against the session's directory as
// OpenCode resolves it. On Windows a rooted path with no drive is on the
// session's drive.
func openCodeWorkdir(cwd, workdir string) string {
	if runtime.GOOS == "windows" {
		workdir = openCodeWindowsPath(workdir)
		if !filepath.IsAbs(workdir) && (strings.HasPrefix(workdir, "/") || strings.HasPrefix(workdir, `\`)) {
			workdir = filepath.VolumeName(cwd) + workdir
		}
	}
	if !filepath.IsAbs(workdir) {
		workdir = filepath.Join(cwd, workdir)
	}
	return filepath.Clean(workdir)
}

// armedRoot is the checkout that holds dir, and whether SlopCop's review
// store there arms the gate.
func armedRoot(dir string) (string, bool) {
	root, err := gitx.Toplevel(dir)
	if err != nil {
		return "", false
	}
	gitDir, err := gitx.Run(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(strings.TrimSpace(gitDir), "slopcop")); err != nil {
		return "", false
	}
	return root, true
}

// gateArmed reports whether the gate guards the checkout that holds dir.
func gateArmed(dir string) bool {
	_, ok := armedRoot(dir)
	return ok
}

// gateTree allows a push only when the committed HEAD tree has an approval ref.
// User-level hooks fire in every repository, so a checkout that has never run
// SlopCop is left alone. The review store is created before a check starts; its
// presence arms the gate, and after that only an approved HEAD tree may push.
func gateTree(root string) error {
	root, ok := armedRoot(root)
	if !ok {
		return nil
	}
	tree, err := gitx.Run(root, "rev-parse", "--verify", "HEAD^{tree}")
	if err != nil {
		return nil
	}
	return judgeTree(root, tree, "HEAD's tree "+tree)
}

// judgeTree allows a push of tree from the armed checkout root only when
// tree has an approval ref. what names the tree in a message.
func judgeTree(root, tree, what string) error {
	reviewed, err := gitx.Run(root, "rev-parse", "--verify", "refs/slopcop/reviewed/"+tree)
	if err == nil && reviewed == tree {
		return treeReviewStands(root, tree, what)
	}
	if p, ok := pendingProposal(root, tree); ok {
		accept := acceptCommandFor(root)
		return fmt.Errorf("slopcop: push blocked: %s in %s has no passing slopcop check, and override %s proposed for it waits for the user (reason: %s). Ask the user to accept it by running `%s` (in Claude Code: `! %s`; never put `cd ... &&` after the !, which keeps slopcop from running); you cannot run it yourself. Then push", what, root, p.ID, report.Printable(p.Reason), accept, accept)
	}
	if left, current := untrackedLeftOut(root, tree); len(left) > 0 {
		if !current {
			return fmt.Errorf("slopcop: push blocked: %s in %s has no passing slopcop check. A check approved a tree that also holds %s: untracked, so in the checked tree but not in this commit. The working tree has changed since that check, so a new check is needed either way: remove %s from the checkout or add %s to %s, run `slopcop check` in %s, commit exactly what it approves, and push", what, root, allFileNames(left), them(left), them(left), excludeFile(root), root)
		}
		return fmt.Errorf("slopcop: push blocked: %s in %s has no passing slopcop check. The check approved a tree that also holds %s: untracked, so in the checked tree but not in this commit, and checking again approves the same tree while %s in the checkout. Remove %s from the checkout or add %s to %s, then run `slopcop check` in %s and push; or commit %s too", what, root, allFileNames(left), stay(left), them(left), them(left), excludeFile(root), root, them(left))
	}
	return fmt.Errorf("slopcop: push blocked: %s in %s has no passing slopcop check. The check approves exactly the content it saw: commit the checked state unchanged (or check the committed state), run `slopcop check` in %s until it approves the tree (see the slopcop skill), or for review findings that are wrong, or a static analyzer run that keeps failing, run `slopcop override --reason \"...\"` there, then push: as its own command, or joined to the push with && (`slopcop override --reason \"...\" && git push`). An agent that may not run it proposes one with `slopcop override --propose --reason \"...\"` for the user to accept", what, root, root)
}

// untrackedLeftOut names the untracked files that alone keep tree from an
// approval: an approved tree differs from tree only by adding files
// untracked in the checkout. It prefers the working tree, then the trees
// the latest check and the latest review judged, then any other approval,
// so an excluded-only check, which notes no tree, is found too. A check
// approves what committing the whole working tree would produce, so a
// commit that leaves such a file out is blocked however often the check
// runs (#384). current reports that the approved tree is the working tree,
// so committing the files as they are now gives it. It is empty when no
// such approved tree exists or cannot be read.
func untrackedLeftOut(root, tree string) (left []string, current bool) {
	approved, err := review.ApprovedTrees(root)
	if err != nil || len(approved) == 0 {
		return nil, false
	}
	working, _ := gitx.WorkingTreeID(root, nil)
	preferred := []string{working, review.LastCheckedTree(root)}
	if last, err := review.LastRecord(root); err == nil && last != nil {
		preferred = append(preferred, last.Verdict.Capture.Tree)
	}
	isApproved := make(map[string]bool, len(approved))
	for _, a := range approved {
		isApproved[a] = true
	}
	var candidates []string
	seen := map[string]bool{tree: true}
	for _, candidate := range append(preferred, approved...) {
		if candidate != "" && isApproved[candidate] && !seen[candidate] {
			seen[candidate] = true
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 0 {
		return nil, false
	}
	added, err := gitx.AddedPaths(root, tree, candidates)
	if err != nil || len(added) == 0 {
		return nil, false
	}
	names, err := gitx.UntrackedFiles(root)
	if err != nil {
		return nil, false
	}
	untracked := make(map[string]bool, len(names))
	for _, name := range names {
		untracked[name] = true
	}
	for _, candidate := range candidates {
		paths := added[candidate]
		if len(paths) > 0 && !slices.ContainsFunc(paths, func(name string) bool { return !untracked[name] }) {
			return paths, candidate == working
		}
	}
	return nil, false
}

// excludeFile is the checkout's info/exclude file, as git names it: in a
// linked worktree .git is a file, and the exclude file is the main
// repository's.
func excludeFile(root string) string {
	path, err := gitx.Run(root, "rev-parse", "--git-path", "info/exclude")
	if err != nil || path == "" {
		return "the repository's info/exclude file"
	}
	return report.Printable(path)
}

// them refers back to the files untrackedLeftOut named.
func them(names []string) string {
	if len(names) == 1 {
		return "it"
	}
	return "them"
}

// stay says the files untrackedLeftOut named stay.
func stay(names []string) string {
	if len(names) == 1 {
		return "it stays"
	}
	return "they stay"
}

// pendingProposal returns the newest proposed override for tree that waits
// for a person, if any. An unreadable proposal log is read as none.
func pendingProposal(root, tree string) (review.Proposal, bool) {
	pending, _ := review.PendingProposals(root)
	for _, p := range pending {
		if p.Tree == tree {
			return p, true
		}
	}
	return review.Proposal{}, false
}

// treeReviewStands refuses an approval that a review alone gave, from
// `--mode ai`, once the static half can run: the checkout has a login and an
// origin with a branch. A review-only check approves a tree only while the
// static half cannot run, and logging out for one check, or the first push
// landing, must not leave that approval standing. It asks origin only for
// such an approval with a login present. what names the tree in a message.
func treeReviewStands(root, tree, what string) error {
	reviewOnly, err := review.ReviewedWithoutStatic(root, tree)
	if err != nil {
		return fmt.Errorf("slopcop: push blocked: cannot read how %s in %s was approved: %w", what, root, err)
	}
	if !reviewOnly {
		return nil
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("slopcop: push blocked: %s in %s was approved by the review alone, and the config file cannot be read to tell whether the static check can run: %w", what, root, err)
	}
	if available, _ := staticAvailability(context.Background(), cfg, "", root); !available {
		return nil
	}
	return fmt.Errorf("slopcop: push blocked: %s in %s was approved by the review alone (--mode ai), and this repository can now run the static check. Run `slopcop check` in %s so both halves check it, then push", what, root, root)
}

// newGateCommand exposes a direct tree check and a hidden hook form. The hook
// inspects shell push commands and the GitHub MCP tools that push or open a
// pull request, and reads at most four MiB so a malformed hook cannot consume
// an unbounded stream. Invalid payloads block conservatively, as checkpoint
// did.
func newGateCommand() *cobra.Command {
	var root, hook string
	command := &cobra.Command{
		Use:   "gate",
		Short: "Check whether HEAD's tree passed SlopCop",
		Long: `Check whether the current committed tree has a passing SlopCop check.
A Claude Code or Codex PreToolUse hook uses this command to block git push,
gh pr create, and GitHub MCP tools that push or open a pull request, until the
exact committed tree is reviewed. A shell push that names its refspecs is
judged on the commits it sends instead: one the remote already has passes,
as when a release tags a merged commit, and any other needs its own tree
checked. A shell command line that runs
slopcop override --reason "..." joined by && to the push passes when the latest
review is of HEAD's tree, since the override approves that tree before the
push runs. The hook runs before the line does, so a line that commits and
then pushes is judged on the tree the commit will create when the gate can
replay it exactly: git add -A, -u or literal paths, then git commit or
git commit -a with no paths, --amend or commit hooks, then a push of HEAD,
all joined by &&. Any other command line that runs git commit, or another git
command that may move HEAD (merge, rebase, reset, pull, checkout), before it
pushes is refused wherever the gate is armed. Run the push as its own
command. The hook reads its payload from stdin and blocks malformed input
rather than allowing an unchecked push.`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if hook != "" {
				if hook != "claude" && hook != "codex" && hook != "grok" && hook != "copilot" && hook != "cursor" && hook != "opencode" {
					return fmt.Errorf("unknown gate hook %q", hook)
				}
				// Grok also runs the Claude Code compatibility settings. Its
				// own hook performs the same gate, so skip the duplicate.
				if hook == "claude" && os.Getenv("GROK_HOOK_EVENT") != "" {
					return nil
				}
				// The grok TUI also runs .cursor/hooks.json; SlopCop's grok
				// gate judges its pushes.
				if hook == "cursor" && underGrokHook() {
					return nil
				}
				var input gateInput
				decoder := json.NewDecoder(io.LimitReader(cmd.InOrStdin(), (4<<20)+1))
				if err := decoder.Decode(&input); err != nil {
					err = fmt.Errorf("slopcop: invalid %s hook input: %w", hook, err)
					if hook == "cursor" {
						return gateCursorAnswer(cmd, err)
					}
					return gateBlock(cmd, err)
				}
				if hook == "cursor" {
					input = input.fromCursor()
				}
				if hook == "opencode" {
					input = input.fromOpenCode()
				}
				if input.CWD != "" {
					_ = cleanupInstalledLegacyRepository(legacyRepoRoot(input.CWD))
				}
				// Copilot CLI runs a repository's Claude Code settings too.
				// When its own gate is installed, that one judges the push;
				// otherwise this one does, as the payloads are alike.
				if hook == "claude" && underCopilotHook() && copilotHookInstalled(true) {
					return nil
				}
				if hook == "cursor" {
					return gateCursorAnswer(cmd, gateDecision(hook, input))
				}
				return gateBlock(cmd, gateDecision(hook, input))
			}
			_ = cleanupInstalledLegacyRepository(legacyRepoRoot(root))
			return gateBlock(cmd, gateTree(root))
		},
	}
	command.Flags().StringVar(&root, "root", ".", "Git repository directory")
	command.Flags().StringVar(&hook, "hook", "", "read a harness PreToolUse payload")
	_ = command.Flags().MarkHidden("hook")
	return command
}

// gateDecision judges one hook's PreToolUse call: nil lets it run, and an
// error blocks it with that reason.
func gateDecision(hook string, input gateInput) error {
	shape, why := noOverride, ""
	switch {
	case shellTools[input.ToolName]:
		if forgedApproval(input.ToolInput.Command) {
			return errors.New(forgedReason(input.ToolInput.Command))
		}
		if acceptsProposal(input.ToolInput.Command) {
			return errors.New(acceptByAgentText)
		}
		if !pushCommand(input.ToolInput.Command) {
			return nil
		}
		shape, why = overrideBeforePush(input.ToolInput.Command)
		if shape == overrideOnly {
			return nil
		}
	case githubPushTool.MatchString(input.ToolName):
	default:
		return nil
	}
	err := gatePush(hook, input, shape, why)
	if err != nil && shellTools[input.ToolName] {
		// A line read as a push only for text it carries may push
		// nothing: the reason says so first, and how to run it (#414).
		if hint := carriedHint(input.ToolInput.Command); hint != "" {
			const blocked = "slopcop: push blocked: "
			if rest, ok := strings.CutPrefix(err.Error(), blocked); ok {
				return fmt.Errorf("%s%s. If it does push: %s", blocked, hint, rest)
			}
			return fmt.Errorf("%w (%s)", err, hint)
		}
	}
	return err
}

// gatePush judges a call that pushes: a shell command line pushCommand read
// as a push, with what overrideBeforePush made of it, or a GitHub MCP tool.
func gatePush(hook string, input gateInput, shape overrideShape, why string) error {
	if input.CWD == "" {
		return fmt.Errorf("slopcop: %s hook input is missing cwd", hook)
	}
	// A shell push runs where its cd, git -C and --git-dir put
	// it; an MCP push from the session's directory.
	roots := []string{input.CWD}
	var plan *targetEval
	if shellTools[input.ToolName] {
		plan = evalTargets(input.CWD, input.ToolInput.Command)
		targets, unsure := plan.targets, plan.unsure
		// Where SlopCop guards none of the repositories in
		// sight, a push it cannot read is none of its business.
		// In sight are the session's, the pushes' and any the
		// line names, such as the source of a cp -r.
		// A line too long or deep to follow is blocked wherever
		// it runs, as is one naming more directories than it
		// looks at.
		if unsure == unsureLimit {
			return errors.New(unsureTargetText[unsure])
		}
		if unsure != "" {
			named, limited := namedDirs(input.CWD, input.ToolInput.Command)
			if limited || len(named) >= maxNamedDirs {
				return errors.New(unsureTargetText[unsureLimit])
			}
			if gateArmed(input.CWD) || slices.ContainsFunc(targets, gateArmed) || slices.ContainsFunc(named, gateArmed) {
				return errors.New(unsureTargetText[unsure])
			}
		}
		if len(targets) > 0 {
			roots = targets
		}
	}
	// A line that commits, or otherwise moves HEAD, before it pushes would
	// be judged on the HEAD it starts from. Where the gate guards the push,
	// it judges instead the tree a commit it can follow will create, and
	// refuses any other such line, whatever that HEAD's approval (#347).
	if shellTools[input.ToolName] {
		if mover := headMoverBeforePush(input.ToolInput.Command); mover != "" && slices.ContainsFunc(roots, gateArmed) {
			return gateCommitThenPush(input.CWD, input.ToolInput.Command, roots, mover)
		}
	}
	for _, target := range roots {
		// A shell push is judged on what it sends, where its
		// words say; anything else on HEAD's tree.
		var err error
		if plan != nil && len(plan.targets) > 0 && onlyPushes(input.ToolInput.Command) {
			err = gateSends(target, plan.head[target], plan.sends[target], plan.tags)
		} else {
			err = gateTree(target)
			if err != nil && plan != nil {
				if hint := headFallbackHint(input.ToolInput.Command, plan.sends[target]); hint != "" {
					err = fmt.Errorf("%w. %s", err, hint)
				}
			}
		}
		if err == nil {
			continue
		}
		// A push that sends only commits the remote already
		// has, such as a main commit sent to a deploy branch,
		// publishes nothing HEAD's tree would add.
		if shellTools[input.ToolName] && len(roots) == 1 && pushesOnlyPublished(target, input.ToolInput.Command) {
			continue
		}
		if errUnreviewedSource(err) {
			// An override on the line approves HEAD's tree,
			// not this commit.
			return err
		}
		switch shape {
		case overrideThenPush:
			// The override before the push approves the tree
			// it sends, if it succeeds; && stops it if not.
			notHead := overrideApprovesHead(input.CWD, target)
			if notHead == nil {
				continue
			}
			err = fmt.Errorf("%w. The `slopcop override` on this line would not approve it: %v", err, notHead)
		case overrideUncredited:
			err = fmt.Errorf("%w. The `slopcop override` on this line does not count: %s. %s", err, why, overrideOwnCommand)
		}
		return err
	}
	return nil
}

// gateCursorAnswer answers Cursor's beforeShellExecution hook on stdout, as
// Cursor reads a permission hook's answer: a command is denied with the
// reason told to the agent and the user, and allowed otherwise. Cursor blocks
// a command whose permission hook answers nothing it can read, so even an
// allow is written out.
func gateCursorAnswer(cmd *cobra.Command, err error) error {
	answer := map[string]string{"permission": "allow"}
	if err != nil {
		answer = map[string]string{"permission": "deny", "agent_message": err.Error(), "user_message": err.Error()}
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(answer)
}

// gateBlock prints a reason and returns exit 2, which Claude Code, Codex and
// Grok read as a blocked PreToolUse call; Codex and Grok need the reason on
// stderr, and Grok shows only its first line, so it is one line. The installed gate handler has no `|| true`
// guard, so this exit reaches Claude unchanged.
func gateBlock(cmd *cobra.Command, err error) error {
	if err == nil {
		return nil
	}
	fmt.Fprintln(cmd.ErrOrStderr(), err)
	return silentExit{2}
}
