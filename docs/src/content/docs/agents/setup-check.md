---
title: Checking your setup
description: "slopcop doctor reports whether each agent on this machine has SlopCop's skill, Stop hook and push gate, what to run when something is missing, and which leftovers from per-repository releases a checkout still holds."
sidebar:
  order: 7
---

`slopcop init` installs SlopCop once per user: the skill, the Stop hook and
the push gate for every agent harness it finds. Most of the time that is
enough. The setup can still have gaps: an agent installed after init ran, a
hook removed by hand, Codex hooks not yet trusted, or an old checkout that
still holds files from the per-repository releases. `slopcop doctor` shows
which of these apply.

```console
slopcop doctor                 # anywhere; in a checkout it also looks for leftovers
slopcop doctor --format json   # for an agent or a script
```

Doctor reads local files only. It sends nothing, probes no reviewer, and
changes nothing, so an agent can run it at the start of a session without
asking.

## What it reports

For Claude Code, Codex, Grok, Copilot CLI, the Grok Build desktop app (formerly Cursor) and OpenCode, when the harness is installed here, doctor
reports whether the `slopcop` skill, the Stop hook and the push gate are each
present. It then gives one of three states:

| State | Meaning |
| --- | --- |
| `ready` | every installed harness has all three |
| `not_installed` | nothing is installed; init has not run for this user |
| `incomplete` | something is missing, such as a harness installed after init or a hook removed by hand |

When something is missing, doctor names it and suggests `slopcop init`. Init
only adds SlopCop's own entries and leaves everything else in each file alone.
`--no-skill` or `--no-hooks` installs just one half, and `--no-reviewers` skips
the reviewer probe, which sends each reviewer a short prompt. Doctor mentions
the probe when no reviewers are configured yet.

Two more lines, `Login:` and `Reviewers:` (`login` and `reviewers` in JSON),
say whether a login is stored on this machine and how many AI reviewers are
set up. With no reviewers a check runs the rules without the AI review, which
is most of what SlopCop finds in a language the rules cover little of: sign in
to Claude Code, Codex or GitHub Copilot, then run `slopcop init`. Neither line
changes the state, and doctor does not ask the service whether the login is
still good.

With no harness installed, doctor checks only the shared `~/.agents/skills`
skill that opencode, Cursor and other agents read.

The state counts the `slopcop` skill only. A note names any other bundled
skill, such as `slopcop-audit`, that is not in a skills directory holding the
rest. A skill added by a release since init ran is installed by the next
`slopcop check`, and the note says so. One that was removed is left out by
updates, and `slopcop init` installs it again. Neither makes the setup
`incomplete`.

## Codex trust

Codex runs a new or changed user-level hook only after you trust it with
`/hooks`. That trust is not visible in any file doctor can read. So whenever
the Codex hooks are installed, doctor reminds you to trust them, rather than
calling them working.

## Leftovers from per-repository releases

Earlier releases wrote hooks into `.claude/settings.local.json` and
`.codex/hooks.json`, and skills into `.agents/skills` and `.claude/skills`, in
each checkout. Run inside a checkout, doctor lists any that remain under
`legacy`. `slopcop init` in that checkout removes them, as does the checkout's
old hook the next time it runs the upgraded binary. Tracked files are never
listed or removed.

## Files doctor cannot read

A settings file that is not valid JSON, or that you have no permission to read,
may still hold a hook. Doctor names each one in a note, in the user-level
directories, OpenCode's `plugins/slopcop.js` included, and in the checkout. It
counts the hooks in a user-level file it cannot read as missing. `slopcop init`
prints what is wrong with the file. SlopCop never rewrites or deletes a file it
cannot read, so fix it by hand and run the command again.

## Coverage

| Harness | What doctor checks |
| --- | --- |
| Claude Code | skill in `~/.claude/skills`, Stop hook and push gate in `settings.json` |
| Codex | skill in `~/.agents/skills` or `CODEX_HOME/skills`, Stop hook and push gate in `hooks.json`; trust is not visible |
| Grok | skill in `~/.agents/skills`, Stop hook and push gate in `hooks/slopcop.json` |
| Copilot CLI | skill in `~/.agents/skills`, Stop hook and push gate in `settings.json` under `COPILOT_HOME` or `~/.copilot` |
| Grok Build desktop (formerly Cursor) | skill in `~/.agents/skills`, Stop hook (with its `afterFileEdit` edit recorder) and push gate in `~/.cursor/hooks.json` |
| OpenCode | skill in `~/.agents/skills`, Stop hook and push gate in the plugin `plugins/slopcop.js` under `$XDG_CONFIG_HOME/opencode` or `~/.config/opencode` |
| Kimi Code, others | the shared skill only; hooks for these are set up by hand |

Hooks deployed through managed settings (see [Managed rollout](/agents/managed-rollout/))
live outside these files, so doctor reports them as missing.
