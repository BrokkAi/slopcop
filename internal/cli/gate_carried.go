package cli

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BrokkAi/slopcop/internal/report"
	"mvdan.cc/sh/v3/syntax"
)

// A command line may carry text that names a push without running it: a
// heredoc of notes, a commit message, an issue body. The command that holds
// such text is judged on its own (see pushScan). What is left is text one
// command puts somewhere and another then runs:
//
//	printf 'git push' > x; chmod +x x; ./x
//
// Matching the whole line for that blocks lines that push nothing (#414), so
// scanCarried accounts for the text instead. It finds every piece of text on
// the line that holds the word git, or names a push, and reads where the
// command holding it puts it; reaches then reports whether a command that
// may run a file could load one of those files. The line pushes nothing
// through such text only when every piece is accounted for:
//
//   - text that goes to the terminal, or that git or gh keep (a commit
//     message, an issue body), reaches no command, unless the line reads it
//     back: it names a path under .git, or sends what a git or gh command
//     prints to a file;
//   - text written to a plain document (notes.txt, body.md) reaches a
//     command that names the file anywhere in its text, may name it through
//     an expansion or a glob, runs code the line gives it inline, or sweeps
//     up files (find, xargs);
//   - text written to any other file reaches every command that may run a
//     file, as a build or test tool loads a source file, a Makefile or a
//     script without being told to. So does a file the line writes with
//     text that names such a document, or with the output of a command that
//     may have read one;
//   - text the gate cannot follow reaches them all too: text outside a
//     simple command (a loop's list), in a variable, held by a command not
//     known to only print it, sent through a redirection it cannot read, or
//     on a line that runs code in the shell itself (eval, exec, trap) or a
//     command an expansion names.
//
// Whatever it cannot account for, the line is matched whole as before. A
// program that copies or runs a document on its own, with nothing on the
// line telling it to, is not seen, and nor is a document a tool loads as
// code under a name loadedFile does not know: this is a prompt guard, not a
// security boundary.

// documentFile matches a file that holds prose, a log, a table or a patch,
// which a program runs only when told to. A dot file is none: a shell or a
// tool may load it unasked.
var documentFile = regexp.MustCompile(`(?i)(?:^|/)[^/.][^/]*\.(?:md|markdown|txt|text|rst|adoc|log|out|csv|tsv|diff|patch)$`)

// loadedFile matches a document that a build or test tool loads without
// being told to: CMakeLists.txt, a doctest (test_notes.txt), a script in
// testdata.
var loadedFile = regexp.MustCompile(`(?i)(?:^|/)(?:tests?|testdata|__tests__|specs?|fixtures|features|cram)/|(?:^|/)cmakelists\.txt$|(?:^|/)(?:test|doctest)[^/]*\.(?:txt|text|rst|md|markdown)$|[._-]test\.(?:txt|text|rst|md|markdown)$`)

// plainDocument reports whether a file is a document no program loads
// unless told to. A name outside ASCII is none: a file system may know it
// by another spelling than the line's.
func plainDocument(file string) bool {
	file = filepath.ToSlash(file)
	return documentFile.MatchString(file) && !loadedFile.MatchString(file) && !strings.ContainsFunc(file, func(r rune) bool { return r > 0x7e })
}

// gitWord matches the word git in text, as a command would start with:
// 'git ', "git", /usr/bin/git, but not .git/config, github or git-lfs. Like
// the whole-line match it stands in for, it asks for no word boundary
// before it.
var gitWord = regexp.MustCompile(`(?m)git(?:[^\w/.@-]|$)`)

// holdsPush reports whether text names a push, or holds the word git, from
// which the commands of a line may put one together:
//
//	printf 'git ' > x; printf 'push\n' >> x; sh x
func holdsPush(text string) bool {
	return gitWord.MatchString(text) || namesPush(text) || interpreterPush.MatchString(text)
}

// sweepers run or hand on files they find, which the line need not name.
var sweepers = map[string]bool{"find": true, "fd": true, "xargs": true, "parallel": true, "run-parts": true, "watch": true, "entr": true}

// walkers read the files under a directory, which may be the one the shell
// is in, without naming them.
var walkers = map[string]bool{"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true, "ls": true, "du": true, "diff": true}

// shellState run code the line gives in the shell itself, or move where
// later commands write: eval 'exec > out.sh'.
var shellState = map[string]bool{"eval": true, "exec": true, "trap": true, "alias": true}

// testSyntax are the names the collector gives the shell's own tests, which
// write nothing and run no file, and declarations those of its declaring
// commands, which set variables.
var (
	testSyntax   = map[string]bool{"[[": true, "((": true, "let": true}
	declarations = map[string]bool{"export": true, "local": true, "declare": true, "typeset": true, "readonly": true, "nameref": true}
)

// noFile is where output reaches no file a command could run.
var noFile = map[string]bool{"/dev/null": true, "/dev/stdout": true, "/dev/stderr": true, "/dev/tty": true, "/dev/fd/1": true, "/dev/fd/2": true}

// braceList matches a brace expansion: notes.{txt,sh}, n{1..3}.
var braceList = regexp.MustCompile(`\{[^{}\s]*(?:,|\.\.)[^{}\s]*\}`)

// gitDirPath matches a path under .git, or one of the files git keeps a
// message in there: .git/COMMIT_EDITMSG, but not .github or .gitignore.
var gitDirPath = regexp.MustCompile(`(?m)(?:^|[^\w.-])\.git(?:[^\w.-]|$)|_EDITMSG|MERGE_MSG`)

// carriedScan is where the text on a line that may make a push goes.
type carriedScan struct {
	col *cmdCollector
	// cmds are the line's commands, by where their statements start, read
	// with the variables the line fixes to a literal (see literalVars),
	// and stmts the statements of its simple commands.
	cmds  map[int]*shellCmd
	stmts map[int]*syntax.Stmt
	// globs says a simple command has an unquoted glob or brace among its
	// arguments or redirections, which may name any file.
	globs map[int]bool
	// sinks are the commands that may run a file: those that are not quiet
	// (see quietCommand).
	sinks []*shellCmd
	// lost says why the gate cannot read where some such text goes, so
	// that it may reach any command.
	lost string
	// files are the files such text is or may be written to, and kept says
	// git or gh keep some: a commit message, an issue body.
	files []string
	kept  bool
}

// carriedParser keeps comments, so that text in one is not taken for text
// outside a command.
func carriedParser() *syntax.Parser {
	return syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.KeepComments(true))
}

// scanCarried reads a command line for the text that may make a push and
// where the commands holding it put it.
func scanCarried(line string) *carriedScan {
	s := &carriedScan{cmds: map[int]*shellCmd{}, stmts: map[int]*syntax.Stmt{}, globs: map[int]bool{}}
	file, err := carriedParser().Parse(strings.NewReader(line), "")
	if err != nil {
		s.lost = "the gate cannot read this command line"
		return s
	}
	c := &cmdCollector{src: line}
	c.vars = literalVars(c, file.Stmts)
	c.literal = true
	c.walk(file, false)
	s.col = c
	// rest is the line without its comments and without the simple commands
	// judged one by one below: what is left is the words of a compound
	// command, such as a loop's list or a heredoc a loop reads. The walk
	// reaches a command before what is nested in it, so a substitution in a
	// command is put back and its own commands taken out in turn.
	rest := []byte(line)
	span := func(from, to syntax.Pos, blank bool) {
		for i := int(from.Offset()); i < int(to.Offset()) && i < len(rest); i++ {
			if rest[i] = line[i]; blank && rest[i] != '\n' {
				rest[i] = ' '
			}
		}
	}
	defined := false
	syntax.Walk(file, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.FuncDecl:
			defined = true
		case *syntax.Comment:
			span(n.Pos(), n.End(), true)
		case *syntax.CmdSubst:
			span(n.Pos(), n.End(), false)
		case *syntax.ProcSubst:
			span(n.Pos(), n.End(), false)
		case *syntax.Stmt:
			switch x := n.Cmd.(type) {
			case *syntax.CallExpr, *syntax.DeclClause, *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause:
				span(x.Pos(), x.End(), true)
				for _, r := range n.Redirs {
					span(r.Pos(), r.Word.End(), true)
					if r.Hdoc != nil && len(r.Hdoc.Parts) > 0 {
						span(r.Hdoc.Pos(), r.Hdoc.End(), true)
					}
				}
				if call, ok := x.(*syntax.CallExpr); ok {
					at := int(n.Pos().Offset())
					s.stmts[at] = n
					s.globs[at] = globbed(call, n.Redirs)
				}
			}
		}
		return true
	})
	switch {
	case defined:
		s.lost = "the line defines a function, which may run that text"
	case holdsPush(string(rest)):
		s.lost = "that text is outside a command the gate can follow, as in a loop's list"
	}
	if s.lost != "" {
		return s
	}
	// unsafe says why no text on this line can be accounted for, if any
	// command holds some.
	unsafe := ""
	for _, cmd := range c.cmds {
		if len(cmd.words) == 0 {
			if s.variableHolds(cmd) {
				s.lost = "the line sets a variable that may hold that text, or that changes what a command runs"
				return s
			}
			continue
		}
		name := cmd.name()
		s.cmds[cmd.at] = cmd
		switch {
		case shellState[name]:
			unsafe = fmt.Sprintf("`%s` runs code in the shell itself, which may move where later commands write", name)
		case (name == "source" || name == ".") && (cmd.stdin() != "" || slices.Contains(cmd.dyn, true) || s.globs[cmd.at] || strings.ContainsAny(cmd.raw, "<>")):
			unsafe = "`source` runs code the line gives it in the shell itself"
		case cmd.dyn[0] && dynamicName(cmd.words[0]):
			unsafe = fmt.Sprintf("an expansion names the command `%s`, which may be that text", report.Printable(cmd.words[0]))
		}
		if !quietCommand(cmd, cmd.stdin()) && !testSyntax[name] {
			s.sinks = append(s.sinks, cmd)
		}
	}
	// plain are the commands whose output goes where their own
	// redirections say, and then where the commands in after send it: a
	// simple command at the top level, in a list joined by && or ||, or in
	// a compound command (a loop, a block) whose own output is not
	// redirected. In a pipeline, the commands after it are those that read
	// it, while each only reads its stdin as text; in a command
	// substitution among a command's arguments, that command, which gets
	// the output as an argument. Any other command (in a redirected block,
	// in a substitution that sets a variable) may put its output where the
	// gate does not read.
	plain := map[int]bool{}
	after := map[int][]*shellCmd{}
	var mark func(st *syntax.Stmt, then []*shellCmd)
	markAll := func(stmts []*syntax.Stmt, then []*shellCmd) {
		for _, st := range stmts {
			mark(st, then)
		}
	}
	mark = func(st *syntax.Stmt, then []*shellCmd) {
		if st.Coprocess {
			return
		}
		at := int(st.Pos().Offset())
		switch x := st.Cmd.(type) {
		case *syntax.CallExpr:
			plain[at], after[at] = true, then
			holder := s.cmds[at]
			if holder == nil {
				return
			}
			for _, arg := range x.Args {
				syntax.Walk(arg, func(n syntax.Node) bool {
					subst, ok := n.(*syntax.CmdSubst)
					if !ok {
						return true
					}
					markAll(subst.Stmts, append([]*shellCmd{holder}, then...))
					return false
				})
			}
		case *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause:
			plain[at], after[at] = true, then
		case *syntax.BinaryCmd:
			if x.Op == syntax.AndStmt || x.Op == syntax.OrStmt {
				mark(x.X, then)
				mark(x.Y, then)
				return
			}
			rest := slices.Clone(then)
			for _, member := range slices.Backward(pipeline(st)) {
				cmd := s.cmds[int(member.Pos().Offset())]
				if _, ok := member.Cmd.(*syntax.CallExpr); !ok || cmd == nil {
					break
				}
				mark(member, slices.Clone(rest))
				if !inertCommand(cmd) {
					break
				}
				rest = append(rest, cmd)
			}
		default:
			if slices.ContainsFunc(st.Redirs, func(r *syntax.Redirect) bool { return !readsOnly(r.Op) }) {
				// { ...; } > file, done >&3.
				return
			}
			switch x := x.(type) {
			case *syntax.Block:
				markAll(x.Stmts, then)
			case *syntax.Subshell:
				markAll(x.Stmts, then)
			case *syntax.IfClause:
				for clause := x; clause != nil; clause = clause.Else {
					markAll(clause.Cond, then)
					markAll(clause.Then, then)
				}
			case *syntax.WhileClause:
				markAll(x.Cond, then)
				markAll(x.Do, then)
			case *syntax.ForClause:
				markAll(x.Do, then)
			case *syntax.CaseClause:
				for _, item := range x.Items {
					markAll(item.Stmts, then)
				}
			case *syntax.TimeClause:
				if x.Stmt != nil {
					mark(x.Stmt, then)
				}
			}
		}
	}
	markAll(file.Stmts, nil)
	// prints is the files the output of a command that only prints may go
	// to, whether the gate can read them, and whether git or gh get it.
	prints := func(cmd *shellCmd) (files []string, known, kept bool) {
		if !plain[cmd.at] {
			return nil, false, false
		}
		for _, w := range append([]*shellCmd{cmd}, after[cmd.at]...) {
			out, ok := s.printsTo(w)
			if !ok {
				return nil, false, false
			}
			files = append(files, out...)
			kept = kept || w.name() == "git" || w.name() == "gh"
		}
		return files, true, kept
	}
	held := false
	for _, cmd := range c.cmds {
		if len(cmd.words) == 0 || !holds(cmd) {
			continue
		}
		held = true
		name := cmd.name()
		if declarations[name] {
			s.lost = "the line sets a variable that may hold that text, or that changes what a command runs"
			return s
		}
		out, known, kept := prints(cmd)
		if !known {
			s.lost = fmt.Sprintf("the gate cannot read where `%s` puts that text", report.Printable(name))
			return s
		}
		s.files = union(s.files, out)
		s.kept = s.kept || kept
	}
	if !held {
		return s
	}
	if unsafe != "" {
		s.lost = unsafe
		return s
	}
	// The text may go on from where it is: a command may read a file that
	// holds it, or what git keeps, and write it to another. A command reads
	// such a file when its text names one (see mentions), when it reads
	// files it does not name, or when it is not known to only print: a
	// program may read any file. Its output then holds the text too.
	for round := 0; ; round++ {
		grown, kept := s.files, s.kept
		for _, cmd := range c.cmds {
			tainted := slices.ContainsFunc(s.files, func(f string) bool { return s.mentions(cmd, f) })
			if len(cmd.words) == 0 {
				if tainted {
					// $(< notes.txt), or a loop that reads the file.
					s.lost = "the line reads the file that text is in where the gate does not follow it"
					return s
				}
				continue
			}
			name := cmd.name()
			gitish, only := name == "git" || name == "gh", printer(cmd) || quietBuiltins[name] && !cmd.byUnknownPath() || testSyntax[name]
			kept = kept || gitish && tainted
			reads := tainted || gitish && (s.kept || len(s.files) > 0)
			if reads && !only && (gitish || inertCommand(cmd)) || gitish && tainted && s.optionNames(cmd) {
				// sort -o run.sh notes.txt, sed 'w run.sh' notes.txt, git
				// log --output=run.sh, gh release download -O run.sh, git
				// ls-remote --exec='sh notes.txt'.
				s.lost = fmt.Sprintf("`%s` may copy that text to a file the gate does not see", report.Printable(name))
				return s
			}
			switch {
			case tainted, gitish && (s.kept || len(s.files) > 0):
			case len(s.files) > 0 && (walkers[name] || cmd.pipe || !only):
			default:
				continue
			}
			out, known := s.redirFiles(cmd)
			if only {
				out, known, _ = prints(cmd)
			}
			if !known {
				s.lost = fmt.Sprintf("the gate cannot read where `%s` puts what it prints, which may be that text", report.Printable(name))
				return s
			}
			grown = union(grown, out)
			args := cmd.args()
			if i, ok := gitSubcommand(args); name == "git" && ok && i < len(args.vals) && args.vals[i] == "mv" {
				// git mv notes.txt run.sh renames the file.
				if slices.Contains(args.dyn, true) || s.globs[cmd.at] {
					s.lost = "the gate cannot read what `git mv` renames"
					return s
				}
				grown = union(grown, slices.DeleteFunc(slices.Clone(args.vals[i+1:]), func(a string) bool { return strings.HasPrefix(a, "-") }))
			}
		}
		if len(grown) == len(s.files) && kept == s.kept {
			break
		}
		if round == 8 {
			s.lost = "the line copies that text from file to file more often than the gate follows"
			return s
		}
		s.files, s.kept = grown, kept
	}
	// Interpreter code that starts no process may still copy a file it
	// names, or any file when the line gives the code. A script that was
	// there before is not read.
	for _, cmd := range c.cmds {
		if len(cmd.words) == 0 || inertCommand(cmd) || !quietCommand(cmd, cmd.stdin()) || quietBuiltins[cmd.name()] && !cmd.byUnknownPath() {
			continue
		}
		if slices.ContainsFunc(s.files, func(f string) bool { return s.mayRunFile(cmd, f) }) {
			s.lost = fmt.Sprintf("`%s` may copy that text to a file the gate does not see", report.Printable(cmd.name()))
			return s
		}
	}
	if s.kept && gitDirPath.MatchString(filepath.ToSlash(line)) {
		s.lost = "git keeps that text under .git, which the line names"
	}
	return s
}

// pipeline is the commands of a pipeline, first to last.
func pipeline(st *syntax.Stmt) []*syntax.Stmt {
	if b, ok := st.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) && !st.Negated {
		return append(pipeline(b.X), pipeline(b.Y)...)
	}
	return []*syntax.Stmt{st}
}

// readsOnly reports whether a redirection gives a command its input.
func readsOnly(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrIn, syntax.DplIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return true
	}
	return false
}

// globbed reports whether a simple command has an unquoted glob or brace
// among its arguments or redirections: *.txt, notes.{txt,sh}.
func globbed(call *syntax.CallExpr, redirs []*syntax.Redirect) bool {
	glob := func(w *syntax.Word) bool {
		if w == nil {
			return false
		}
		if syntax.SplitBraces(&syntax.Word{Parts: slices.Clone(w.Parts)}) {
			return true
		}
		return slices.ContainsFunc(w.Parts, func(p syntax.WordPart) bool {
			switch p := p.(type) {
			case *syntax.Lit:
				return strings.ContainsAny(p.Value, "*?[")
			case *syntax.ExtGlob:
				return true
			}
			return false
		})
	}
	for i, w := range call.Args {
		if i > 0 && glob(w) {
			return true
		}
	}
	return slices.ContainsFunc(redirs, func(r *syntax.Redirect) bool {
		// A heredoc's word is its delimiter, and a here-string's is text.
		return r.Op != syntax.Hdoc && r.Op != syntax.DashHdoc && r.Op != syntax.WordHdoc && glob(r.Word)
	})
}

// holds reports whether a command carries text that may make a push. For a
// git command whose subcommand is known to run none of its arguments, the
// words up to it are no such text: git stash push carries none, while git
// commit -m "run git push" does. Any other git command is judged whole: git
// subtree push is a push, git config alias.p push makes one, and git
// for-each-repo push runs one.
func holds(cmd *shellCmd) bool {
	if args := cmd.args(); cmd.name() == "git" && inertCommand(cmd) {
		if i, ok := gitSubcommand(args); ok && i < len(args.vals) && gitQuiet[args.vals[i]] {
			text := strings.Join(slices.Concat(cmd.assigns, args.vals[i+1:], cmd.redirs), " ") + "\n" + cmd.stdin()
			return gitWord.MatchString(text) || ghPRCreate.MatchString(text) || interpreterPush.MatchString(text)
		}
	}
	return holdsPush(cmd.raw + "\n" + cmd.stdin())
}

// variableHolds reports whether a command with no words puts text that may
// make a push where the gate cannot follow it: an assignment whose value
// holds it outside a command substitution (the command in one is judged on
// its own), or the redirections of a compound command.
func (s *carriedScan) variableHolds(cmd *shellCmd) bool {
	if slices.ContainsFunc(cmd.assigns, func(a string) bool { return namesPush(a) || steersCommands(a) }) || holdsPush(cmd.stdin()) {
		return true
	}
	st := s.stmts[cmd.at]
	call, ok := (*syntax.CallExpr)(nil), false
	if st != nil {
		call, ok = st.Cmd.(*syntax.CallExpr)
	}
	if !ok || len(call.Args) > 0 {
		return holdsPush(cmd.raw)
	}
	start := int(call.Pos().Offset())
	text := []byte(s.col.src[start:call.End().Offset()])
	syntax.Walk(call, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			for i := int(n.Pos().Offset()) - start; i < int(n.End().Offset())-start && i < len(text); i++ {
				text[i] = ' '
			}
			return false
		}
		return true
	})
	return holdsPush(string(text))
}

// reaches reports whether text that may make a push, held by a command that
// does not run it, may reach a command that could, and how: sink, or with a
// nil sink any command of the line that is not quiet.
func (s *carriedScan) reaches(sink *shellCmd) (string, bool) {
	if s.lost != "" {
		return s.lost, true
	}
	sinks := s.sinks
	if sink != nil {
		// The same command as this scan read it, where it did.
		if cmd := s.cmds[sink.at]; cmd != nil && len(cmd.words) == len(sink.words) {
			sink = cmd
		}
		sinks = []*shellCmd{sink}
	}
	for _, f := range s.files {
		name := report.Printable(f)
		if len(sinks) > 0 && !plainDocument(f) {
			return fmt.Sprintf("that text may be written to %s, which is no plain document (.md, .txt, .log), so a program the line runs may load it", name), true
		}
		for _, e := range sinks {
			if s.mayRunFile(e, f) {
				return fmt.Sprintf("that text may be written to %s, which `%s` names or may run", name, report.Printable(e.name())), true
			}
		}
	}
	return "", false
}

// carriedReaches reports whether text on a line that may make a push, held
// by a command that does not run it, may reach a command that could.
func carriedReaches(line string) bool {
	_, ok := scanCarried(line).reaches(nil)
	return ok
}

// sedPrints are the sed options that leave it printing to its stdout.
var sedPrints = map[string]bool{
	"-n": true, "-E": true, "-r": true, "-e": true, "-nE": true, "-En": true, "-nr": true, "-rn": true, "-ne": true,
	"--quiet": true, "--silent": true, "--regexp-extended": true,
}

// printer reports whether a command only prints the text it is given or
// reads, to its stdout: echo, printf, the readers and search tools with no
// option that writes a file, sed with no script that may, and the git and
// gh commands that write no file from text.
func printer(cmd *shellCmd) bool {
	if cmd.unsure || !inertCommand(cmd) {
		return false
	}
	name, args := cmd.name(), cmd.args().vals
	switch {
	case name == "echo", plainReaders[name]:
		return true
	case name == "printf":
		// printf -v name puts the text in a variable.
		return !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "-v") })
	case name == "git":
		return writesNone(cmd)
	case name == "gh":
		// gh release download -O run.sh, gh run download -D dir, gh repo
		// clone.
		return writesNone(cmd) && !slices.ContainsFunc(args, func(a string) bool {
			return a == "download" || a == "clone" || a == "checkout" || strings.HasPrefix(a, "-O") || strings.HasPrefix(a, "--output") ||
				strings.HasPrefix(a, "-D") || strings.HasPrefix(a, "--dir")
		})
	case name == "sed":
		// -i edits a file, -f runs a script file, and the w command and
		// flag write one: an option other than the few that only change
		// what is printed, or a w anywhere, is not read further.
		return !slices.ContainsFunc(args, func(a string) bool {
			return strings.ContainsAny(a, "wW") || strings.HasPrefix(a, "-") && !sedPrints[a]
		})
	case searchCommands[name]:
		// rg --pre runs a command on each file.
		return !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--pre") })
	}
	return false
}

// printsTo is the files the output of a command that only prints goes to,
// and whether the gate can read them: where its redirections say, and
// nowhere for a test or a builtin that changes no file. Any other command
// may write anywhere.
func (s *carriedScan) printsTo(cmd *shellCmd) ([]string, bool) {
	name := cmd.name()
	if len(cmd.words) == 0 || len(cmd.assigns) > 0 {
		return nil, false
	}
	if testSyntax[name] {
		return nil, true
	}
	if !printer(cmd) && !(quietBuiltins[name] && !cmd.byUnknownPath()) {
		return nil, false
	}
	return s.redirFiles(cmd)
}

// redirFiles is the files a simple command's redirections send its output
// to, and whether the gate can read them all.
func (s *carriedScan) redirFiles(cmd *shellCmd) ([]string, bool) {
	st := s.stmts[cmd.at]
	if st == nil {
		// A test or a declaration: its redirections are not read.
		return nil, len(cmd.redirs) == 0
	}
	var files []string
	for _, r := range st.Redirs {
		switch r.Op {
		case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll, syntax.DplOut:
		default:
			if readsOnly(r.Op) {
				continue
			}
			return nil, false
		}
		if r.N != nil && r.N.Value != "1" && r.N.Value != "2" {
			// 3> file opens a descriptor a later command may write to.
			return nil, false
		}
		text, dyn := s.col.word(r.Word)
		if r.Op == syntax.DplOut && !dyn && (text == "1" || text == "2" || text == "-") {
			continue
		}
		if r.Op == syntax.DplOut && isDigits(text) || dyn && dynamicName(text) || s.globs[cmd.at] {
			// >&3 after exec 3> file, > "$f", > >(sh): any file.
			return nil, false
		}
		if !noFile[filepath.ToSlash(text)] {
			files = append(files, text)
		}
	}
	return files, true
}

// dynamicName reports whether the last element of a path the shell expands
// may be any name: $f, $dir/$name, $(ls ./ | head -1), ${f##*/}. In
// "$S/run.sh" only the directory is unknown. An expansion that ends after
// the last slash leaves one of its characters there.
func dynamicName(word string) bool {
	word = filepath.ToSlash(word)
	tail := word[strings.LastIndexByte(word, '/')+1:]
	return tail == "" || strings.ContainsAny(tail, "$`(){}|;&<> \t\n\"'\\")
}

// mentions reports whether a command's text may name a file: its words,
// redirections, assignments and what it reads from a heredoc or here-string
// hold the file's base name, whatever its case, a glob or a brace, or an
// expansion that may be any name. Quoted text counts as much as words do:
// it may be code for another program, or go into a file one runs.
func (s *carriedScan) mentions(cmd *shellCmd, file string) bool {
	base := strings.ToLower(path.Base(path.Clean(filepath.ToSlash(file))))
	if base == "." || base == "/" || base == ".." || s.globs[cmd.at] {
		return true
	}
	text := cmd.raw + "\n" + cmd.stdin()
	if name := cmd.name(); name == "[" || testSyntax[name] {
		// The brackets of a test are no glob.
		text = strings.Join(slices.Concat(cmd.words[1:], cmd.redirs), " ")
	}
	if strings.Contains(strings.ToLower(filepath.ToSlash(text)), base) || strings.ContainsAny(text, "*?[") || braceList.MatchString(text) ||
		strings.ContainsAny(cmd.stdin(), "$`") {
		return true
	}
	return slices.ContainsFunc(slices.Concat(cmd.words, cmd.redirs, cmd.assigns), func(w string) bool {
		return strings.ContainsAny(w, "$`") && dynamicName(w)
	})
}

// optionNames reports whether an option of a command holds the name of a
// file that text is in, as code a git option runs may.
func (s *carriedScan) optionNames(cmd *shellCmd) bool {
	return slices.ContainsFunc(cmd.words[1:], func(w string) bool {
		return strings.HasPrefix(w, "-") && slices.ContainsFunc(s.files, func(f string) bool {
			return strings.Contains(strings.ToLower(filepath.ToSlash(w)), strings.ToLower(path.Base(filepath.ToSlash(f))))
		})
	})
}

// mayRunFile reports whether a command that may run a file could run this
// one: a plain document, which nothing loads unless told to.
func (s *carriedScan) mayRunFile(cmd *shellCmd, file string) bool {
	if len(cmd.words) == 0 {
		return s.mentions(cmd, file)
	}
	name := cmd.name()
	args := cmd.args()
	runs := func(w string) bool {
		w = path.Base(filepath.ToSlash(w))
		return w == "eval" || shells[w] || interpreter(w) || sweepers[w]
	}
	switch {
	case sweepers[name], name == "eval":
		return true
	case shells[name]:
		if _, _, inline, script, _ := codeArgs(args, shellCodeOption, "oO", map[string]bool{"--rcfile": true, "--init-file": true}, false); inline || !script {
			// Code from -c or stdin may name the file in any form.
			return true
		}
	case interpreter(name):
		if _, _, inline, script, _ := codeArgs(args, interpreterCodeOption(name), interpreterValueShort(name), interpreterValueLong, true); inline || !script || preloadsCode(name, args.vals) {
			return true
		}
	case slices.ContainsFunc(args.vals, runs):
		// sudo sh -c ..., ionice bash -c ..., env python3 x.py: read as
		// code the line gives.
		return true
	}
	return s.mentions(cmd, file)
}

// carriedHint says, for a command line the gate read as a push though no
// command on it is one in its own words, that text made it one, why, and
// what to do if the line pushes nothing; "" for any other line, and for one
// whose text is code a command runs (bash -c 'git push').
func carriedHint(command string) string {
	cmds, err := parseShell(command, false)
	if err != nil {
		// The commands after the error are unread: one may be a push.
		return ""
	}
	for _, cmd := range cmds {
		if len(cmd.words) == 0 {
			continue
		}
		name := cmd.name()
		if pushWords(name, cmd.args().vals) || gitPush.MatchString(cmd.masked) || ghPRCreate.MatchString(cmd.masked) ||
			unreadSubcommand(cmd) || name == "git" && pipedPush.MatchString(cmd.masked) || cmd.dyn[0] && slices.Contains(cmd.words, "push") {
			// A push in a command's own words, or one a git command or
			// an expansion may make: git subtree push, git $O push, $G
			// push.
			return ""
		}
	}
	why, fix := "", "run its commands as separate command lines"
	if i := slices.IndexFunc(cmds, func(cmd *shellCmd) bool {
		name := cmd.name()
		return len(cmd.words) > 0 && !inertCommand(cmd) && !runsCode(name) && !declarations[name] && !testSyntax[name] && !quietBuiltins[name] &&
			namesPush(cmd.raw+"\n"+cmd.stdin())
	}); i >= 0 {
		// A program the gate does not know holds the text itself.
		name := report.Printable(cmds[i].name())
		why = fmt.Sprintf("`%s` is given that text and may run it", name)
		fix = fmt.Sprintf("give `%s` that text from a file, written on a separate command line", name)
	} else if pushScan(command, 0, false) {
		// Code a shell or an interpreter runs.
		return ""
	} else if why, _ = scanCarried(command).reaches(nil); why == "" {
		return ""
	}
	return fmt.Sprintf("no command on this line is a push in its own words: the gate read one in text on it (a heredoc, a quoted argument), and %s. If the line pushes nothing, %s", why, fix)
}
