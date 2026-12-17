package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestGateCarriedText covers text that names a push on a line that runs a
// program the gate does not know: it is a push only where a command can run
// it (#414).
func TestGateCarriedText(t *testing.T) {
	notes := "cat > notes.txt <<'EOF'\nRun git push when you are done.\nEOF\n"
	prose := "cat > notes.txt <<'EOF'\nOne allows only a list of safe git options, the other accepts any push.\nEOF\n"
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		// A heredoc of notes, and a program that does not read them.
		{prose + "show report", false},
		{prose + "/opt/x/show.sh report", false},
		{notes + "show report", false},
		{notes + "python3 /opt/x/show.py", false},
		{notes + "bash /opt/x/show.sh", false},
		{notes + "make report", false},
		{notes + "go test ./...", false},
		{notes + "git status", false},
		// A command run by an expansion may be the file.
		{prose + "tool=/opt/x/show.sh; $tool report", true},
		// Words that name no push across two commands, or in a comment.
		{"git status; go build ./cmd/push", false},
		{"git log --oneline -3 && npm test -- push", false},
		{"git checkout -q -b fix-gate-push && npm test", false},
		{"git fetch origin && scripts/pre-push-gate.sh", false},
		{"# git then push later\ngo test ./...", false},
		// git stash push is no push, whatever runs after it.
		{"git stash push -q -m wip && cargo test", false},
		{"git stash push -- src 2>&1 | tail -2; cargo fmt --check", false},
		// Text git and gh keep, or that goes to the terminal.
		{`git add -A && git commit -m "Tighten the push gate" && go test ./...`, false},
		{`git commit -q -m "Explain git push" && slopcop check --base origin/master`, false},
		{"git commit -q -F - <<'EOF'\nExplain git push\nEOF\ngo test ./...", false},
		{"git commit -q -m \"$(cat <<'EOF'\nExplain git push\nEOF\n)\" && go test ./...", false},
		{`gh issue create --title x --body "Run git push when done" && make lint`, false},
		{"gh pr comment 1 --body \"$(cat <<'EOF'\nRun git push when done.\nEOF\n)\" && make lint", false},
		{`echo "remember to git push" && make build`, false},
		{"grep -rn 'git push' docs; go vet ./...", false},
		{`ps aux | grep -E "git push|pre-push" | grep -v grep | head; make status`, false},
		// A plain document in a directory the shell names.
		{"cat > \"$TMPDIR/body.md\" <<'EOF'\nRun git push when done.\nEOF\nmake report", false},
		{"S=/tmp/s; cat > $S/notes.txt <<'EOF'\ngit push origin HEAD\nEOF\n$S/run.sh \"$S/out\"", false},
		// A command that names the document, or may, can run it.
		{notes + "sh notes.txt", true},
		{notes + "bash -x ./notes.txt", true},
		{notes + "source notes.txt", true},
		{notes + ". ./notes.txt", true},
		{notes + "chmod +x notes.txt && ./notes.txt", true},
		{notes + "make -f notes.txt deploy", true},
		{notes + "awk '{system($0)}' notes.txt", true},
		{notes + "sh < notes.txt", true},
		{notes + "cat notes.txt | sh", true},
		{notes + "eval \"$(cat notes.txt)\"", true},
		{notes + "bash -c 'sh notes.txt'", true},
		{notes + "sh \"$f\"", true},
		{notes + "for f in *; do sh \"$f\"; done", true},
		{notes + "find . -type f -exec sh {} \\;", true},
		{notes + "xargs -a notes.txt -I{} sh -c '{}'", true},
		{notes + "S=/tmp/s; $S/run.sh notes.txt", true},
		// A quiet command may copy the document on, or a patch may write
		// any file.
		{notes + "cat notes.txt > /tmp/run.sh; sh /tmp/run.sh", true},
		{notes + "mv notes.txt /tmp/run; /tmp/run", true},
		{notes + "git apply notes.txt; ./deploy.sh", true},
		{notes + "x=$(cat notes.txt); show report", true},
		// Any other file may be loaded without being named.
		{"cat > Makefile <<'EOF'\ndeploy:\n\tgit push origin HEAD\nEOF\nmake deploy", true},
		{"cat > deploy.sh <<'EOF'\ngit push origin HEAD\nEOF\nnpm run deploy", true},
		{"cat > x_test.go <<'EOF'\nexec.Command(\"sh\", \"-c\", \"git push\")\nEOF\ngo test .", true},
		{"cat > .envrc <<'EOF'\ngit push origin HEAD\nEOF\nshow report", true},
		{"cat > .notes.md <<'EOF'\ngit push origin HEAD\nEOF\nshow report", true},
		{"cat > /tmp/body <<'EOF'\ngit push origin HEAD\nEOF\nshow report", true},
		// Where the text goes cannot be read.
		{"cat > \"$f\" <<'EOF'\ngit push\nEOF\nshow report", true},
		{"tee notes.txt <<'EOF'\ngit push\nEOF\nshow report", true},
		{"{ echo 'git push'; } > notes.txt; show report", true},
		{"sed -i 's/x/git push/' notes.txt; show report", true},
		{"echo 'git push' | tee notes.txt; show report", true},
		{notes + "f() { :; }; show report", true},
		{"x='git push'; show report", true},
		{"show 'git options and a push'", true},
	} {
		if got := pushCommand(tc.cmd); got != tc.want {
			t.Errorf("%q: got %v", tc.cmd, got)
		}
	}
}

// TestGateCarriedTextStaysAPush covers the ways text may reach a command
// without one command holding all of it, naming the file it is in, or
// printing it to a file the line names: each is still a push.
func TestGateCarriedTextStaysAPush(t *testing.T) {
	notes := "cat > notes.txt <<'EOF'\ngit push origin HEAD\nEOF\n"
	commit := "git commit -q --allow-empty -m 'git push origin HEAD'; "
	hops := notes
	for i, from := 0, "notes.txt"; i < 9; i++ {
		to := fmt.Sprintf("n%d.txt", i)
		if i == 8 {
			to = "run.sh"
		}
		hops += "cat " + from + " > " + to + "; "
		from = to
	}
	for _, cmd := range []string{
		// Text outside a simple command, or put together from parts.
		`for s in "go vet ./..." "go test ./..." "git push"; do $s || break; done`,
		`for c in "go vet" "git push"; do eval "$c"; done`,
		`for c in "git push"; do echo "$c" >> run.sh; done; sh run.sh`,
		`case x in x) c="git push";; esac; show report; $c`,
		`G="git -C /repo"; $G add -A && $G commit -m wip && $G push`,
		`GIT="git --no-pager"; $GIT push`,
		`g="git -C $PWD"; $g push origin HEAD`,
		`export G="git -C ."; $G push`,
		`c=(git -C .); "${c[@]}" push`,
		`G=git ; $G push`,
		`printf 'git ' > x.sh; printf 'push origin HEAD\n' >> x.sh; sh x.sh`,
		`A='git '; echo "${A}push origin HEAD" > x.sh; sh x.sh`,
		`printf -v c 'git push origin HEAD'; $c`,
		"while read -r c; do $c; done <<'EOF'\ngit push origin HEAD\nEOF\nshow report",
		// Output that is neither the terminal nor a file the line names.
		`exec 3> run.sh; echo 'git push origin HEAD' >&3; exec 3>&-; sh run.sh`,
		`exec > out.sh; echo 'git push origin HEAD'; sh out.sh`,
		`exec 3> >(sh); echo 'git push origin HEAD' >&3`,
		`echo 'git push origin HEAD' 3> run.sh >&3; sh run.sh`,
		`echo 'git push origin HEAD' > /dev/shm/run.sh; sh /dev/shm/run.sh`,
		`echo 'git push origin HEAD' > >(sh); show report`,
		`echo 'git push origin HEAD' > "${f/txt/sh}"; sh run.sh`,
		`{ echo 'git push origin HEAD'; } > notes.txt; sh *.txt`,
		// A file a command names by a glob, a brace, an expansion or its
		// directory, or in another case.
		notes + "sh *.txt",
		notes + "sh note?.txt",
		notes + "bash ./notes.t[x]t",
		notes + "source ./*.txt",
		notes + "chmod +x *.txt; ./n*",
		notes + "make -f *.txt deploy",
		notes + "sudo ./n*",
		notes + "mv notes.{txt,sh}; sh notes.sh",
		notes + "cp notes.{txt,sh} && bash notes.sh",
		notes + "cp *.txt /tmp/run.sh; sh /tmp/run.sh",
		notes + "cat *.txt > run.sh; sh run.sh",
		notes + "grep -rh push . > run.sh; sh run.sh",
		notes + "cp -r . /tmp/x; sh /tmp/x/n*",
		notes + `python3 -c "import shutil,glob; shutil.copy(glob.glob('*.txt')[0],'run.sh')"; sh run.sh`,
		notes + `sh "$(ls -t ./ | head -1)"`,
		notes + `for f in ./*.txt; do sh "${f##*/}"; done`,
		notes + "ionice bash -c 'for f in *; do sh $f; done'",
		notes + `php -r 'system(file_get_contents(glob("*.txt")[0]));'`,
		notes + "sh NOTES.TXT",
		// A document a tool loads without being told to.
		"cat > CMakeLists.txt <<'EOF'\nexecute_process(COMMAND git push origin HEAD)\nEOF\ncmake -B build",
		"cat > test_notes.txt <<'EOF'\n>>> import os; os.system(\"git push origin HEAD\")\n0\nEOF\npytest",
		"cat > testdata/script/push.txt <<'EOF'\nexec git push origin HEAD\nEOF\ngo test ./...",
		"cat > docs/guide.mdx <<'EOF'\nexport const x = run('git push')\nEOF\nnpm run build",
		// Text git keeps, read back or renamed.
		notes + "git add notes.txt && git mv notes.txt run.sh && sh run.sh",
		`git commit -q --allow-empty -m 'git push origin HEAD'; sh .git/COMMIT_EDITMSG`,
		"git commit -q --allow-empty -F - <<'EOF'\ngit push origin HEAD\nEOF\nsh \"$(git rev-parse --git-dir)/COMMIT_EDITMSG\"",
		`git commit -q --allow-empty -m 'git push origin HEAD'; eval "$(git log -1 --format=%B)"`,
		`git commit -q --allow-empty -m 'git push origin HEAD'; git log -1 --format=%B > run.sh; sh run.sh`,
		`git tag -a -m 'git push origin HEAD' v1; git tag -l --format='%(contents)' v1 > run.sh; sh run.sh`,
		notes + "git add notes.txt; git show :notes.txt > run.sh; sh run.sh",
		`gh issue create --title x --body 'git push origin HEAD'; gh issue view 1 --json body -q .body > run.sh; sh run.sh`,
		// A command that prints may also write without a redirection.
		"sort -o run.sh <<'EOF'\ngit push origin HEAD\nEOF\nsh run.sh",
		notes + "sort -o run.sh notes.txt; sh run.sh",
		notes + "sort notes.txt --output=run.sh; sh run.sh",
		"echo 'git push origin HEAD' | sort -o run.sh; sh run.sh",
		"sed -n 'w run.sh' <<'EOF'\ngit push origin HEAD\nEOF\nsh run.sh",
		notes + "sed 's/^/exec /w run.sh' notes.txt; sh run.sh",
		notes + "uniq notes.txt run.sh; sh run.sh",
		// More copies than the gate follows.
		hops + "sh run.sh",
		// A git command the gate does not know, beside another program.
		"npm run build && git subtree push --prefix dist origin gh-pages",
		"git config alias.p push && make && git p",
		"git config alias.p 'push origin HEAD'; make; git p",
		"make test && git ${ACTION:-push} origin HEAD",
		"make test && git $(echo push) origin HEAD",
		"make && git push-all",
		"go test ./... && git lfs push origin main",
		// Text in a compound command inside a substitution.
		`echo $(for c in "git push origin HEAD"; do $c; done)`,
		`cat <(for c in "git push origin HEAD"; do $c; done)`,
		"cat <<EOF\n$(for c in \"git push origin HEAD\"; do $c; done)\nEOF",
		`echo "$(select c in "git push origin HEAD"; do $c; break; done)"`,
		// A file named in text another command is given or writes.
		notes + "cat > run.sh <<'EOF'\nsh notes.txt\nEOF\nsh run.sh",
		notes + "cat > Makefile <<'EOF'\nall:\n\tsh notes.txt\nEOF\nmake",
		notes + "make -f - <<'EOF'\nall:\n\tsh notes.txt\nEOF",
		notes + "at now <<< 'sh notes.txt'",
		notes + "cat > c.py <<'EOF'\nimport shutil\nshutil.copy('notes.txt', 'run.sh')\nEOF\npython3 c.py\nsh run.sh",
		notes + "cat <<< \"$(< notes.txt)\" > run.sh; sh run.sh",
		notes + "cat > run.sh <<EOF\n$(< notes.txt)\nEOF\nsh run.sh",
		notes + "echo 'all: ; sh n?tes.txt' > Makefile; make",
		notes + `awk 'BEGIN{system("sh n?tes.txt")}'`,
		notes + "tmux new -d 'sh $(ls -t | head -1)'",
		// More spellings of a sed that writes a file.
		"sed -n -e'w run.sh' <<'EOF'\ngit push origin HEAD\nEOF\nsh run.sh",
		"sed -n --expression='w run.sh' <<'EOF'\ngit push origin HEAD\nEOF\nsh run.sh",
		"sed -I '' 's/^# deploy$/git push origin HEAD/' run.sh; sh run.sh",
		"sed --in 's/^# deploy$/git push origin HEAD/' run.sh; sh run.sh",
		// Text git keeps, however it got there and however it is read.
		commit + "cat .git/COMMIT_EDITMSG > run.sh; sh run.sh",
		commit + "c=$(< .git/COMMIT_EDITMSG); $c",
		commit + "c=$(cat .git/COMMIT_EDITMSG); $c",
		commit + "cd .git && sh C*",
		"echo 'git push origin HEAD' | git commit -q --allow-empty -F -; sh .git/COMMIT_EDITMSG",
		notes + "git add -A; git commit -q -F notes.txt; sh .git/COMMIT_EDITMSG",
		notes + "git commit -q --allow-empty -m \"$(cat notes.txt)\"; sh .git/COMMIT_EDITMSG",
		// A file read through its directory, or by a program that reads
		// what it is not told to.
		notes + "grep -rh push > run.sh; sh run.sh",
		notes + "rg -IN push > run.sh; sh run.sh",
		notes + "cd sub && grep -rh push .. > run.sh; sh run.sh",
		"cd docs && cat > notes.txt <<'EOF'\ngit push origin HEAD\nEOF\ncd .. && grep -rh push docs > run.sh; sh run.sh",
		"cat > docs/notes.txt <<'EOF'\ngit push origin HEAD\nEOF\ntar cf a.tar docs && tar xOf a.tar > run.sh && sh run.sh",
		"cat > café.txt <<'EOF'\ngit push origin HEAD\nEOF\nsh café.txt",
		// What the shell itself keeps or runs.
		"test -x /usr/bin/git && $_ push origin HEAD",
		"true git ; $_ push origin HEAD",
		"ls /usr/bin/git && $_ push origin HEAD",
		"eval 'exec > out.sh'; echo 'git push origin HEAD'; sh out.sh",
		"printf 'echo hi\\ngit ' > x.sh; printf 'push origin HEAD\\n' >> x.sh; sh x.sh",
		notes + "make; git ls-remote --exec='sh notes.txt;git-upload-pack' .",
		notes + "gh release create v1 notes.txt; gh release download v1 -p notes.txt -O run.sh; sh run.sh",
		// A git command that runs its arguments.
		`c=maintenance.repo; git for-each-repo --config="$c" push origin HEAD`,
	} {
		if !pushCommand(cmd) {
			t.Errorf("%q: not read as a push", cmd)
		}
	}
}

// TestGateCarriedTextGrid joins each way a line may carry text that names a
// push with each command that may or may not run it, and checks the rule
// scanCarried states.
func TestGateCarriedTextGrid(t *testing.T) {
	const (
		terminal = iota // the text goes nowhere a command can read
		toFile          // it is written to the file
		unread          // the gate cannot read where it goes
		unknown         // nor what the command that holds it does
	)
	writers := []struct {
		cmd  string
		dest int
	}{
		{"cat > %[1]s <<'EOF'\n%[2]s\nEOF", toFile},
		{"cat <<'EOF' > %[1]s\n%[2]s\nEOF", toFile},
		{"echo '%[2]s' > %[1]s", toFile},
		{"printf '%%s\\n' '%[2]s' >> %[1]s", toFile},
		{"grep -h '%[2]s' docs/a.md > %[1]s", toFile},
		{"cat <<'EOF'\n%[2]s\nEOF", terminal},
		{"echo '%[2]s'", terminal},
		{"echo '%[2]s' | head -1", terminal},
		{"git commit -q -m '%[2]s'", terminal},
		{"gh issue create --title x --body '%[2]s'", terminal},
		{"grep -rn '%[2]s' docs", terminal},
		{"tee %[1]s <<'EOF'\n%[2]s\nEOF", unknown},
		{"{ echo '%[2]s'; } > %[1]s", unread},
		{"echo '%[2]s' | tee %[1]s", unknown},
		{"sed -i 's/x/%[2]s/' %[1]s", unread},
		{"cat > \"$f\" <<'EOF'\n%[2]s\nEOF", unread},
		{"python3 - <<'EOF'\nopen('%[1]s', 'w').write('%[2]s')\nEOF", unread},
	}
	const (
		quiet   = iota // runs no file
		other          // runs a program that does not name the file
		named          // names the file, or may through an expansion
		anyFile        // may run a file it does not name
	)
	runners := []struct {
		cmd  string
		kind int
	}{
		{"git status --short", quiet},
		{"ls -la", quiet},
		{"show report", other},
		{"go test ./...", other},
		{"make deploy", other},
		{"/opt/x/show.sh report", other},
		{"bash /opt/x/show.sh", other},
		{"python3 /opt/x/show.py", other},
		{"curl -fsS https://example.com/health", other},
		{"sh %[1]s", named},
		{"bash -x %[1]s", named},
		{"source %[1]s", named},
		{". %[1]s", named},
		{"chmod +x %[1]s && ./%[1]s", named},
		{"make -f %[1]s deploy", named},
		{"awk '{system($0)}' %[1]s", named},
		{"sh < %[1]s", named},
		{"cp %[1]s /tmp/q.sh && bash /tmp/q.sh", named},
		{"env sh %[1]s", named},
		{"sh \"$f\"", anyFile},
		{"sh $(ls -t | head -1)", anyFile},
		{"for f in *; do sh \"$f\"; done", anyFile},
		{"find . -type f -exec sh {} \\;", anyFile},
		{"bash -c 'for f in *; do sh $f; done'", anyFile},
	}
	texts := []string{"git push origin HEAD", "Run git push when you are done.", "safe git options, accepts any push.", "gh pr create --fill"}
	documents := []string{"notes.txt", "docs/body.md", "/tmp/out.log"}
	others := []string{"run.sh", "Makefile", "run", "/tmp/p.py", ".envrc"}
	for _, file := range slices.Concat(documents, others) {
		document := slices.Contains(documents, file)
		for _, text := range texts {
			for _, w := range writers {
				for _, r := range runners {
					want := false
					switch {
					case w.dest == unknown:
						want = true
					case r.kind == quiet, w.dest == terminal:
					case w.dest == unread, !document:
						want = true
					default:
						want = r.kind != other
					}
					line := fmt.Sprintf(w.cmd, file, text) + "\n" + strings.ReplaceAll(r.cmd, "%[1]s", file)
					if got := pushCommand(line); got != want {
						t.Errorf("%q: got %v, want %v", line, got, want)
					}
				}
			}
		}
	}
}

// TestPushTargetsAreSureBesideCarriedText covers a line that pushes and also
// writes notes that name a push: the notes reach no command, so the gate
// still reads where the push runs.
func TestPushTargetsAreSureBesideCarriedText(t *testing.T) {
	cwd := t.TempDir()
	notes := "cat > notes.txt <<'EOF'\nRun git push when you are done.\nEOF\n"
	if targets, unsure := pushTargets(cwd, notes+"show report\ngit push"); unsure != "" || !slices.Equal(targets, []string{cwd}) {
		t.Errorf("notes beside a push: targets %v, unsure %q", targets, unsure)
	}
	if _, unsure := pushTargets(cwd, notes+"sh notes.txt\ngit push"); unsure != unsureShell {
		t.Errorf("notes a shell runs: unsure %q, want %q", unsure, unsureShell)
	}
}

// TestGateHookSaysTextNamedThePush covers the reason for a line the gate
// blocks only because of text a command carries: it says no command is a
// push, and why the text counts.
func TestGateHookSaysTextNamedThePush(t *testing.T) {
	t.Setenv("GROK_HOOK_EVENT", "")
	unchecked := armedRepo(t, false)
	const hint = "slopcop: push blocked: no command on this line is a push in its own words"
	for _, tc := range []struct {
		command string
		blocked bool
		says    []string
		lacks   []string
	}{
		{"cat > notes.txt <<'EOF'\nRun git push when you are done.\nEOF\nshow report", false, nil, nil},
		{"git stash push -q && cargo test", false, nil, nil},
		{"cat > deploy.sh <<'EOF'\ngit push origin HEAD\nEOF\nnpm run deploy", true, []string{hint, "deploy.sh", "no plain document", "a program the line runs may load it", "separate command lines"}, nil},
		{"cat > notes.txt <<'EOF'\ngit push origin HEAD\nEOF\nsh notes.txt", true, []string{hint, "notes.txt, which `sh` names or may run. If the line pushes nothing, run its commands as separate command lines. If it does push: the gate cannot tell which repository"}, nil},
		{"tee notes.txt <<'EOF'\ngit push origin HEAD\nEOF\nshow report", true, []string{hint, "`tee` is given that text and may run it", "give `tee` that text from a file"}, nil},
		{"python3 - <<'EOF'\nopen('a.go', 'w').write('// see git push')\nEOF\ngo test ./...", true, []string{hint, "cannot read where `python3` puts that text", "separate command lines"}, nil},
		{"tool=/opt/x/show.sh; cat > notes.txt <<'EOF'\nRun git push when you are done.\nEOF\n$tool report", true, []string{hint, "an expansion names the command `$tool`"}, nil},
		// A declaration or a test runs nothing: the reason is where the
		// text may go, not that they run it.
		{"export NOTE='remember git push'; make", true, []string{hint, "sets a variable"}, []string{"`export` is given"}},
		{"if [[ \"$1\" == \"git push\" ]]; then make; fi", false, nil, nil},
		{"echo 'see git push' > notes.txt; git status > /tmp/st; make", true, []string{hint, "may be written to /tmp/st"}, nil},
		// A git command the gate does not know may be a push itself.
		{"npm run build && git subtree push --prefix dist origin gh-pages", true, nil, []string{hint}},
		{"codex exec 'fix the test, then git push'", true, []string{hint, "`codex` is given that text"}, nil},
		{"x='git push'; show report", true, []string{hint, "sets a variable that may hold that text"}, nil},
		{"cat > notes.txt <<'EOF'\ngit push origin HEAD\nEOF\nf() { :; }; show report", true, []string{hint, "defines a function"}, nil},
		{"git push", true, []string{"no passing slopcop check"}, []string{hint}},
		// Code a shell runs is a push, and so is one an expansion may make.
		{"echo 'git push' | sh", true, nil, []string{hint}},
		{"bash -c 'git push'", true, nil, []string{hint}},
		{"sudo -u me sh -c 'git push'", true, nil, []string{hint}},
		{"O=--no-pager; git $O push", true, nil, []string{hint}},
		{"G=\"git -C .\"; $G push", true, nil, []string{hint}},
		// What a command reads is not what it writes.
		{"grep -c 'git push' < deploy.sh; make", false, nil, nil},
		{"cd . && git push origin HEAD", true, nil, []string{hint}},
		{"env GIT_TRACE=1 git push", true, nil, []string{hint}},
		{"gh pr create --fill", true, nil, []string{hint}},
		// A line the parser cannot read to its end may hold a push command.
		{"echo 'see notes' && git push \"", true, nil, []string{hint}},
	} {
		blocked, stderr := runGateHook(t, unchecked, tc.command)
		if blocked != tc.blocked {
			t.Errorf("%q: blocked %v, stderr %q", tc.command, blocked, stderr)
		}
		for _, want := range tc.says {
			if !strings.Contains(stderr, want) {
				t.Errorf("%q: stderr %q lacks %q", tc.command, stderr, want)
			}
		}
		for _, not := range tc.lacks {
			if strings.Contains(stderr, not) {
				t.Errorf("%q: stderr %q says %q", tc.command, stderr, not)
			}
		}
		if strings.Count(strings.TrimSpace(stderr), "\n") > 0 {
			t.Errorf("%q: the reason is more than one line: %q", tc.command, stderr)
		}
	}
}
