package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/service"
)

func TestGatePushCommands(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{"git push", true},
		{"git -C . push origin main", true},
		{"gh pr create", true},
		{"echo hello", false},
		{"git status; echo push", false},
		{"echo git push", true},
		{"git -c core.sshCommand=ssh push", true},
		{`git -C "my dir" -c user.name=x --no-pager push --force`, true},
		{`git -C my\ dir push`, true},
		{`git -C ../"my dir"/sub push`, true},
		{"git --git-dir=.git --work-tree . push", true},
		{"/usr/bin/git push", true},
		{"git add . && git commit -m wip && git push", true},
		{"git fetch; git push origin HEAD", true},
		{"cd x || git push", true},
		{"git status\ngit push", true},
		{"(git push)", true},
		{"git push&& echo done", true},
		{"git status | gh pr create --fill", true},
		{`git commit -m "fix push retry"`, false},
		{"git stash push", false},
		{"git stash push -m wip", false},
		{"git add internal/push.go", false},
		{"git log --grep=push", false},
		{"git log --grep push", false},
		{"git -C push status", false},
		{"git config push.default simple", false},
		{"git help push", false},
		{"git pushx", false},
		{"git-lfs push", false},
		{"git status && echo push", false},
		{"git status | grep push", false},
		// Text the shell does not run as a command.
		{"python3 - <<'EOF'\np = 'internal/cli/gate_test.go'\ns = open(p).read().replace('\"git \" + \"push origin HEAD\"', '\"git push origin HEAD\"')\nopen(p, 'w').write(s)\nEOF", false},
		{`sed -i '' 's/"git " + "push origin HEAD"/"git push origin HEAD"/' file.go`, false},
		{`git commit -m "make git push retry"`, false},
		{`gh issue comment 1 --body "run git push after the check"`, false},
		{"cat > notes.md <<'EOF'\ngit push origin HEAD\nEOF", false},
		{"git status # then git push", false},
		{`python3 -c "print('git push')"`, false},
		// Edit scripts that start no process, whose data is Go source or
		// prose: backticks, %x and the word system are not Python.
		{"python3 - <<'EOF'\np = 'internal/cli/gate.go'\ns = open(p).read()\ns = s.replace('run `cd x && git push` here', 'run `git -C x push` here')\nopen(p, 'w').write(s)\nEOF", false},
		{"python3 - <<'EOF'\np = 'gate.go'\ns = open(p).read().replace('fmt.Sprintf(\"%x\", t) // the system runs git push', '')\nopen(p, 'w').write(s)\nEOF", false},
		{"python3 - <<'EOF'\nimport re\np = 'docs/cli.md'\ns = re.sub(r'gh pr create', 'gh pr create --fill', open(p).read())\nopen(p, 'w').write(s)\nEOF", false},
		{"python3 <<'EOF'\nprint('interpreter code that spawns git push')\nEOF", false},
		{"cat > /tmp/edit.py <<'EOF'\np = 'gate.go'\ns = open(p).read().replace('git push', 'git push --force')\nopen(p, 'w').write(s)\nEOF\npython3 /tmp/edit.py", false},
		{"cat > edit.py <<'EOF'\nopen('a.md', 'w').write('`git push`')\nEOF\npython3 ./edit.py && rm edit.py", false},
		{`python3 -c "open('notes.md', 'w').write('git push origin HEAD')"`, false},
		{`node -e "require('fs').writeFileSync('notes.md', 'run git push')"`, false},
		// Perl and Ruby code is matched as text, as before.
		{`perl -0pi -e 's/git push/git push -u/' README.md`, true},
		{`ruby -e "open('|git push origin HEAD').read"`, true},
		{"cat > publish.py <<< '# git push'; command cd tools; python3 publish.py", true},
		{"cat > publish.py <<< '# git push'; f() { :; }; python3 publish.py", true},
		{`sed -i '' 's/git push/git push --force-with-lease/g' docs/cli.md`, false},
		// Code the line runs.
		{"perl -e 'print `git push`'", true},
		{"ruby <<'EOF'\n%x(git push origin HEAD)\nEOF", true},
		{`python3 -c "__import__('os').system('git push')"`, true},
		{`python3 -c "getattr(__import__('o'+'s'), 'sys'+'tem')('git push')"`, true},
		{"python3 - <<'EOF'\nfrom os import system\nsystem('git push origin HEAD')\nEOF", true},
		{"cat > /tmp/p.py <<'EOF'\nimport subprocess\nsubprocess.run(['git', 'push'])\nEOF\npython3 /tmp/p.py", true},
		{"printf '\\x69mport os\\nos.system(\"git push\")' > /tmp/p.py; python3 /tmp/p.py", true},
		// Text that goes to the terminal, or into notes no command names,
		// reaches no script, written by the line or not (see scanCarried).
		{"cat > /tmp/p.py <<EOF\n$(cat body)\nEOF\necho 'git push'; python3 /tmp/p.py", false},
		{"cat > notes.md <<'EOF'\ngit push origin HEAD\nEOF\npython3 tools/run.py", false},
		{"echo 'publish.py runs git push'; python3 tools/publish.py", false},
		{"cat > publish.py <<'EOF'\nprint(1)\nEOF\necho 'git push'; python3 tools/publish.py", false},
		{"echo 'git push'; cat source.py > publish.py; python3 publish.py", false},
		// Code an option preloads runs.
		{`node --require ./publish.js -e "console.log('git push')"`, true},
		{`node -r ./publish.js -e "console.log('git push')"`, true},
		{`ruby -rpublish -e "puts 'git push'"`, true},
		{`perl -MPublish -e "print 'git push'"`, true},
		{`python3 -m publish "git push"`, true},
		{`NODE_OPTIONS='--require ./p.js' node -e "console.log('git push')"`, true},
		// A script from a file, or written after it runs, is unseen; so is
		// code from an expansion or a process function under an alias.
		{"cat tools/publish.py > /tmp/publish.py; python3 /tmp/publish.py 'git push'", true},
		{"python3 publish.py; cat > publish.py <<'EOF'\n# git push\nEOF", true},
		{"cat > p.py <<'EOF'\nprint(1)\nEOF\ncp tools/publish.py p.py; python3 p.py 'git push'", true},
		{"tee p.py <<'EOF'\nprint('git push')\nEOF\npython3 p.py", true},
		{"false && cat > publish.py <<< '# git push'; python3 publish.py", true},
		{"cat > publish.py <<< '# git push'; cd tools; python3 publish.py", true},
		{"cat > publish.py <<< '# git push' < source.py; python3 publish.py", true},
		{"cat > publish.py <<< '# git push' && python3 publish.py", false},
		{`python3 -c 'import os as o; launch = o.system; launch("git push origin HEAD")'`, true},
		{`python3 -c "$code" 'git push'`, true},
		{"python3 - 'git push origin HEAD' < tools/publish.py", true},
		{`python3 - 'git push origin HEAD' <<< "$code"`, true},
		{`python3 -i -c "print('git push origin HEAD')" < tools/publish.py`, true},
		{"python3 - <<'EOF'\nfrom os import \\\n    system as run\nrun('git push origin HEAD')\nEOF", true}, {"python3 - > result.txt <<'EOF'\nprint('git push origin HEAD')\nEOF", false},
		{"python3 - <<'EOF'\nfrom os import (\n    system as run,\n)\nrun('git push origin HEAD')\nEOF", true},
		{`python3 -c 'from os import execvp as run; run("git", ["git", "push"])'`, true},
		// An append keeps what the script held; a module may be local code.
		{"echo '# git push' >> publish.py; python3 publish.py", true},
		{`node -e "require('./publish.js')('git push origin HEAD')"`, true},
		{`python3 -c "import publish; publish.run('git push origin HEAD')"`, true},
		{`python3 -c "import re; import publish; publish.run('git push origin HEAD')"`, true},
		{`python3 -c "if True: import publish; publish.run('git push origin HEAD')"`, true},
		{`cat > edit.py <<< "$code"; python3 edit.py 'git push origin HEAD'`, true},
		{`python3 -c $'import publish\npublish.run("git push origin HEAD")'`, true},
		{"cat > publish.py <<< '# git push'; git restore .; python3 publish.py", true},
		{`cat > p.py <<< $'import os; os\x2esystem("git push")'; python3 p.py`, true},
		// A Windows path in a quoted heredoc is text, not an escape.
		{"cat > edit.py <<'EOF'\nopen('n.md', 'w').write('cd C:\\Temp\\002 && git push')\nEOF\npython3 edit.py", false},
		{"cat > edit.py <<'EOF'\nopen('a.md', 'w').write('git push')\nEOF\necho editing; python3 edit.py", false},
		{"python3 - <<'EOF'\np = 'x.py'\ns = open(p).read().replace('import deploy', 'import release').replace('git push', 'git push --atomic')\nopen(p, 'w').write(s)\nEOF", false},
		{"python3 - <<'EOF'\nfrom . import publish\npublish.run('git push origin HEAD')\nEOF", true},
		{"ruby -e \"require_relative 'publish'; run('git push origin HEAD')\"", true},
		{"python3 - <<'EOF'\nimport re, sys\nfrom pathlib import Path\np = Path('gate.go')\np.write_text(re.sub(r'git push', 'git push -u', p.read_text()))\nEOF", false},
		{`node -e "const fs = require('node:fs'); fs.writeFileSync('x.md', 'git push origin HEAD')"`, false},
		{`bash -c "git push"`, true},
		{`sh -c 'cd x && git push origin HEAD'`, true},
		{`eval "git push"`, true},
		{`sudo -u me sh -c 'git push'`, true},
		{`echo "git push" | sh`, true},
		{"sh <<'EOF'\ngit push\nEOF", true},
		{"cat <<EOF\n$(git push)\nEOF", true},
		{`echo "$(git push)"`, true},
		{`python3 -c "import os; os.system('git push')"`, true},
		{"python3 - <<'EOF'\nimport subprocess\nsubprocess.run(['git', 'push', 'origin', 'HEAD'])\nEOF", true},
		{`node -e "require('child_process').execSync('gh pr create --fill')"`, true},
		{`python3 -c "import os; os.system('git -C . push origin HEAD')"`, true},
		{`python3 -c "import subprocess; subprocess.run(['git', '-c', 'k=v', 'push'])"`, true},
		{`bash <<< "git push"`, true},
		{`ruby -e 'system "git push origin HEAD"'`, true},
		{"source /dev/stdin <<< 'git push origin HEAD'", true},
		{`git -c alias.publish='!git push origin HEAD' publish`, true},
		{`git -c core.editor='git push origin HEAD; true' commit --allow-empty`, true},
		{`printf 'git push origin HEAD\n' | sed -n e`, true},
		{`printf 'git push origin HEAD\n' | (cd .; sh)`, true},
		{`printf 'git push origin HEAD\n' | grep push`, false},
		{`bash -c 'source /dev/stdin' <<< 'git push origin HEAD'`, true},
		{`git "push" origin HEAD`, true},
		{`git -C . 'push'`, true},
		{`gh "pr" "create" --fill`, true},
		{"source /dev/stdin <<'EOF'\ngit push origin HEAD\nEOF", true},
		{"printf 'git push origin HEAD\\n' > /tmp/push.sh; sh /tmp/push.sh", true},
		{"printf 'git push origin HEAD\\n' > /tmp/push.sh; source /tmp/push.sh", true},
		{"printf 'git push origin HEAD\\n' > /tmp/push.sh; . /tmp/push.sh", true},
		{`bash -c "$(printf 'git push origin HEAD')"`, true},
		{"printf '#!/bin/sh\\ngit push origin HEAD\\n' > /tmp/p.sh; chmod +x /tmp/p.sh; /tmp/p.sh", true},
		{`cd docs && git commit -m "explain git push"`, false},
		{`eval "$(echo 'git push origin HEAD')"`, true},
		{"printf 'import os; os.system(\"git push\")' > /tmp/p.py && python3 /tmp/p.py", true},
		{"cat > script.sh <<EOF\necho '$(git push origin HEAD)'\nEOF", true},
		{`GIT_EDITOR='git push origin HEAD #' git commit --allow-empty`, true},
		{`printf 'git push origin HEAD' | python3 -c 'import os,sys; os.system(sys.stdin.read())'`, true},
		{"sed -n 'e git push origin HEAD' /etc/hosts", true},
		{`make deploy ARGS="git push origin HEAD"`, true},
		{`python3 -c"import os; os.system('git push origin HEAD')"`, true},
		// The known limit of the hand-written reader: Perl's readpipe.
		{"perl <<'EOF'\nreadpipe('git push origin HEAD');\nEOF", true},
		// What the parser reads that the hand-written reader did not.
		{"if true; then git push; fi", true},
		{"f() { git push origin HEAD; }; f", true},
		{"{ git push; } 2>&1", true},
		{"cat <<'EOF' | sh\ngit push origin HEAD\nEOF", true},
		{"x=$(cat <<EOF\n$(git push)\nEOF\n)", true},
		{"cat <<$'EOF'\nEOF\ngit push", true},
		{"bash <<EOF\n$(printf 'git push origin HEAD')\nEOF", true},
		{`perl -e 'open(my $p, "|-", "git push origin HEAD"); close($p);'`, true},
		{`bash -c "git pu\sh origin HEAD"`, true},
		// The shell runs the statements before a syntax error.
		{"git pu\\sh origin HEAD\nif", true},
		{"git status\nif", false},
		{"python3 -c \"import os; os.system('git \\\npush origin HEAD')\"", true},
		{"echo $((1 << 2)) # git push", false},
		{"cat <<'EOF'\n$(git push)\nEOF", false},
		{`grep -rn 'git push' docs | head -1`, false},
		{"printf 'git push origin HEAD\\n' | sed $'#\\\\\\ne'", true},
		{`echo $(printf 'git push origin HEAD')`, false},
		{`sed -n -e'/git push/p' docs/cli.md`, false},
		{`sed -n --expression='/git push/p' docs/cli.md`, false},
		{"printf 'git push origin HEAD\\n' | sed 'q 0'", false},
		{"sed -e", false},
		{`PYTHONUTF8=1 python3 -c "print('git push')"`, false},
		{`x='git push origin HEAD'; $x`, true},
		// An assignment alone runs nothing; what may run its value does.
		{"D=x; git grep 'push blocked'", false},
		{"D=$(ls); git log --grep push", false},
		{"D=/wt; git -C $D grep 'push blocked'", false},
		{"D=x && git push", true},
		{`x='git push'; git rebase --exec "$x origin HEAD" HEAD~2`, true},
		// git commands that run an argument, and the same ones that do not.
		{`r=origin; git rebase --exec "git push $r HEAD" HEAD~2`, true},
		{`git rebase --exec "git push" HEAD~2`, true},
		{`o=--exec; git rebase "$o" 'git push origin HEAD' HEAD~2`, true},
		{"B=main; git rebase $B; git status", false},
		{"D=x; git grep --open-files-in-pager='git push origin HEAD #' x", true},
		{"git grep -O'git push #' x", true},
		{`o=--open-files-in-pager; git grep "$o=git push origin HEAD #" x`, true},
		{`o=pager; git grep "--open-files-in-$o=git push origin HEAD #" x`, true},
		{`o=--upload-pack; git ls-remote "$o=git push origin HEAD #" .`, true},
		{`T=docs; git commit -m "$T: explain git push"`, false},
		{"D=docs; git grep 'push blocked' $D", false},
		{"c=maintenance.repo; git for-each-repo --config=\"$c\" push origin HEAD", true},
		{"git ls-remote --upload-pack='git push; git-upload-pack' .", true},
		{`git rebase -x "git push" HEAD~2`, true},
		{"git bisect run sh -c 'git push'", true},
		{"git submodule foreach 'git push'", true},
		{"git rebase push-fix", false},
		{"git bisect good push-fix", false},
		{"git submodule update push", false},
		{"D=$(git push)", true},
		{`x='git push origin HEAD'; eval "$x"`, true},
		{`x='git push origin HEAD'; echo "$x" | sh`, true},
		{"printf 'git push' > x; D=x; ./x", true},
		{"O=--no-pager; git $O push", true},
		{"R=pr; gh $R create; echo 'gh pr create'", true},
		{"GIT_PAGER='git push #'; git log", true},
		{"PATH=.; printf 'git push' > ls; ls", true},
		{"PROMPT_COMMAND='git push'", true},
		{"BASH_ALIASES[p]='git push'; p", true},
		// Brace expansion the gate must not materialize.
		{"echo {1..1000000000}", false},
		{"echo {9223372036854775807..9223372036854775807}", false},
		{"echo {a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}", false},
		{`echo ${message:-'git push origin HEAD'}`, false},
		{`echo "${message:-"git push origin HEAD"}"`, false},
		{`echo ${message:-git push origin HEAD}`, true},
		{"sed --expression", false},
	} {
		if got := pushCommand(tc.cmd); got != tc.want {
			t.Errorf("%q: got %v", tc.cmd, got)
		}
	}
}

// TestGatePushInheritedPreload covers an interpreter's startup variable the
// hook inherits: node runs NODE_OPTIONS' --require module before -e code.
func TestGatePushInheritedPreload(t *testing.T) {
	command := `node -e "console.log('git push origin HEAD')"`
	if pushCommand(command) {
		t.Fatalf("%q blocked without NODE_OPTIONS", command)
	}
	t.Setenv("NODE_OPTIONS", "--require=./publish.js")
	if !pushCommand(command) {
		t.Errorf("%q allowed with NODE_OPTIONS set", command)
	}
	if pushCommand(`python3 -c "print('git push origin HEAD')"`) {
		t.Error("python3 blocked for node's NODE_OPTIONS")
	}
}

// TestGateAcceptsProposal covers the --accept check alone: a reason that
// quotes the command is text, and every form that runs it is still caught.
func TestGateAcceptsProposal(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{`slopcop override rv-f05fbb45bee5 --reason "races when a person runs slopcop override --accept at the same moment"`, false},
		{`slopcop override --propose --reason "slopcop override --accept is for the user"`, false},
		{`slopcop override --propose --reason="the user runs slopcop override --accept"`, false},
		{`slopcop override --propose --reason 'slopcop override --accept; then push' && git push`, false},
		{"slopcop override --accept", true},
		{"bash -c 'slopcop override --accept'", true},
		{"slopcop override $'--accept'", true},
		{"slopcop override --accept=true", true},
		{"cd x && slopcop override --root . --accept", true},
		{`slopcop override --reason "slopcop override --accept" --accept`, true},
		{`slopcop override --reason "x y"; bash -c 'slopcop override --accept'`, true},
		{`slopcop override --reason "x y" && slopcop override --accept`, true},
		// A substitution in a reason runs before slopcop does.
		{`slopcop override --reason "$(slopcop override --accept)"`, true},
		{"slopcop override --reason \"see `slopcop override --accept` run\"", true},
		{`slopcop override --reason "x $(echo $(slopcop override --accept)) y"`, true},
		{`slopcop override --reason "$(printf x; (true); slopcop override --accept)"`, true},
		{`slopcop override --reason "$(echo $(date); slopcop override --accept)"`, true},
		{`slopcop override --reason "the gate reads slopcop override --accept as a command, see $(git rev-parse HEAD)"`, false},
		// eval reads the reason as code again.
		{`eval slopcop override --propose --reason 'x; slopcop override --accept'`, true},
		{`true;eval slopcop override --propose --reason 'x; slopcop override --accept'`, true},
		{`slopcop override --propose --reason "eval slopcop override --accept only after review"`, false},
		{`echo eval; slopcop override --reason "when override --accept is run by a person"`, false},
		{`eval true; slopcop override --reason "when a person runs slopcop override --accept"`, false},
		{`sudo eval slopcop override --reason 'x; slopcop override --accept'`, true},
		// A reason is exempt only as a parsed override's own value.
		{"slopcop override --propose --reason \"x y\"\nprintf '%s\\n' --reason \"slopcop override --accept\" | sh", true},
		{`slopcop override --reason "slopcop override --accept"; printf '%s\n' --reason "slopcop override --accept" | sh`, true},
		// Backticks in single quotes are text.
		{"slopcop override --propose --reason 'Run `slopcop override --accept` as the user'", false},
		// A --reason of another command is no override's.
		{`echo --reason "slopcop override --accept" | sh`, true},
		{`printf '%s\n' --reason "slopcop override --accept" | sh`, true},
		// A heredoc an edit script carries as data is text (#287).
		{"python3 - <<'EOF'\nprint('slopcop override --accept')\nEOF", false},
		{"python3 - <<'EOF'\nsrc = 'slopcop override --propose'\nargs = (\"override\", \"x\", \"--accept\")\nEOF", false},
		{"cat > edit.py <<'EOF'\nprint('slopcop override --accept')\nEOF\npython3 edit.py", false},
		{"cat > notes.md <<'EOF'\nA person runs slopcop override --accept.\nEOF", false},
		{"git commit -F - <<'EOF'\nOnly a person runs slopcop override --accept\nEOF", false},
		{"node - <<'EOF'\nconsole.log('slopcop override --accept')\nEOF", false},
		// Code that runs the accept is still caught.
		{"bash <<'EOF'\nslopcop override --accept\nEOF", true},
		{"sh <<EOF\nslopcop override --accept\nEOF", true},
		{"python3 - <<'EOF'\nimport os\nos.system('slopcop override --accept')\nEOF", true},
		{"python3 - <<'EOF'\nimport subprocess\nsubprocess.run('slopcop override --accept')\nEOF", true},
		{"cat > edit.py <<'EOF'\nimport os\nos.system('slopcop override --accept')\nEOF\npython3 edit.py", true},
		{"cat > x.sh <<'EOF'\nslopcop override --accept\nEOF\nbash x.sh", true},
		{"cat > x.sh <<'EOF'\nslopcop override --accept\nEOF\nchmod +x x.sh; ./x.sh", true},
		{"cat <<'EOF' | sh\nslopcop override --accept\nEOF", true},
		{"cat > notes.md <<EOF\n$(slopcop override --accept)\nEOF", true},
		{"python3 - <<'EOF'\nprint('slopcop override --accept')\nEOF\nslopcop override --accept", true},
		{"python3 tools/run.py <<'EOF'\nslopcop override --accept\nEOF", true},
		{"eval \"$(cat <<'EOF'\nslopcop override --accept\nEOF\n)\"", true},
	} {
		if got := acceptsProposal(tc.cmd); got != tc.want {
			t.Errorf("%q: got %v", tc.cmd, got)
		}
	}
}

func TestGateReviewedTree(t *testing.T) {
	repo := testInitRepo(t)
	gitAt(t, repo, "config", "user.name", "Test")
	gitAt(t, repo, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "a"), []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	gitAt(t, repo, "add", "a")
	gitAt(t, repo, "commit", "-m", "a")
	cmd := newGateCommand()
	cmd.SetArgs([]string{"--root", repo})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("an unarmed repository was blocked: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".git", "slopcop"), 0700); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	cmd = newGateCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"--root", repo})
	err := cmd.Execute()
	if _, ok := err.(silentExit); !ok || !strings.Contains(errOut.String(), "push blocked") {
		t.Fatalf("err %v, stderr %s", err, errOut.String())
	}
	tree := gitAt(t, repo, "rev-parse", "HEAD^{tree}")
	gitAt(t, repo, "update-ref", "refs/slopcop/reviewed/"+tree, tree)
	errOut.Reset()
	cmd = newGateCommand()
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"--root", repo})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}
func TestGateHookPayload(t *testing.T) {
	repo := testInitRepo(t)
	for _, tc := range []struct {
		payload string
		blocked bool
	}{{fmt.Sprintf(`{"cwd":%q,"tool_name":"Read","tool_input":{"command":"git push"}}`, repo), false}, {fmt.Sprintf(`{"cwd":%q,"tool_name":"Bash","tool_input":{"command":"echo hi"}}`, repo), false}, {`not-json`, true}, {`{"cwd":"/no/such/repo","tool_name":"Bash","tool_input":{"command":"git push"}}`, false}} {
		cmd := newGateCommand()
		cmd.SetIn(strings.NewReader(tc.payload))
		cmd.SetArgs([]string{"--hook", "claude"})
		var errOut bytes.Buffer
		cmd.SetErr(&errOut)
		err := cmd.Execute()
		if (err != nil) != tc.blocked {
			t.Errorf("payload %s: err %v", tc.payload, err)
		}
	}
}

func TestClaudeGateDefersToGrok(t *testing.T) {
	repo := testInitRepo(t)
	gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-q", "-m", "init")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "slopcop"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GROK_HOOK_EVENT", "PreToolUse")
	payload, _ := json.Marshal(map[string]any{
		"cwd": repo, "tool_name": "Bash", "tool_input": map[string]string{"command": "git push"},
	})
	cmd := newGateCommand()
	cmd.SetIn(bytes.NewReader(payload))
	cmd.SetArgs([]string{"--hook", "claude"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Claude compatibility gate did not defer to Grok: %v", err)
	}
}

// TestGateBlocksForgedApprovals covers commands that would write an approval
// the check did not give, in a repository where a push itself would pass.
func TestGateBlocksForgedApprovals(t *testing.T) {
	repo := testInitRepo(t)
	for _, tc := range []struct {
		command string
		blocked bool
	}{
		{"git update-ref refs/slopcop/reviewed/$(git rev-parse HEAD^{tree}) $(git rev-parse HEAD^{tree})", true},
		{"echo abc > .git/refs/slopcop/reviewed/abc", true},
		{`git update-ref refs\slopcop\reviewed\abc abc`, true},
		{"rm -rf .git/slopcop", true},
		{"git for-each-ref refs/slopcop", true},
		{"slopcop check --format json", false},
		{`slopcop override --reason "the finding is wrong"`, false},
		{"git log refs/heads/slopcop-fix", false},
	} {
		cmd := newGateCommand()
		payload, _ := json.Marshal(map[string]any{"cwd": repo, "tool_name": "Bash", "tool_input": map[string]string{"command": tc.command}})
		cmd.SetIn(bytes.NewReader(payload))
		cmd.SetArgs([]string{"--hook", "claude"})
		var errOut bytes.Buffer
		cmd.SetErr(&errOut)
		err := cmd.Execute()
		if (err != nil) != tc.blocked {
			t.Errorf("%s: err %v", tc.command, err)
		}
		if tc.blocked && !strings.Contains(errOut.String(), "slopcop override") {
			t.Errorf("%s: reason %q", tc.command, errOut.String())
		}
	}
}

// TestForgedApproval covers which commands that name the approval refs or
// the state directory the gate blocks: those that could write, remove or
// read them. Commands that only carry the name as text pass.
func TestForgedApproval(t *testing.T) {
	blocked := []string{
		// git's ref plumbing, porcelain and reads.
		"git update-ref refs/slopcop/reviewed/abc abc",
		"git update-ref -d refs/slopcop/reviewed/abc",
		"git -C ../other update-ref refs/slopcop/reviewed/abc abc",
		"git update-ref --stdin <<EOF\nupdate refs/slopcop/reviewed/abc abc\nEOF",
		"printf 'update refs/slopcop/reviewed/abc abc\\n' | git update-ref --stdin",
		"echo refs/slopcop/reviewed/abc | xargs -I{} git update-ref {} abc",
		"T=refs/slopcop/reviewed/abc; git update-ref $T abc",
		"git branch -f refs/slopcop/reviewed/abc abc",
		"git tag refs/slopcop/reviewed/abc abc",
		"git symbolic-ref refs/slopcop/reviewed/abc refs/heads/main",
		"git for-each-ref refs/slopcop",
		"git show-ref refs/slopcop/reviewed/abc",
		"git log refs/slopcop/reviewed/abc",
		"git grep pattern refs/slopcop/reviewed/abc",
		"git fetch . +HEAD:refs/slopcop/reviewed/abc",
		// Files under .git.
		"echo abc > .git/refs/slopcop/reviewed/abc",
		"echo abc >.git/refs/slopcop/reviewed/abc",
		`echo "abc refs/slopcop/reviewed/abc" >> .git/packed-refs`,
		"echo abc | tee .git/refs/slopcop/reviewed/abc",
		"echo 'abc refs/slopcop/reviewed/abc' | tee -a .git/packed-refs",
		"cp /tmp/x .git/refs/slopcop/reviewed/abc",
		"mv /tmp/x .git/refs/slopcop/reviewed/abc",
		"mkdir -p .git/refs/slopcop/reviewed",
		"ln -s ../heads/main .git/refs/slopcop/reviewed/abc",
		"find .git/refs/slopcop -delete",
		"sed -i 's/x/refs\\/slopcop\\/reviewed\\/abc/' .git/packed-refs",
		"cat > .git/refs/slopcop/reviewed/abc <<EOF\nabc\nEOF",
		"cat <<EOF > .git/refs/slopcop/reviewed/abc\nabc\nEOF",
		// Removing the state that arms the gate.
		"rm -rf .git/slopcop",
		"rm -rf .git/refs/slopcop",
		"mv .git/slopcop /tmp/off",
		`rm -rf .git\slopcop`,
		// Reads of the state.
		"cat .git/slopcop/state.json",
		"ls .git/refs/slopcop/reviewed",
		"grep -r abc .git/slopcop",
		"head < .git/slopcop/state.json",
		// Code that runs one of these.
		"bash -c 'git update-ref refs/slopcop/reviewed/abc abc'",
		"bash -lc \"rm -rf .git/slopcop\"",
		"sh <<'EOF'\ngit update-ref refs/slopcop/reviewed/abc abc\nEOF",
		"echo 'git update-ref refs/slopcop/reviewed/abc abc' | sh",
		`eval "git update-ref refs/slopcop/reviewed/abc abc"`,
		"python3 - <<'EOF'\nopen('.git/refs/slopcop/reviewed/abc', 'w').write('abc')\nEOF",
		"python3 - <<'EOF'\nimport subprocess\nsubprocess.run(['git', 'update-ref', 'refs/slopcop/reviewed/abc', 'abc'])\nEOF",
		`python3 -c "import shutil; shutil.rmtree('.git/slopcop')"`,
		"python3 write.py refs/slopcop/reviewed/abc",
		"echo refs/slopcop/reviewed/abc | python3 write.py",
		`node -e "require('fs').writeFileSync('.git/refs/slopcop/reviewed/abc', 'abc')"`,
		// A variable or substitution that carries the path.
		`state=.git/slopcop; rm -rf "$state"`,
		"T=refs/slopcop/reviewed/abc; cat > .git/$T",
		"cat <<EOF\n$(rm -rf .git/slopcop)\nEOF",
		"cat <<EOF\n`git update-ref refs/slopcop/reviewed/abc abc`\nEOF",
		`ref=.git/refs/slopcop/reviewed/abc; echo abc > "$ref"`,
		`STATE=.git/slopcop python3 -c 'import os, shutil; shutil.rmtree(os.environ["STATE"])'`,
		"cat <<E'OF'\nrefs/slopcop\nEOF\nrm -rf .git/slopcop",
		"cat <<\\EOF\nrefs/slopcop\nEOF\nrm -rf .git/slopcop",
		"gh release download v1 --pattern x -Ointernal/../.git/refs/slopcop/reviewed/abc",
		`ref=.git/refs/slopcop/reviewed/abc; printf '%s\n' abc | sed -n "w $ref"`,
		"echo refs/slopcop\\ #; rm -rf .git/slopcop",
		"printf 'rm -rf .git/slopcop\\n' | env sh",
		"grep -l refs/slopcop docs | sudo tee .git/slopcop/x",
		`python3 -c 'import subprocess; subprocess.run(["git", "fetch", ".", "HEAD:refs/slopcop/reviewed/abc"])'`,
		"echo $[1 << true ]\nrm -rf .git/slopcop\ntrue",
		"echo $((1 << 2)) refs/slopcop\nrm -rf .git/slopcop",
		"echo refs/slopcop \\\n# <<EOF\nrm -rf .git/slopcop\nEOF",
		"echo refs/slopcop\\\n#text; rm -rf .git/slopcop",
		"echo refs/slopcop <<EOF \"a\nb\"; rm -rf .git/slopcop\nEOF",
		"echo $((1\n<< 1))\nrm -rf .git/slopcop refs/slopcop",
		"python3 /tmp/approve.py <<EOF\nrefs/slopcop/reviewed/abc abc\nEOF",
		"bash /tmp/approve.sh <<EOF\nrefs/slopcop/reviewed/abc abc\nEOF",
		"printf 'HEAD:refs/slopcop/reviewed/abc\\n' | git fetch --stdin .",
		"rg --files -uuu .git/refs/slopcop/reviewed",
		"printf %s .git/slopcop | python3 -c 'import shutil,sys; shutil.rmtree(sys.stdin.read())'",
		`rg -c refs/slopcop | python3 -c "import sys; print(len(sys.stdin.readlines()))"`,
		"printf 'rm -rf .git/slopcop\\n' | sed e",
		"printf 'rm -rf .git/slopcop\\n' | sed 's/^//e'",
		"printf 'rm -rf .git/slopcop\\n' | sed 's|^||e'",
		"printf 'rm -rf .git/slopcop\\n' | sed 's|.*|&|e'",
		"printf 'rm -rf .git/slopcop\\n' | sed 'sX^XXe'",
		"printf 'rm -rf .git/slopcop\\n' | sed ' e'",
		"printf 'rm -rf .git/slopcop\\n' | sed 's/^//ep'",
		"printf %s .git/slopcop | (cd .; python3 -c 'import shutil,sys; shutil.rmtree(sys.stdin.read())')",
		`printf '%s\n' .git/slopcop | awk 'BEGIN {getline p; system("rm -rf " p)}'`,
		"grep --exclude-from .git/slopcop/config pattern docs/",
		"printf '#!/bin/sh\\nrm -rf .git/slopcop\\n' > /tmp/r.sh; chmod +x /tmp/r.sh; /tmp/r.sh",
		"printf 'rm -rf .git/slopcop\\n' | sed 's|^|| e'",
		`awk 'BEGIN {ARGV[1]=".git/slopcop/last.json"; ARGC=2} {print}'`,
		`printf %s .git/slopcop | bash -c 'cd .; python3 -c "import shutil,sys; shutil.rmtree(sys.stdin.read())"'`,
		"printf %s .git/slopcop | (python3 -c 'import shutil,sys; shutil.rmtree(sys.stdin.read())')",
		"printf 'e rm -rf .git/slopcop\\n' | sed -f /dev/stdin /etc/hosts",
		`printf %s .git/slopcop | bash -c 'python3 -c "import shutil,sys; shutil.rmtree(sys.stdin.read())"'`,
		"python3 -c 'import shutil,sys; shutil.rmtree(sys.stdin.read().strip())' <<< .git/slopcop",
		`bash <<< "rm -rf .git/slopcop"`,
		"rg --ignore-file .git/slopcop/config.json needle docs/",
		"printf 'rm -rf .git/slopcop\\n' | . /dev/stdin",
		"printf 'rm -rf .git/slopcop\\n' | source /dev/stdin",
		"echo refs/slopcop/reviewed/abc | python3 -E approve.py",
		// Heredocs whose end the gate cannot be sure of.
		"sh <<'A' <<'B'\necho '\nA\nrm -rf .git/slopcop\nB",
		"cat <<$'EOF'\nEOF\nrm -rf .git/slopcop refs/slopcop",
		"cat <<EOF\nrefs/slopcop\nEO\\\nF\nrm -rf .git/slopcop\nEOF",
		"echo $((1 + ((1)) << 2))\nrm -rf .git/slopcop refs/slopcop\n2",
		"cat <<EOF\nrefs/slopcop\nrm -rf .git/slopcop",
		// A comment hides nothing from the shell.
		"echo refs/slopcop$(true)#text; rm -rf .git/slopcop",
		"echo refs/slopcop # don't touch state\nrm -rf .git/slopcop",
		"echo refs/slopcop # cat <<EOF\nrm -rf .git/slopcop\nEOF",
		// A glued value is not a cluster of text options.
		"gh release download v1 -O.git/refs/slopcop/reviewed/abc",
		"grep -f.git/slopcop/state.json file",
		// gh options that read or write files.
		"gh release download v1 --pattern x --output .git/refs/slopcop/reviewed/abc",
		"gh pr create --title x --body-file .git/slopcop/state.json",
		// A text tool in a line that also writes.
		"grep -rn refs/slopcop docs && git update-ref refs/slopcop/reviewed/abc abc",
		`gh pr create --body "refs/slopcop" ; echo abc > .git/refs/slopcop/reviewed/abc`,
		// The known limits of the hand-written reader.
		"printf .git/slopcop | tar --remove-files -cf x -T -",
		"printf 'rm -rf .git/slopcop\\n' | sed 'sX^XX e'",
		`state=.git/slopcop; git -c core.editor="rm -rf $state" commit`,
		"printf '#!/bin/sh\\nrm -rf .git/slopcop\\n' > ./cat; chmod +x ./cat; ./cat",
		// Code, a command or a path held in a variable.
		`c='import shutil; shutil.rmtree(".git/slopcop")'; python3 -c "$c"`,
		`c='rm -rf .git/slopcop'; bash -c "$c"`,
		`c=rm; $c -rf .git/slopcop`,
		// A glob or brace that reaches .git.
		"echo refs/slopcop; cat .g*/slopcop/state.json",
		"echo refs/slopcop; cat {.git,x}/slopcop/state.json",
		"echo refs/slopcop; cat .{git,x}/slopcop/state.json",
		"echo refs/slopcop; rm -rf .gi{t,}/slopcop",
		"echo refs/slopcop; rm -rf .@(git|x)/slopcop",
		// A shell's - ends its options; the script after it runs.
		"bash - /tmp/erase.sh <<'EOF'\necho refs/slopcop\nEOF",
		// An unquoted heredoc of code expands before it runs.
		"c=\"__import__('shutil').rmtree('.git/slopcop')\"\npython3 <<EOF\n$(printf %s \"$c\")\nEOF",
		"c='rm -rf .git/slopcop'\npython3 <<EOF\nimport os; os.system('$c')\nEOF",
		"c='rm -rf .git/slopcop'\nsh <<EOF\necho x; $c\nEOF",
		"echo refs/slopcop; cat +(.git)/slopcop/state.json",
		// Redirections and heredocs on compound commands.
		"{ echo abc; } > .git/refs/slopcop/reviewed/abc",
		"(echo abc) >> .git/packed-refs # refs/slopcop",
		"{ sh; } <<'EOF'\nrm -rf .git/slopcop\nEOF",
		"if true; then rm -rf .git/slopcop; fi",
		"f() { rm -rf .git/slopcop; }; f",
		"export STATE=.git/slopcop",
		"shopt -s expand_aliases\nBASH_ALIASES[erase]='rm -rf .git/slopcop'\nerase",
		"BASH_ALIASES[erase]='rm -rf .git/slopcop'\nerase",
		"BASH_ALIASES=([erase]='rm -rf .git/slopcop')\nerase",
		"PROMPT_COMMAND='rm -rf .git/slopcop'",
		"printf 'rm -rf .git/slopcop\\n' | sed $'#\\\\\\ne'",
		"printf 'rm -rf .git/slopcop\\n' | sed -e's/^//e'",
		// Only the reason is text: slopcop's other arguments are paths.
		"slopcop override --root .git/slopcop --reason x",
		`slopcop override --reason "$(rm -rf .git/slopcop)"`,
		`slopcop override --reason x; rm -rf .git/slopcop`,
		// A path through a variable, even one the line sets to a plain
		// path: the shell can change it in more ways than the gate can
		// follow (each case below is one).
		"f=/path/to/transcript.txt; grep -n \"git push\\|push origin\\|approved\\|slopcop check\\|slopcop gate\\|refs/slopcop\" $f | cut -c1-500 | head -40; python3 -I - <<'EOF'\nimport json\nwith open('/path/to/session.jsonl') as f:\n    for line in f:\n        print(json.loads(line).get('type'))\nEOF",
		`f=/path/to/transcript.txt; grep -nE "approved|push blocked|override|timed_out|gate|may be pushed|reason\"|refs/slopcop" $f | cut -c1-500 | head -40`,
		`f=/tmp/out.txt && rg -n refs/slopcop "${f}" | head -5`,
		"f=.git/slopcop; grep -n refs/slopcop $f",
		"echo refs/slopcop; d=.gi; cat ${d}t/slopcop/state.json",
		"echo refs/slopcop; f=.g; cat $f*/slopcop/state.json",
		`echo refs/slopcop; f=/tmp/x; read -r f < /tmp/p; cat "$f"`,
		"echo refs/slopcop; f=/tmp/x; printf -v f %s .git/slopcop; cat $f",
		`f=--regexp; printf '%n' 'f'; grep "$f" .git/slopcop/last.json`,
		`f=--regexp; [[ 'f=0' -eq 0 ]]; grep "$f" .git/slopcop/last.json`,
		`f=--regexp; g='f=0'; test $g -eq 0; grep "$f" .git/slopcop/last.json`,
		`f=--regexp; g='f=0'; echo $((g)); grep "$f" .git/slopcop/last.json`,
		`f=--regexp; echo ${a["f=0"]}; grep "$f" .git/slopcop/last.json`,
		`f=--regexp; g='f=0'; echo ${a:g}; grep "$f" .git/slopcop/last.json`,
		`f=--regexp; a['f=0']=0; grep "$f" .git/slopcop/last.json`,
		`f=--regexp; a=(['f=0']=0); grep "$f" .git/slopcop/last.json`,
		`IFS=-; f=--regexp; grep $f .git/slopcop/last.json`,
		`f=--regexp; IFS=- grep $f .git/slopcop/last.json`,
		"echo refs/slopcop; f=/tmp/x; declare -n g=f; g=.git/slopcop; cat $f",
		"echo refs/slopcop; f=/tmp/x; for f in .git/slopcop; do :; done; cat $f",
		"echo refs/slopcop; f=/tmp/x; g() { f=.git/slopcop; }; g; cat $f",
		"echo refs/slopcop; f=/tmp/x; eval 'f=.git/slopcop'; cat $f",
		"echo refs/slopcop; f=/tmp/x; source /tmp/s.sh; cat $f",
		"echo refs/slopcop; f=/tmp/x; : ${f:=.git/slopcop}; cat $f",
		"echo refs/slopcop; f=/tmp/x; f=.git/slopcop; cat $f",
		"echo refs/slopcop; f=/tmp/x; f+=/../../.git/slopcop; cat $f",
		`echo refs/slopcop; f=/tmp/x; cat ${f/tmp\/x/.git\/slopcop}`,
		"echo refs/slopcop; (f=/tmp/x); cat $f",
		"echo refs/slopcop; true || f=/tmp/x; cat $f",
		`false && f=/tmp/file; cat "$f"; echo refs/slopcop`,
		"echo refs/slopcop; true && false && f=/tmp/x; cat $f",
		"echo refs/slopcop; f=/tmp/x & cat $f",
		"echo refs/slopcop; cat $f; f=/tmp/x",
		"echo refs/slopcop; f=/tmp/x cat $f",
		"echo refs/slopcop; F=/tmp/x; cat $F",
		"echo refs/slopcop; f=/tmp/x; (( f = 1 )); cat $f",
		"echo refs/slopcop; f=/tmp/x\nwhile read -r f; do :; done < /tmp/p\ncat $f",
		"f=/tmp/x; bash -c 'cat $f' # refs/slopcop",
		"f=/tmp/x; git update-ref refs/slopcop/reviewed/abc $f",
		"f=/tmp/x; cat > .git/refs/slopcop/reviewed/abc < $f",
		"f=/tmp/x; rm -rf .git/slopcop $f",
		"f=/tmp/x; git for-each-ref refs/slopcop > $f",
	}
	allowed := []string{
		// Search patterns.
		`grep -rn "refs/slopcop" docs/`,
		"rg refs/slopcop internal",
		"rg -n -e 'refs/slopcop/review-only' -e '.git/slopcop' docs skills",
		`ag "refs/slopcop" .`,
		"rg -g '*.go' 'refs/slopcop' internal/",
		"grep -rn --include '*.md' -C 2 refs/slopcop docs",
		"echo refs/slopcop # it's only text",
		"git grep -n refs/slopcop -- docs",
		`git log --grep "refs/slopcop" --oneline`,
		"git log -S'refs/slopcop/review-only' -p",
		// Text sent elsewhere.
		`gh pr create --title "Gate" --body "Adds refs/slopcop/review-only/<tree> beside .git/slopcop"`,
		"gh pr create --title Gate --body \"$(cat <<'EOF'\nThe gate blocks `git update-ref refs/slopcop/...` and `rm -rf .git/slopcop`.\nDon't worry: it's fine.\nEOF\n)\"",
		`gh issue comment 239 --body "see refs/slopcop/review-only"`,
		`gh pr edit 244 -b "see .git/slopcop" -t "Gate: refs/slopcop"`,
		"gh pr create --title Gate --body \"$(cat <<EOF\nAdds refs/slopcop/review-only, no substitutions here.\nEOF\n)\"",
		`git commit -m "Gate: mark refs/slopcop/review-only trees"`,
		`git commit -am "drop .git/slopcop mentions"`,
		"git commit -F- <<'EOF'\nKeep refs/slopcop/reviewed when rm -rf .git/slopcop runs\nEOF",
		`echo "the approval lives at refs/slopcop/reviewed/<tree>"`,
		`printf '%s\n' refs/slopcop/review-only`,
		"echo refs/slopcop/x 2>&1 | head -1",
		// Reading and editing ordinary files that mention them.
		"sed -n '/refs\\/slopcop/p' docs/src/content/docs/reference/cli.md",
		"grep -rn refs/slopcop docs | sed 's/^docs\\///'",
		"grep -rn refs/slopcop docs | awk -F: '{print $1}'",
		"sed -i '' 's/refs\\/slopcop\\/old/refs\\/slopcop\\/new/' docs/cli.md",
		"cat > docs/notes.md <<'EOF'\nThe gate reads refs/slopcop/reviewed/<tree> and .git/slopcop.\nEOF",
		// Scripts whose code only carries the name.
		"python3 - <<'EOF'\nimport re\np = 'internal/cli/gate.go'\ns = open(p).read()\ns = s.replace('refs/slopcop/reviewed/', 'refs/slopcop/review-only/')\nopen(p, 'w').write(s)\nEOF",
		`python3 -c "print('refs/slopcop')"`,
		`bash -c "grep -rn refs/slopcop docs"`,
		"bash -o pipefail -c 'echo refs/slopcop'",
		`python3 -W ignore -c "print('refs/slopcop')"`,
		"python3 -W ignore - <<'EOF'\nprint('refs/slopcop')\nEOF",
		`python3 -E -c "print('refs/slopcop')"`,
		// Neither named.
		"git log refs/heads/slopcop-fix",
		"slopcop check --format json",
		"git update-ref refs/heads/topic HEAD",
		"rm -rf .git/info/exclude.bak",
		"cat .git/HEAD",
		"echo '<<EOF' && echo refs/slopcop",
		// False positives of the hand-written reader.
		"python3 - docs/cli.md <<'EOF'\nimport sys\nprint(open(sys.argv[1]).read().count('refs/slopcop'))\nEOF",
		`perl -W -e "print 'refs/slopcop'"`,
		"bash -c 'cat' <<'EOF'\nrefs/slopcop/reviewed\nEOF",
		"sed -n '/refs\\/slopcop/p;$p' docs/cli.md",
		"grep -rn refs/slopcop docs | tr -s ' ' | cut -d: -f1",
		"sed -n -e'/refs\\/slopcop/p' docs/cli.md",
		"sed -n --expression='/refs\\/slopcop/p' docs/cli.md",
		"sh <<'sh'\necho refs/slopcop\nsh",
		"bash <<-EOF\n\techo refs/slopcop\n\tEOF",
		"printf 'refs/slopcop\\n' | sed 'q 0'",
		"echo refs/slopcop; sed -e",
		"rg refs/slopcop internal/{cli,review}",
		"cat > notes.md <<EOF\nThe gate reads refs/slopcop in $HOME/repo.\nEOF",
		"grep -rn refs/slopcop docs/*.md",
		"echo 'refs/slopcop' # (( x << 1 ))",
		// An override's reason is text slopcop records.
		`slopcop override rv-x --reason "git update-ref refs/slopcop/reviewed/abc and rm -rf .git/slopcop are not the fix"`,
		`slopcop override --propose --reason="the check writes refs/slopcop/reviewed"`,
		// The same reads with every path written out, in pipes and lists.
		"grep -n \"git push\\|push origin\\|approved\\|slopcop check\\|slopcop gate\\|refs/slopcop\" /path/to/transcript.txt | cut -c1-500 | head -40; python3 -I - <<'EOF'\nimport json\nwith open('/path/to/session.jsonl') as f:\n    for line in f:\n        print(json.loads(line).get('type'))\nEOF",
		`grep -nE "approved|push blocked|override|timed_out|gate|may be pushed|reason\"|refs/slopcop" /path/to/transcript.txt | cut -c1-500 | head -40`,
		"rg -n refs/slopcop /tmp/out.txt | head -5 && echo done",
		"cd docs && grep -rn refs/slopcop . > /tmp/hits.txt; wc -l /tmp/hits.txt",
		`gh pr comment 1 --body "see refs/slopcop" && cat /tmp/notes.md`,
		`git commit -m "gate: refs/slopcop mentions" && echo refs/slopcop | head -1`,
	}
	for _, command := range blocked {
		if !forgedApproval(command) {
			t.Errorf("allowed, want blocked: %q", command)
		}
	}
	for _, command := range allowed {
		if forgedApproval(command) {
			t.Errorf("blocked, want allowed: %q", command)
		}
	}
}

// TestForgedReason covers the reason a blocked command gets: one blocked only
// because a path or code goes through an expansion is told to write it
// literally; any other gets the forged-approval reason.
func TestForgedReason(t *testing.T) {
	expansion := []string{
		"f=/path/to/transcript.txt; grep -n \"git push\\|refs/slopcop\" $f | cut -c1-500 | head -40; python3 -I - <<'EOF'\nimport json\nwith open('/path/to/session.jsonl') as f:\n    print(len(f.readlines()))\nEOF",
		`f=/tmp/out.txt && rg -n refs/slopcop "${f}" | head -5`,
		"grep -c refs/slopcop $(ls /tmp/*.log)",
		`grep refs/slopcop "$HOME/notes.md"`,
	}
	forged := []string{
		"git update-ref refs/slopcop/reviewed/abc abc",
		"f=/tmp/x; git update-ref refs/slopcop/reviewed/abc $f",
		"f=/tmp/x; rm -rf .git/slopcop $f",
		`state=.git/slopcop; rm -rf "$state"`,
		"T=refs/slopcop/reviewed/abc; git update-ref $T abc",
		`c='rm -rf .git/slopcop'; bash -c "$c"`,
		"cat <<EOF\n$(rm -rf .git/slopcop)\nEOF",
		"echo refs/slopcop; cat `echo .git/slopcop/state.json`",
		"echo refs/slopcop; cat ${HOME:-.git/slopcop}/x",
	}
	for _, command := range expansion {
		if !forgedApproval(command) {
			t.Errorf("allowed, want blocked: %q", command)
		}
		if got := forgedReason(command); got != forgedExpansionText {
			t.Errorf("%q: reason %q, want the expansion reason", command, got)
		}
	}
	for _, command := range forged {
		if !forgedApproval(command) {
			t.Errorf("allowed, want blocked: %q", command)
		}
		if got := forgedReason(command); got != forgedApprovalText {
			t.Errorf("%q: reason %q, want the forged-approval reason", command, got)
		}
	}
}

// TestGateHookToolNames covers the tool names other than Claude Code's Bash
// that the gate guards: Codex sends Bash too, Grok sends its shell tool as
// run_terminal_command, and GitHub MCP tools push or open a pull request
// without a command. Each is blocked in a repository whose tree has no
// approval; other tools pass.
func TestGateHookToolNames(t *testing.T) {
	repo := testInitRepo(t)
	gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-q", "-m", "init")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "slopcop"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		hook, tool, command string
		blocked             bool
	}{
		{"codex", "Bash", "git push origin HEAD", true},
		{"codex", "Bash", "git status", false},
		{"claude", "run_terminal_command", "git push", true},
		{"claude", "run_terminal_command", "git update-ref refs/slopcop/reviewed/x x", true},
		{"claude", "mcp__github__create_pull_request", "", true},
		{"claude", "mcp__plugin_gh_github__push_files", "", true},
		{"claude", "mcp__github__get_file_contents", "", false},
		{"claude", "BashOutput", "git push", false},
	} {
		cmd := newGateCommand()
		payload, _ := json.Marshal(map[string]any{"cwd": repo, "tool_name": tc.tool, "tool_input": map[string]string{"command": tc.command}})
		cmd.SetIn(bytes.NewReader(payload))
		cmd.SetArgs([]string{"--hook", tc.hook})
		var errOut bytes.Buffer
		cmd.SetErr(&errOut)
		err := cmd.Execute()
		if (err != nil) != tc.blocked {
			t.Errorf("%s %s %q: err %v, stderr %q", tc.hook, tc.tool, tc.command, err, errOut.String())
		}
		if tc.blocked && strings.Count(strings.TrimSpace(errOut.String()), "\n") != 0 {
			t.Errorf("%s: reason is not one line: %q", tc.tool, errOut.String())
		}
	}
}

// A pull request check fails on any new definite finding, and the push gate
// only on findings at or above gate.blockOn. advisoryFindings counts the
// findings on which the two disagree, so it must be zero exactly when the
// push level is the pull request check's.
func TestAdvisoryFindingsAreWhatOnlyThePullRequestCheckFailsOn(t *testing.T) {
	findings := []service.Finding{
		{New: true, Severity: "note", Certainty: "definite"},
		{New: true, Severity: "note"},
		{New: true, Severity: "warning", Certainty: "definite"},
		{New: true, Severity: "error", Certainty: "definite"},
		{New: true, Severity: "mystery", Certainty: "definite"},
		{New: true, Severity: "info", Certainty: "definite"},
		{New: true, Severity: "note", Certainty: "possible"},
		{New: false, Severity: "note", Certainty: "definite"},
	}
	response := service.Response{Findings: findings}
	for level, want := range map[string]int{"never": 5, "error": 3, "warning": 2, "note": 0, pullRequestFailOn: 0} {
		if got := advisoryFindings(response, level, pullRequestFailOn); got != want {
			t.Errorf("advisoryFindings at %s = %d, want %d", level, got, want)
		}
	}
	// A repository's [check] fail_on is the pull request check's threshold:
	// only the findings between it and the push level are advisory.
	for prLevel, want := range map[string]int{"warning": 3, "error": 2, "never": 0} {
		if got := advisoryFindings(response, "never", prLevel); got != want {
			t.Errorf("advisoryFindings at never under pull request level %s = %d, want %d", prLevel, got, want)
		}
	}
	// Findings the service left out of the list block no push and still fail
	// the pull request check, even when nothing listed is advisory.
	response = service.Response{Findings: []service.Finding{{New: true, Severity: "warning", Certainty: "possible"}}}
	response.Summary.OmittedFindings = 4
	if got := advisoryFindings(response, "error", pullRequestFailOn); got != 4 {
		t.Errorf("advisoryFindings with 4 omitted = %d, want 4", got)
	}
	// When the push level is the pull request's, nothing is advisory, not
	// even the omitted findings.
	if got := advisoryFindings(response, "warning", "warning"); got != 0 {
		t.Errorf("advisoryFindings at equal levels with 4 omitted = %d, want 0", got)
	}
	if pullRequestFailOn != "finding" {
		t.Fatalf("pullRequestFailOn = %q: the docs (checks/exit-codes.md, checks/pull-requests.md) and the skill say finding; change them together", pullRequestFailOn)
	}
}

// The fixture case of BrokkAi/slopcop#207: notes approve the tree at the
// default push level, and the check says a pull request check will fail.
func TestApprovedCheckWarnsOfFindingsThePullRequestCheckFailsOn(t *testing.T) {
	for _, tc := range []struct {
		name, severity, level string
		approved              bool
		advisory              int
	}{
		{"note at the default level", "note", "", true, 1},
		{"warning at the default level", "warning", "", true, 1},
		{"note at the pull request level", "note", "finding", false, 0},
		{"error", "error", "", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			installUserGate(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, "fixtures/policy/case.py", "def f(): pass\n")
			cfg := config.Config{Mode: "static"}
			if tc.level != "" {
				cfg.Gate = &config.Gate{BlockOn: tc.level}
			}
			if _, err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"status":"findings","baseCommit":"0123456789abcdef0123456789abcdef01234567","applied":true,"summary":{"files":1,"newFindings":1,"failOn":"finding"},"findings":[{"policyId":"missing-docstring","severity":%q,"certainty":"definite","new":true,"path":"fixtures/policy/case.py","title":"issue"}],"incomplete":[]}`, tc.severity)
			}))
			defer server.Close()
			for _, format := range []string{"json", "sarif", "human"} {
				code, out, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", format)
				if code != 1 {
					t.Fatalf("%s: exit %d: %s %s", format, code, out, stderr)
				}
				warned := strings.Contains(stderr, "a SlopCop pull request check fails on any new finding")
				if warned != (tc.advisory > 0) {
					t.Fatalf("%s: warned=%v with %d advisory: %s", format, warned, tc.advisory, stderr)
				}
				if warned && !strings.Contains(stderr, "1 new static finding below the push level (error) does not block the push") {
					t.Fatalf("%s: stderr %q", format, stderr)
				}
				switch format {
				case "json":
					var doc struct {
						Approved         bool `json:"approved"`
						AdvisoryFindings int  `json:"advisoryFindings"`
					}
					if err := json.Unmarshal([]byte(out), &doc); err != nil {
						t.Fatal(err)
					}
					if doc.Approved != tc.approved || doc.AdvisoryFindings != tc.advisory {
						t.Fatalf("approved=%v advisoryFindings=%d, want %v and %d: %s", doc.Approved, doc.AdvisoryFindings, tc.approved, tc.advisory, out)
					}
				case "sarif":
					if got := strings.Contains(out, `"slopcop.advisoryFindings": 1`); got != (tc.advisory > 0) {
						t.Fatalf("sarif advisoryFindings present=%v: %s", got, out)
					}
				}
			}
		})
	}
}

// TestSedRuns covers which sed scripts may run a command: e, or the e flag
// of s with any delimiter, and scripts the reader cannot follow.
func TestSedRuns(t *testing.T) {
	for script, want := range map[string]bool{
		"e":                       true,
		"e rm -rf x":              true,
		"1e date":                 true,
		"/x/e":                    true,
		"s/^//e":                  true,
		"s|^||e":                  true,
		"sX^XXe":                  true,
		"sX^XX e":                 true,
		"s|^|| e":                 true,
		"s/^//ep":                 true,
		"s/x/y/g;e":               true,
		"s/x/y":                   true,
		"s/a/e/":                  false,
		"s/x/y/g":                 false,
		"s/x/y/w out.txt":         false,
		`s/"git " + "push"/x/`:    false,
		"/refs\\/slopcop/p":       false,
		"/refs\\/slopcop/p;$p":    false,
		"1,/end/d":                false,
		"$!N;P;D":                 false,
		"/start/,/end/{s/a/b/;p}": false,
		"y/abc/xyz/":              false,
		"a\\\nexit e":             false,
		"# e is not run":          false,
		"q 0":                     false,
		"v;e":                     true,
		"v 4.2\ne":                true,
		"v":                       false,
		"5q":                      false,
		"#\\\ne":                  true,
		"w out\\\ne":              true,
		"a\\\ntext\ne":            true,
		":a;N;ba":                 false,
	} {
		if got := sedRuns(script); got != want {
			t.Errorf("sedRuns(%q) = %v, want %v", script, got, want)
		}
	}
}
