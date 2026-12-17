---
title: Claude Code
description: "Where the SlopCop skill lives for Claude Code, how to invoke it, the Stop hook that checks what a session wrote, and the one line to add to CLAUDE.md."
sidebar:
  order: 2
---

## Local review

By default, `slopcop check` runs the hosted static check and local review
concurrently, once reviewers are configured (`slopcop init` picks them). With
none configured, or in a CI job, it runs only the static check. `--mode static` runs only the hosted check; `--mode ai` runs only
review without a SlopCop login, enabled repository, or supported origin.
`--static` and `--ai` are shortcuts. The review uses Node.js with `npx` and
existing harness logins. The prompt carries the captured diff. Reviewers read repository content,
which is untrusted. Claude and DeepSeek reviewers may only read and search
files in a temporary copy of the change; Slopcop refuses their requests to run commands, change files, or read outside it, but a read outside the checkout that your own Claude Code settings allow is never asked about. Codex
reviewers read a temporary copy of the change in Codex's read-only sandbox, which denies reads of the checkout and your home directory (only its logins and keys when the temporary directory is inside it, as on Windows) but not of system files. A review finding is a model's judgment, while a static finding traces to a rule.

## The skill

`slopcop init` puts the skill in `~/.claude/skills/slopcop/` (or
`$CLAUDE_CONFIG_DIR/skills/slopcop/`) once for every project. Claude uses it
when you ask it to check its change, and you can run it yourself with
`/slopcop`.

```console
slopcop init
```

A check updates an existing copy when it differs from the bundled skill, and
installs a skill new in its release next to the ones already there. Where none
is installed it creates none. Login does not install it. Existing copies follow the instructions
of the slopcop version that ran the check. [The agent skill](/agents/skill/)
explains the update and backup rules.

## Check every change

The first check in a repository adds it to your workspace, so there is nothing
to do per repository (`slopcop enable` adds one up front and says which
workspace, if you prefer). To have Claude check every change without being asked, add a line to your
project's `CLAUDE.md`:

```text
Run `slopcop check --if-enabled` before you finish and fix what it reports.
```

Claude runs the check, reads the report, fixes the new findings, and runs it
again until none are left. The skill tells it to pass `--base` with the branch
the change targets when it checks committed work, to read a `possible` finding
before changing code, and to run `slopcop ignore <id>` for a false positive.

## Running the review

The default check includes local review and can take minutes. Run Bash with
`run_in_background: true`, then poll TaskOutput until it finishes. The prompt carries the captured diff. Reviewers read repository content,
which is untrusted. Claude and DeepSeek reviewers may only read and search
files in a temporary copy of the change; Slopcop refuses their requests to run commands, change files, or read outside it, but a read outside the checkout that your own Claude Code settings allow is never asked about. Codex
reviewers read a temporary copy of the change in Codex's read-only sandbox, which denies reads of the checkout and your home directory (only its logins and keys when the temporary directory is inside it, as on Windows) but not of system files. The user-level push gate init
installs in `settings.json` blocks `git push`, `gh pr create`, and the
GitHub MCP tools that push files or open a pull request (`create_pull_request`
and `push_files`, under any server name) until HEAD's tree has a passing
check or valid override. After
checking a dirty tree, commit exactly that state before pushing.

That state includes untracked files no ignore rule excludes, such as a local
config or scratch notes. A passing check lists any it approved, and a push of
a commit that leaves them out is blocked with a message that names them.
Checking again does not help while they are in the checkout: remove them or
add them to the exclude file (`.git/info/exclude`, or in a linked worktree the
file `git rev-parse --git-path info/exclude` names), then check again.

The gate runs before the command line it judges, so it sees the repository as
the line finds it. A line that commits and then pushes, such as
`git commit -m "..." && git push`, would be judged on HEAD before the commit.
So when the gate can tell exactly which tree the commit will create, it
judges that tree instead, and lets the push through when that tree has a
passing check or override. It can tell when the line, up to its last push, is
only these commands joined by `&&`, each written out with no `$`, backtick,
glob, `cd`, `git -C` or redirection other than `2>&1`:

- `git add -A`, `git add -u` or `git add` of literal paths, before the commit;
- `git commit` or `git commit -a`, with `-m`, `-q`, `-s`, `-n`, `-S` and
  similar options, and only `user.name`, `user.email` or `commit.gpgsign` set
  with `git -c`;
- `git status`, `git push` of HEAD (no refspec, `HEAD`, or the current branch,
  optionally with `:<destination>`), and `gh pr create`, after it.

It replays the adds, and `-a`, on a copy of the index, with new objects going
to a temporary directory, so your index and object store stay as they are.
For example, after `slopcop check` approves the working tree,
`git add -A && git commit -m "..." && git push` goes through.

Any other line that runs `git commit`, or another git command that may move
HEAD (`merge`, `rebase`, `reset`, `pull`, `checkout`, an alias), before it
pushes or runs `gh pr create` is refused in every guarded repository, whatever
the old HEAD's approval, with the reason. That covers `--amend`, a commit
with paths, `--only`, `--include`, `--patch`, `--allow-empty`, a `-c` that
could change what is committed or pushed, `;` or `||` between the commands,
anything before the commit that may change files, and a merge, cherry-pick,
revert or rebase in progress, and a line that stages files when a changed or
untracked file has a `filter` attribute, whose clean filter might give other
bytes the second time. It also
covers every repository with a hook
that runs during a commit (`pre-commit`, `prepare-commit-msg`, `commit-msg`,
`post-commit`, `post-index-change` or `reference-transaction`, in the hooks
directory, `core.hooksPath` or a `hook.*` config). Such a hook could change
what the commit holds, and the gate judges a command line once, before it
runs, so nothing would judge the push again afterwards. For the same reason,
a line that pushes twice (or pushes, then runs `gh pr create`) is refused in a
repository with a `pre-push` hook, which could move HEAD before the second. For those, commit
first, then push in a separate command once the committed tree is approved.
`git checkout -b <branch>` or
`git switch -c <branch>` with no start point leaves HEAD's commit as it is,
so it may come before the push.

The gate is a guard for the agent's workflow, not a security boundary. It
checks HEAD in each repository the push runs in, following `cd`, `git -C` and
`--git-dir` on the command line; it does not expand shell aliases. A push
that does not spell `git push` counts too, where the line shows it:
`git subtree push`, `git lfs push`, a git alias the same line sets
(`git config alias.p push && git p`), a subcommand that an expansion or
`xargs` supplies (`git ${ACTION:-push}`, `echo push | xargs git`), `git` named
through an expansion (`G=git; $G push`), and a git hook the line writes a push
into and then runs git. The gate judges HEAD's tree for these, or asks for a
plain `git push` when it cannot tell where one runs. A
`git push` that names its refspecs is judged on the commits it sends instead:
a tag or branch whose commit the remote already has passes (such as a release
tag of a merged commit, pushed from a checkout whose HEAD is elsewhere), and
any other commit needs a passing check of its own tree. That holds for
`git tag v1.2.3 && git push origin v1.2.3` and `git push --tags origin` too,
when nothing else runs on the line but a `cd` or an output filter and `git tag`
names HEAD or a commit id, full or abbreviated (`git tag v1.2.3 4f2a91c`), not
a branch name; otherwise the gate judges HEAD's tree, and its
block message names the commands that made it. It matches commands by text, so it can also block an unquoted
mention such as `echo git push`; `git push` inside a quoted argument (a commit
message, a `sed` script) or a heredoc of data does not count. Neither does
Python or Node code that starts no process, such as an edit script from a
heredoc or one the command writes with `cat > edit.py <<'EOF'` and then runs.
Code that can run a command
does count: `bash -c`, `eval`, a heredoc fed to a shell, or interpreter code
that starts a process. So does such text when the line puts it where another
command on the line could run it: in a variable, a loop's list, or a file.
Notes in a plain document (`.md`, `.txt`, `.log`) count only beside a command
that could run them: one that names the file, as `sh notes.txt` does, or may
through a glob or a variable; one that runs code the line gives it
(`bash -c`, `python3 -c`, `eval`); or one that sweeps up files (`find`,
`xargs`). A script, a Makefile, a source file or a test file counts beside any
program the gate does not know, as `make` or `go test` may load it unasked. When the gate blocks
a line that has no push command of its own, the block message says which text
it read as one, why, and how to run the line if it pushes nothing: most often
as separate command lines. Pushes from
your own terminal are not affected.
It also blocks any command that could write, remove or read `refs/slopcop/` or
`.git/slopcop`, where approvals and gate state are kept, so the agent cannot
forge an approval or turn the gate off. A command that only mentions them as
text, such as a `grep` pattern or a pull request body, passes; see the
[CLI reference](/reference/cli/#slopcop-config-and-slopcop-override) for
the rule.
The gate activates after a check creates SlopCop state in a repository, so a
machine-wide install does not block unrelated projects.

## The Stop hook

`slopcop init` also adds a user-level `Stop` hook to Claude Code's
`settings.json`, and leaves everything else in the file as it was. When Claude
stops, the hook checks the working tree through the same hosted API, but only
when the session wrote files in the repository (or
a dependency manifest or lockfile changed), slopcop is signed in with the
repository active or not yet added to the workspace, and the tree differs from the last check in the session.

New findings in files the session wrote are handed back to Claude to fix, once
for a given tree and at most twice in a row. Then Claude is let go and you are
told what remains. The hook runs as `slopcop hook claude || true`, so a slopcop
that cannot run it still lets the agent stop.

[The Stop hook](/agents/stop-hook/) has the full rules, and
`slopcop init --no-hooks` or `--remove-hooks` turn it off.

## What the CLI reads from the session

Claude Code names its session in the commands it runs
(`CLAUDE_CODE_SESSION_ID`). From that session's transcript under
`~/.claude/projects` (or `$CLAUDE_CONFIG_DIR/projects`), subagents included,
the CLI reads the model and effort behind each file Claude wrote: each
successful Write, Edit, MultiEdit, or NotebookEdit gives a model, an effort, and
a file. The static half sends only these attribution fields to SlopCop,
never the conversation, tool input, or file contents from the session. The
review half also reads the user's messages from the transcript for intent
and includes them and the diff in prompts sent to the chosen reviewer model
providers under your own logins. Review data does not go to SlopCop. Use
`--mode static` to avoid local model review.
`slopcop --verbose` prints it.

## Dogfooding tip

Agents typically run `slopcop` after committing, often after pushing. On a
branch whose upstream already has every commit, the default base falls back to
the merge base with `origin/HEAD`, so the check still covers the branch. On the
default branch itself, with nothing unpushed, the patch is empty: the report
says `emptyChange: true` and stderr suggests `--base`. Tell Claude which branch
the change targets, for example `slopcop --base origin/main`, when it checks
committed work.
