package cli

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"mvdan.cc/sh/v3/syntax"
)

// A push often runs in a directory a variable the same line sets names:
// W=/other/checkout; cd $W && git push. literalVars finds the uses of such a
// variable whose value the line alone fixes, so the gate can judge that
// directory instead of refusing it as one that depends on the shell.
//
// It is deliberately narrow, as a wrong value lets an unchecked tree through.
// A variable counts only when the line assigns it exactly once, and that
// assignment is a plain literal (no expansion, no tilde, no backslash, no
// $'...') in a statement of its own at the top level of the line, or first
// in a top-level && list, so it always runs before what follows it. Any
// other mention of the name refuses it: an assignment in a function,
// subshell, loop or branch, a prefix assignment (W=x cmd), export, read,
// unset, printf -v, a for loop's variable, a modifier (${W:-x}, ${W%/},
// ${#W}), and a name in any word or quoted text, as the shell joins it
// (read W'X'), which may be code another command runs.
//
// A line that may set a variable whose name this cannot read refuses them
// all: a command that sets variables by name (read, printf, unset, export)
// with an expansion in its words (read "$N"), or run by an expansion ($cmd);
// declare, typeset or local, which make namerefs; arithmetic, which assigns
// ($((N=1)), ((N)), let, [[ N -eq 1 ]], ${a[N=1]}); indirection (${!N},
// zsh's ${(P)N}); an array assignment, which zsh may tie to another name;
// and any mention of IFS, which may split a value.

// literalVars maps each use of a variable the top-level statements fix to a
// literal to that literal: the uses after the assignment, as $W or ${W}.
func literalVars(c *cmdCollector, stmts []*syntax.Stmt) map[*syntax.ParamExp]string {
	if strings.Contains(c.src, "IFS") {
		return nil
	}
	// The assignments the line may rely on: alone, or first in a list,
	// at the top level.
	plain := map[*syntax.Assign]bool{}
	for _, s := range stmts {
		for {
			if s.Background || s.Negated || len(s.Redirs) > 0 {
				break
			}
			if b, ok := s.Cmd.(*syntax.BinaryCmd); ok && b.Op == syntax.AndStmt {
				// The first command of a list always runs, and what
				// follows && only once the assignment took (not to a
				// readonly W). After || it runs only when it failed.
				s = b.X
				continue
			}
			if call, ok := s.Cmd.(*syntax.CallExpr); ok && len(call.Args) == 0 {
				for _, a := range call.Assigns {
					plain[a] = true
				}
			}
			break
		}
	}
	type variable struct {
		value   string
		end     int
		assigns int
		refused bool
		uses    []*syntax.ParamExp
	}
	vars := map[string]*variable{}
	// all says the line may set a variable whose name this cannot read.
	all := false
	get := func(name string) *variable {
		v := vars[name]
		if v == nil {
			v = &variable{}
			vars[name] = v
		}
		return v
	}
	// mention refuses every name a word or quoted text holds.
	mention := func(text string) {
		for _, name := range strings.FieldsFunc(text, func(r rune) bool { return !isNameRune(r) }) {
			get(name).refused = true
		}
		// printf -vW, read -aW: an option cluster may end in a name.
		if strings.HasPrefix(text, "-") {
			for i := 1; i < len(text); i++ {
				get(text[i:]).refused = true
			}
		}
	}
	var visit func(n syntax.Node) bool
	visit = func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Assign:
			if n.Name == nil {
				return true
			}
			v := get(n.Name.Value)
			v.assigns++
			value, ok := literalValue(c, n)
			if n.Array != nil {
				// manpath=(...): zsh ties an array to a scalar of
				// another name (MANPATH).
				all = true
			}
			if n.Index != nil {
				// a[N=1]=x: the index is arithmetic.
				all = true
			}
			if !plain[n] || !ok {
				v.refused = true
			}
			v.value, v.end = value, int(n.End().Offset())
			if plain[n] && ok {
				// A plain literal names nothing: with no nameref
				// on the line, W=/tmp/W is a path.
				return false
			}
			// The name is handled; its value is read as any
			// other code: X=$((N)) assigns too.
			if n.Value != nil {
				syntax.Walk(n.Value, visit)
			}
			if n.Array != nil {
				syntax.Walk(n.Array, visit)
			}
			return false
		case *syntax.ParamExp:
			if n.Excl || n.Flags != nil || n.NestedParam != nil || n.Index != nil || n.Slice != nil {
				// Indirection, or arithmetic in an index or slice.
				all = true
			}
			if n.Param == nil {
				return true
			}
			v := get(n.Param.Value)
			if !plainExpansion(n) {
				v.refused = true
				return true
			}
			v.uses = append(v.uses, n)
			return false
		case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause, *syntax.CStyleLoop:
			all = true
		case *syntax.BinaryTest:
			switch n.Op {
			case syntax.TsEql, syntax.TsNeq, syntax.TsLeq, syntax.TsGeq, syntax.TsLss, syntax.TsGtr:
				// [[ N -eq 1 ]] evaluates N as arithmetic.
				all = true
			}
		case *syntax.DeclClause:
			switch n.Variant.Value {
			case "export", "readonly":
				for _, a := range n.Args {
					if a.Name == nil && a.Value != nil {
						// export "$N=x", export -n: a name or
						// option as a word.
						text, dyn := c.word(a.Value)
						if dyn {
							all = true
						} else {
							mention(text)
						}
					}
				}
			default:
				// declare -n, typeset, local: may make a nameref.
				all = true
			}
		case *syntax.CallExpr:
			// Each word as the shell joins it: read W'X' reads W X.
			// A word with an expansion holds its text as written,
			// whose literal parts the walk reads.
			setter := false
			for i, w := range n.Args {
				text, dyn := c.word(w)
				if !dyn {
					mention(text)
				}
				if i == 0 && dyn {
					// $cmd may be read.
					all = true
				}
				if !dyn && setterCommands[path.Base(filepath.ToSlash(text))] {
					setter = true
				}
				if namerefCommands[text] || callbackCommands[text] || inShellCode[text] && (text != "." || i == 0) {
					// A nameref, or code this shell runs
					// (source /tmp/vars, mapfile -C code) that
					// may set any; a later . is a path (git add .).
					all = true
				}
			}
			if setter && slices.ContainsFunc(n.Args, func(w *syntax.Word) bool {
				text, dyn := c.word(w)
				// read "$N", read WOR{K,X}, read W*, read ~: a name
				// this cannot read, or one a brace, glob or tilde
				// makes.
				return dyn || strings.ContainsAny(text, "{}*?[]~") || c.mayExpandToDotFile(w)
			}) {
				all = true
			}
		}
		return mentions(n, mention)
	}
	for _, s := range stmts {
		syntax.Walk(s, visit)
	}
	if all {
		return nil
	}
	out := map[*syntax.ParamExp]string{}
	for name, v := range vars {
		if v.refused || v.assigns != 1 || shellSetVars[name] || strings.HasPrefix(name, "BASH") {
			continue
		}
		for _, use := range v.uses {
			if int(use.Pos().Offset()) >= v.end {
				out[use] = v.value
			}
		}
	}
	return out
}

// mentions passes the text of a literal or single-quoted node to mention, and
// says whether to walk on.
func mentions(n syntax.Node, mention func(string)) bool {
	switch n := n.(type) {
	case *syntax.Lit:
		mention(n.Value)
	case *syntax.SglQuoted:
		mention(n.Value)
	}
	return true
}

// literalValue is an assignment's value when it is a plain literal the gate
// can read as the shell does, as a directory: only plain text, in single or
// double quotes or none, with no expansion, tilde, backslash or glob, not
// empty and not an option.
func literalValue(c *cmdCollector, a *syntax.Assign) (string, bool) {
	if a.Append || a.Naked || a.Index != nil || a.Array != nil || a.Value == nil {
		return "", false
	}
	for _, p := range a.Value.Parts {
		switch p := p.(type) {
		case *syntax.Lit:
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			for _, q := range p.Parts {
				if _, ok := q.(*syntax.Lit); !ok {
					return "", false
				}
			}
		default:
			return "", false
		}
	}
	value, dyn := c.word(a.Value)
	if dyn || value == "" || strings.HasPrefix(value, "-") || strings.ContainsFunc(value, func(r rune) bool { return !pathRune(r) }) {
		return "", false
	}
	// The source must not hold a backslash either: the value is read as
	// written.
	if strings.Contains(c.text(a.Value), `\`) {
		return "", false
	}
	return value, true
}

// pathRune is a character a literal directory may hold: letters, digits,
// blanks, and punctuation no shell or the gate reads specially.
func pathRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || strings.ContainsRune("_./-+,@%:=", r)
}

// isNameRune is a character of a shell variable name.
func isNameRune(r rune) bool {
	return r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// plainExpansion reports whether a parameter expansion is $W or ${W}, with no
// modifier.
func plainExpansion(p *syntax.ParamExp) bool {
	return p.Flags == nil && !p.Excl && !p.Length && !p.Width && !p.IsSet && p.NestedParam == nil && p.Index == nil &&
		len(p.Modifiers) == 0 && p.Slice == nil && p.Repl == nil && p.Names == 0 && p.Exp == nil
}

// shellSetVars are variables the shell itself sets or reads as it runs, which
// a plain assignment may not fix: cd sets PWD and OLDPWD, and zsh ties cdpath
// to CDPATH.
var shellSetVars = map[string]bool{
	"PWD": true, "OLDPWD": true, "CDPATH": true, "cdpath": true, "HOME": true, "IFS": true,
	"RANDOM": true, "SRANDOM": true, "SECONDS": true, "LINENO": true, "EPOCHSECONDS": true, "EPOCHREALTIME": true,
	"PPID": true, "UID": true, "EUID": true, "GROUPS": true, "HISTCMD": true, "DIRSTACK": true, "FUNCNAME": true,
	"SHELLOPTS": true, "REPLY": true, "OPTARG": true, "OPTIND": true, "PIPESTATUS": true, "COLUMNS": true, "LINES": true,
	"dirstack": true, "pwd": true, "path": true, "fpath": true, "psvar": true,
	// $_ is the last command's last argument; the rest are set by read,
	// mapfile, coproc, =~ and zsh as commands run.
	"_": true, "MAPFILE": true, "COPROC": true, "MATCH": true, "MBEGIN": true, "MEND": true,
	"match": true, "mbegin": true, "mend": true, "argv": true, "status": true, "pipestatus": true, "ERRNO": true,
	// zsh ties these scalars to arrays of another name, and read -A sets
	// reply.
	"PATH": true, "FPATH": true, "MANPATH": true, "MODULE_PATH": true, "MAILPATH": true, "PSVAR": true,
	"manpath": true, "module_path": true, "mailpath": true, "reply": true,
}

// setterCommands are the commands that set a variable a word names, in bash
// or zsh, or run code that may.
var setterCommands = map[string]bool{
	"read": true, "mapfile": true, "readarray": true, "printf": true, "print": true, "getopts": true,
	"wait": true, "unset": true, "export": true, "readonly": true, "declare": true, "typeset": true,
	"local": true, "nameref": true, "let": true, "set": true, "eval": true, "source": true, ".": true,
	"trap": true, "alias": true, "vared": true, "zparseopts": true, "zstyle": true, "sysread": true,
	"integer": true, "float": true, "zstat": true, "strftime": true, "zregexparse": true, "zle": true,
}

// callbackCommands are commands that may run code they are given in this
// shell, as mapfile -C does, which may set any variable.
var callbackCommands = map[string]bool{
	"mapfile": true, "readarray": true, "zstyle": true, "zle": true, "bind": true, "complete": true,
	"compgen": true, "sched": true, "enable": true, "fc": true, "autoload": true, "compdef": true,
}

// namerefCommands are the commands that may make a nameref, through which a
// plain assignment sets another variable.
var namerefCommands = map[string]bool{"declare": true, "typeset": true, "local": true, "nameref": true}
