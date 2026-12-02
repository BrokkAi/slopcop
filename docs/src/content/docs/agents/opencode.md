---
title: OpenCode and Kilo Code
description: "How opencode finds the SlopCop skill, the plugin that runs its Stop hook and push gate, what a check run inside an OpenCode session reads from its database, and why Kilo Code CLI sends no session yet."
sidebar:
  order: 4
---

## The skill

`slopcop init` installs the shared skill once under `~/.agents/skills/`.
opencode can also read repository-local `.agents/skills` and `.claude/skills`;
SlopCop no longer writes those project copies during setup. Ask it to check its
change, or add the usual line to your project's `AGENTS.md`; the first check
adds the repository to your workspace (`slopcop enable` does that up front, if
you prefer):

```text
Run `slopcop check --if-enabled` before you finish and fix what it reports.
```

## The Stop hook and push gate

OpenCode runs hooks only as JavaScript plugins, not shell commands. So
`slopcop init`, when `~/.config/opencode` (or `$XDG_CONFIG_HOME/opencode`)
exists, writes a plugin of SlopCop's own to `plugins/slopcop.js` there, which
OpenCode loads at its next start without asking. It leaves your own plugins and
`opencode.json` alone, and `slopcop init --remove-hooks` deletes only that
file. A `slopcop.js` there that SlopCop did not write is left as it is, and
init says so.

The plugin is a thin shim: each thing it does is `slopcop` reading a payload on
stdin.

- **When a session goes idle** (OpenCode's `session.idle` event), it runs
  `slopcop hook opencode`, the same [Stop hook](/agents/stop-hook/) the other
  harnesses run. New findings in files the session wrote go back to the agent
  as a new message in its session, so it carries on and fixes them, at most
  twice in a row. Anything for you, such as findings that remain after that,
  shows as a toast. A subagent's session is left to the session that started
  it, whose stop checks the subagent's edits.
- **Before the `bash` tool or a GitHub MCP tool that pushes or opens a pull
  request runs**, it runs `slopcop gate --hook opencode`, the same
  [push gate](/agents/stop-hook/), and an unchecked push fails with the gate's
  reason.
- **In the agent's shell commands** it sets `OPENCODE_SESSION_ID`, which
  OpenCode 1 does not, so a check the agent runs reads the session below.

A `slopcop` that is missing or fails lets the agent stop and the tool run.
`slopcop doctor` reports whether the plugin is installed.

:::note
Checked live with OpenCode 1.18.26: a held stop came back to the agent as a
message in its session, with its agent, model and variant, the next stop let
it go, a subagent's stop was left to its parent, and a blocked push failed
with the gate's reason, which the agent read. The toast was not seen: the
check ran against `opencode serve`, which has no TUI. OpenCode 2 (`Plugin.define`)
runs no OpenCode 1 plugins, so it is not covered yet.
:::

## What the CLI reads from the session

OpenCode 2 names its session in the commands its agent runs
(`OPENCODE_SESSION_ID`); in OpenCode 1, the released line, SlopCop's plugin
adds it. A check run there, or the Stop hook, opens OpenCode's database read-only,
`opencode.db` under `$XDG_DATA_HOME/opencode` or `~/.local/share/opencode` (or
the one `OPENCODE_DB` names), and reads, for the session and its subagents'
sessions:

- the OpenCode version that created the session;
- each `edit`, `write` and `patch` (OpenCode 1: `apply_patch`) tool call that
  completed, and the files it wrote. A failed call is not counted, a patch's move counts as writing its
  destination, and a delete writes nothing;
- the model of the step that made the call, and its variant as the effort.
  The `default` variant names no effort, so none is sent.

It reads only those fields, never the conversation, a tool's other input, or a
file's contents, and sends the harness, its version, the session id as an
opaque identifier, and each model and effort with the repository-relative files
it wrote. This is analytics only and never decides a check. `slopcop --verbose`
prints it.

:::note
The OpenCode 1 layout was checked against a live 1.18.26 session, its
subagent's included. The OpenCode 2 layout was built from its source and read
back from a 2.1.2 database, but not checked from inside a live session. If a
check from OpenCode sends no models, `slopcop --verbose` shows what it found.
:::

## Kilo Code CLI

Kilo Code CLI, a fork of opencode, reads the skill from the repository's
`.agents/skills` and `.claude/skills` too, so the skill and the `AGENTS.md`
line above work there. A skill of the same name in one of Kilo's own
configuration directories, such as `~/.kilo/skills`, takes its place. A check run in it sends nothing
about the session yet: Kilo does not name its session in the commands its agent
runs, so the CLI cannot tell which session in its database is the one running
the check.
