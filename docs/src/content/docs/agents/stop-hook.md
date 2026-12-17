---
title: The Stop hook
description: "The automatic check hook slopcop init installs for Claude Code, Codex, Grok, GitHub Copilot CLI, the Grok Build desktop app (formerly Cursor) and OpenCode. When it runs, what it hands back to the agent, how it stays quiet, and how to remove it."
sidebar:
  order: 8
---

`slopcop init` adds a static-only `Stop` hook at user level for Claude Code,
Codex, Grok, Copilot CLI, the Grok Build desktop app (formerly Cursor) and OpenCode, and
leaves everything else in each file as it was:

| File | Harness |
| --- | --- |
| `settings.json` under `CLAUDE_CONFIG_DIR`, or `~/.claude` | Claude Code |
| `hooks.json` under `CODEX_HOME`, or `~/.codex` | Codex |
| `hooks/slopcop.json` under `GROK_HOME`, or `~/.grok` | Grok |
| `settings.json` under `COPILOT_HOME`, or `~/.copilot` | GitHub Copilot CLI |
| `~/.cursor/hooks.json` | Grok Build desktop app, formerly Cursor (see [Grok Build desktop](/agents/cursor/)) |
| `plugins/slopcop.js` under `$XDG_CONFIG_HOME/opencode`, or `~/.config/opencode` | OpenCode |

One install covers every checkout. Kimi Code keeps its hooks in `config.toml`,
which init does not edit; see
[Grok and Kimi Code](/agents/grok-kimi/) to add the hook there.

Codex runs a new or changed user-level hook only once you trust it: open Codex
and review it with `/hooks`. Init never writes that trust itself. The hook
stays the same from one release to the next, so an update does not ask for it
again.

The hook is a backstop, not a replacement. The skill keeps telling the agent to
check as it works; the hook catches a session that stopped without doing so.

OpenCode runs hooks only as JavaScript plugins, so its hook is a small plugin
file of SlopCop's own, which hands each event to `slopcop` and does what it
answers; see [OpenCode](/agents/opencode/#the-stop-hook-and-push-gate).

The Claude Code, Codex, Grok, Copilot CLI and Grok Build desktop settings also get a push gate (the desktop app's on `beforeShellExecution`, the others' on PreToolUse), and
OpenCode's plugin runs the same gate before a tool runs. It
blocks `git push`, `gh pr create`, and the GitHub MCP tools that push files or
open a pull request until HEAD's tree has a passing check or valid override.
The gate leaves a repository alone until SlopCop has created review state
there, so installing it machine-wide does not block unrelated pushes. It
judges a command line before any of it runs, and lets
`slopcop override --reason "..." && git push` through when the latest review
is of HEAD's tree, so the override approves exactly what the push sends; a line
joined by `;` or a newline, or with another command between the override and
the push, is refused, and the override has to run as its own command first.
A line that commits and then pushes, such as
`git add -A && git commit -m "..." && git push`, is judged on the tree the
commit will create when the gate can replay it exactly, and refused otherwise
([Claude Code](/agents/claude-code/) lists the forms). The Stop
hook itself remains hosted static-only; it does not run the local review.

## When it checks

When the agent stops, the hook checks the working tree through the same hosted
API, but only when all of these hold:

- the session wrote files in the repository with its edit tools (a Codex
  session's subagents included), or the working tree has a changed dependency
  manifest or lockfile (below);
- slopcop is signed in, and the workspace a check would use
  (`SLOPCOP_WORKSPACE`, the one the checkout is mapped to, or the login's) has the repository active or has never
  added it, in which case the first check adds it. Nothing is sent for a
  repository the workspace has disabled or has past its active limit. When
  the hook's check adds a repository, it says once which workspace that was,
  how it was chosen, and how to check the repository in another one
  ([A workspace per repository](/account/workspaces/#a-workspace-per-repository));
- the tree differs from the last check in the session, including a check the
  agent ran by hand. A check whose result the session already has is not sent
  again.

The hook does not wait for `slopcop enable`, and it does not ask before its
first check adds a repository. It stays quiet for a repository the workspace
has disabled or has past its active limit.

### Dependency changes

An agent often adds a dependency through its shell, with `npm install`,
`pnpm add`, `cargo add`, or `uv add`, which no edit tool records. So the hook
also checks when git shows one of these files changed, added, or untracked in
any directory of the repository: `package.json`, `package-lock.json`,
`npm-shrinkwrap.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`,
`bun.lockb`, `Cargo.toml`,
`Cargo.lock`, `pyproject.toml`, `uv.lock`, `poetry.lock`, `requirements*.txt`,
`go.mod`, and `go.sum`. Files git ignores and those under `node_modules` do not
count.

The hook recognises these files by name only: it never reads them, runs a
package manager, or asks an advisory database. The hosted check reads them like
any other file in the change. A changed dependency file counts as one the
session wrote, so its new findings are handed to the agent like those in files
it edited, even if the file was already changed when the session began.

## What it hands back

New findings in files the session wrote are handed to the agent to fix, once
for a given tree and at most twice in a row. Then the agent is let go and you
are told what remains. A finding ignored with `slopcop ignore` is not handed
back. New findings in other files on the branch are only mentioned.

## How it stays quiet

The hook never keeps the agent going on its own failures. A refusal the service
calls final, such as an expired login, is reported once and the hook stays
quiet for the rest of the session, until a check by hand completes. A brief
outage is only reported.

The hook runs as `slopcop hook claude || true` (and `slopcop hook codex ||
true`, or `|| exit /b 0` under Windows' `cmd`; OpenCode's plugin ignores a
failed run), so even a `slopcop` that cannot
run it, such as an older one first on `PATH`, lets the agent stop. Init warns
when that is the case, because no check would run.

When the hook's check goes to a service other than `https://slopcop.com`,
because the [default was changed](/account/sign-in/#the-service-url) or
`SLOPCOP_SERVICE` is set, it says so once in the session: `slopcop: the
automatic check uses service <url>, not https://slopcop.com.`

Hook runs never print the [upgrade notice](/get-started/install/#upgrade-notices)
or the [code health line](/checks/read-a-report/#code-health).

## Turn it off

```console
slopcop init --no-hooks       # install only the skill
slopcop init --remove-hooks   # remove SlopCop's hooks and nothing else
```

To remove everything, skills and binary included, use
[`slopcop uninstall`](/get-started/install/#uninstall).

Ordinary checks do not reinstall a removed hook. The skill remains the way to
check from other harnesses. `slopcop doctor` reports which hooks are
installed; see [Checking your setup](/agents/setup-check/).

## Deploy it for a fleet

An administrator can deploy the hook through Claude Code managed settings or
Codex's managed `requirements.toml` instead of having each user run
`slopcop init`. Where only managed hooks may run, that is required. See
[Managed rollout](/agents/managed-rollout/).
