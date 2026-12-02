---
title: Grok Build desktop (formerly Cursor)
description: "The Stop hook, edit recorder and push gate slopcop init installs for the Grok Build desktop app, formerly Cursor, and what a check from its Stop hook sends about the models that wrote the change."
sidebar:
  order: 4
---

Cursor is now Grok Build. The Cursor editor became the Grok Build desktop
app, which Grok Build's documentation calls the Agents Window, and it keeps
Cursor's hooks: `~/.cursor/hooks.json`, Cursor's event names and Cursor's
payload. This page covers those hooks. The Cursor Agent CLI gave way to Grok
Build's terminal app, the `grok` command, which has hooks of its own in
`~/.grok`; for that one see [Grok and Kimi Code](/agents/grok-kimi/).

What follows is built from the Agents Window hooks documentation and the
session records Cursor Agent CLI 2026.08.25 writes.

## Checking a change

The first check in a repository adds it to your workspace (`slopcop enable`
does that up front, if you prefer). The desktop app reads the `slopcop` skill from
`~/.agents/skills`, where `slopcop init` installs it. Ask the agent to check
its change, or add the usual line to your project's rules:

```text
Run `slopcop check --if-enabled` before you finish and fix what it reports.
```

## The hooks

`slopcop init` adds three hooks to `~/.cursor/hooks.json` when `~/.cursor`
exists. Cursor runs the hooks of every source, user and project alike, so
SlopCop's sit beside yours: the rest of the file is left as it was, and
`slopcop init --remove-hooks` takes SlopCop's out again.

- **Stop:** `slopcop hook cursor || true` on `stop`. When the agent's turn
  completes after it edited files in the repository, the hook checks the
  change. New findings in those files go back to the agent as a
  `followup_message`, which Cursor sends as your next message. A turn you
  aborted, or that failed, is not followed up. Cursor shows nothing else a
  stop hook says, so the findings that remain after a follow-up are left for
  `slopcop check` to show.
- **Edit recorder:** the same command on `afterFileEdit`. It notes which file
  the agent edited and the model and effort of the generation that made the
  edit, for the Stop hook to read.
- **Push gate:** `slopcop gate --hook cursor` on `beforeShellExecution`, which
  Cursor runs before every command the agent runs in the shell. The gate
  answers every command: it allows those that push nothing, and denies a
  `git push` or `gh pr create` of a tree with no passing check, with the reason
  told to the agent.

The Stop hook counts the times it held the agent itself, and holds it at most
twice in a row, below Cursor's own limit of five follow-ups.

The `grok` terminal app also runs `.cursor/hooks.json`. It sets
`GROK_HOOK_EVENT` for every hook it runs, and there these hooks do nothing:
SlopCop's own hook and gate in `~/.grok/hooks/slopcop.json` check its stops
and pushes.

## What a check sends about the models

Cursor's session records do not name the model: its transcript
(`~/.cursor/projects/<project>/agent-transcripts/`) holds the messages and
tool calls, but no model, effort or tool result. Every hook payload does carry
the model (`model_id`) and its settings (`model_params`, which includes
`effort` when one is set). So the edit recorder writes each edit, with the
model and effort that made it, to a ledger of its own in SlopCop's cache
directory (`slopcop/cursor/<conversation id>.jsonl`), and the Stop hook sends
those as the check's attribution, with the harness `cursor`. A ledger no hook
has written to for 30 days is removed.

A check you or the agent run by hand finds no Cursor session: the commands
Cursor's agent runs carry nothing that names the conversation. Only the Stop
hook's checks are attributed.

## Not yet checked

- These hooks are built from the documentation; the payloads in SlopCop's
  tests follow it, and still need checking against a live session of the
  desktop app.
- A reported bug in some Cursor Agent CLI releases on macOS keeps the CLI from
  loading `~/.cursor/hooks.json`, while project hooks load. Where an older
  Cursor Agent CLI is still in use, the hooks may not run there.
- Cursor can also run Claude Code's hooks. Whether it runs SlopCop's Claude
  Code hooks from `~/.claude/settings.json` beside these is not yet checked;
  Cursor's transcript names no model, so the Claude Code Stop hook would find
  no edits there to check.
