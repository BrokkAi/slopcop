---
title: SlopCop in your coding agent
description: "How a coding agent checks its own change with SlopCop, reads what it found, and fixes it before handing the work back. The skill, the Stop hook, and the exit codes an agent acts on."
sidebar:
  order: 1
---

Your agent checks its own change with SlopCop, reads what it found, and fixes
it before it hands the work back. Two things make that work without a human in
the loop:

- **The skill.** A set of instructions, bundled in the `slopcop` binary, that
  tells an agent how to run a check, how to read the report, which exit codes
  mean what, and what to do about each. `slopcop init` installs it where your
  agents look for skills. See [The agent skill](/agents/skill/).
- **The Stop hook.** For Claude Code, Codex, Grok, Copilot CLI, the Grok Build desktop app (formerly Cursor) and OpenCode, and Kimi Code when added
  by hand, a hook that runs a check when the agent stops after writing files,
  and hands new findings in those files back to the agent to fix. See
  [The Stop hook](/agents/stop-hook/).

The CLI itself is built for this: it never prompts, the static half sends one
request, and it answers with a closed exit-code contract. Any agent that can run
a shell command can run it. `--if-enabled` skips the static half when the
workspace has disabled the repository; local review still runs in default
`both` mode.

## Local review

By default, `slopcop check` runs the hosted static check and local review
concurrently, once reviewers are configured (`slopcop init` picks them). With
none configured, or in a CI job, it runs only the static check. `--mode static` runs only the hosted check; `--mode ai` runs only
review without a SlopCop login, enabled repository, or supported origin.
`--static` and `--ai` are shortcuts. The review uses Node.js with `npx` and
existing harness logins. The prompt carries the captured diff. Reviewers read repository content,
which is untrusted. Claude and DeepSeek reviewers may only read and search
files in a temporary copy of the change; Slopcop refuses their requests to run
commands, change files, or read outside it, but a read outside the checkout that
your own Claude Code settings allow is never asked about. Codex
reviewers run in Codex's read-only sandbox. A review finding is a model's judgment, while a static finding traces to a rule.

## Set up

For the hosted static check, sign in once with `slopcop login` and run
`slopcop init` once to install the user-level skills, Stop hooks and push gates.

Then open your agent in any repository you want checked: its first check adds
the repository to your workspace. Repositories are free; a check uses one of the
workspace's free checks for the month, and runs at no charge past those while
paid plans are coming soon. To add one ahead of its
first check, or to pick its workspace:

```console
slopcop enable   # optional: add this checkout, say which workspace, run its first check
```

The agent can also check a repository the workspace has never added: the check
adds it. A check of one the workspace has disabled exits `4` with
`repository_disabled`; an automatic check can use `--if-enabled` to skip its
static half. Local review still runs in default `both` mode. `slopcop status`
shows where a checkout stands.

`slopcop init` names what it did. It is machine-wide and safe to rerun; fresh
checkouts do not need another install. See the
[Quickstart](/get-started/quickstart/).

## How a check works

1. Your agent runs `slopcop`, because the skill tells it to, because you asked,
   or because the Stop hook fired. The hook sends nothing for a repository the
   workspace has disabled or has past its active limit.
2. The CLI builds one git patch from the merge base with your upstream branch
   to the working tree: unpushed commits, unstaged edits, and untracked files.
   Git-ignored files stay out.
3. The service applies the patch at that base commit in its own clone and runs
   Bifrost over the files the change writes. Your code is read, never run, and
   sent to local reviewers only in the default `both` mode. The hosted
   check is rule-based, with one exception: the similar-function check sends
   function source to an embedding provider and a model. See
   [Data and privacy](/account/privacy/).
4. The report comes back. New findings, on lines the change added or touched,
   fail the check. Findings already in the code are counted, never failed.
5. The agent fixes the new findings and checks again, until none are left. A
   false positive it ignores with `slopcop ignore <id>`, and later checks leave
   it out.

## The exit codes an agent acts on

| Exit | Meaning | What the agent does |
| --- | --- | --- |
| `0` | Selected halves passed, or the static half was skipped. | Inspects the report; a skip is not a static pass. |
| `1` | Static or review findings. | Fixes them and checks again. |
| `2` | A half failed or was incomplete. | Reports which rules did not complete. Never reads it as all clear. |
| `3` | Still running when `--timeout` ran out. | Runs the same check again; it picks up the same analysis. |
| `4` | The check was refused and only a person can clear it: sign in, credits, access, or enabling the repository. | Stops and tells you the code and remedy. |

[Exit codes](/checks/exit-codes/) has the full table, including interrupts.

## Which models wrote what

Run by Claude Code, Codex or Pi, a check also sends which models wrote each changed
file, read from the session's own record, so a finding can be traced to the
model that wrote its line. For static attribution, the CLI reads only the model,
effort, and file of each edit. The local review also reads the user's messages
for intent; see [Data and privacy](/account/privacy/). Run outside an
agent, a check sends none of it. `slopcop --verbose` prints what it would send.
See [Data and privacy](/account/privacy/).

## Per agent

- [Claude Code](/agents/claude-code/): the user-level skill, `/slopcop`, the
  Stop hook and push gate in `settings.json`, and the line for `CLAUDE.md`.
- [Codex](/agents/codex/): `.agents/skills/slopcop/`,
  `$slopcop`, trusting the hook with `/hooks`, and the line for `AGENTS.md`.
- [Pi](/agents/pi/): the skill, and the models the session file records; no
  Stop hook.
- [Other agents](/agents/other-agents/): opencode, and anything with a shell.
- [MCP reference](/agents/app-builders/): Lovable, Bolt, and other agents
  with no shell, which check over SlopCop's hosted MCP server. It runs the
  hosted check only, without local review or the push gate, so an agent with a
  shell should use the CLI.
