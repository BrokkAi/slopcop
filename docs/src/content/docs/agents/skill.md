---
title: The agent skill
description: "The bundled SlopCop skills, where init installs them, how a release updates them and installs a new one, and local edit backups."
sidebar:
  order: 6
---

The `slopcop` binary carries the agent skill that teaches a coding agent how to
run slopcop: when to check, which flags matter, how to read the report, what
each exit code means, and what to do about every service error code. It is the
file at
[`skills/slopcop/SKILL.md`](https://github.com/BrokkAi/slopcop/blob/master/skills/slopcop/SKILL.md)
in the repository, with a small `agents/openai.yaml` beside it that gives Codex
the skill's display name and default prompt.

The binary also carries a second skill, `slopcop-audit`, at
[`skills/slopcop-audit/SKILL.md`](https://github.com/BrokkAi/slopcop/blob/master/skills/slopcop-audit/SKILL.md).
It audits the code already in a repository, once, when an existing codebase
starts using SlopCop. It drives
[`slopcop audit`](/checks/audit-existing-code/):

- **It writes `.slopcop/config.toml` first.** Before it sends anything, it
  reads the audit plan and sorts the codebase into the
  [three scopes](/checks/false-positives/#the-three-scopes). Production code
  and its tests stay in the code review scope. Documentation goes to the
  non-code review scope, where no rule checks it and the reviewers read it
  as prose. Examples and demos, benchmarks and experiments with their
  output, fixtures, binaries, generated and vendored code, and large data
  files are ignored always. It shows you
  the file and takes your edits, and leaves it uncommitted for you to commit.
- **It proposes a module map** when the repository has none and the audit is
  large, so slices follow the architecture. You can check it in as
  `.slopcop/audit-modules.json`.
- **It tells you the cost before it sends anything.** Every slice is one
  hosted check, and the whole audit counts as one
  [change](/account/credits/#what-a-change-counts) of the branch, sized by its
  largest slice. When SlopCop reports your login's own workspace's plan, the
  agent says about how many changes the audit comes to and how many are left
  this month, and waits for your yes. A run sends at most eight.
- **It triages each finding** as real, with a failure scenario and a fix
  sketch; a false positive; low value; or unsure.
- **It is careful with ignores.** It ignores only false positives it has read
  and confirmed, never a definite security finding, and proposes turning a
  noisy rule off for a set of paths instead of ignoring finding by finding.

It ends with a report and a fix plan, and never fixes code itself. It is not a
recurring job: after the audit, each change is checked as it is made.

## Build or adopt

A third skill, `slopcop-build-or-adopt`, at
[`skills/slopcop-build-or-adopt/SKILL.md`](https://github.com/BrokkAi/slopcop/blob/master/skills/slopcop-build-or-adopt/SKILL.md),
works before any code is written. An agent asked to build something tends to
build it, even when a maintained library, open-source project or hosted
service already does the job. A developer knows to ask whether one exists; this
skill has the agent ask on your behalf.

The agent loads it when it plans a new feature, subsystem, integration or
internal tool. Most of the time it then says nothing. It speaks up when the
work is a solved problem, such as sign-in, payments, dashboards or job queues,
or large enough to become something you have to run, and a specific candidate
fits:

- **It checks before it names anything.** The candidate must exist under that
  exact name, be maintained, and carry a licence that allows your use. Models
  make up package names, and attackers register them.
- **It says it once, briefly.** One line in the plan, or one option in a
  multiple-choice question, with a recommendation. It may recommend building.
- **It compares on request.** Ask, and it lays out fit, effort, cost to own
  and risk for building against at most two candidates.
- **It asks before anything you would have to pay for, run or trust with
  data.** A hosted service, a separate tool, or a restrictive licence waits
  for your yes. An ordinary library it has checked is named in one line and
  used; what the project already depends on needs no mention.

The skill runs no check, sends nothing to SlopCop and counts no change.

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

## What it tells an agent

For hosted static checks, a check of a repository the workspace has never added
adds it, so the skill does not stop to ask. Local review in `ai` mode does not
need a repository in the workspace. Before an automatic check it uses `slopcop
check --if-enabled`, which skips only the static half when the workspace has
disabled the repository. Local review still runs in default `both` mode. It
never turns a disabled repository back on; that is a step a person takes.

## Where it goes

Run `slopcop init` once for the machine. It installs the skills in the
user-level directories each installed harness reads and names what it did:

| Location | Harness |
| --- | --- |
| `~/.agents/skills/slopcop/`, `~/.agents/skills/slopcop-audit/`, `~/.agents/skills/slopcop-build-or-adopt/` | Codex, Grok and other agents |
| `~/.claude/skills/slopcop/`, `~/.claude/skills/slopcop-audit/`, `~/.claude/skills/slopcop-build-or-adopt/` | Claude Code and other agents |

Init leaves tracked targets alone. When run inside a checkout, it removes the
skills, hooks and `.git/info/exclude` entries from the earlier per-repository
releases. Other checkouts migrate themselves the first time their existing hook
runs the upgraded binary. An existing skill is left alone when init runs again.
`slopcop init --no-skill` skips the install and any update of it.

A skill added in a later release reaches a machine that ran init before it
shipped without init run again: the first check of that release installs it
next to the skills already there. See
[How it stays current](#how-it-stays-current).

## How it stays current

A check updates skill copies already present, rewriting one that differs from
the skill bundled into the binary. This keeps existing copies aligned with the
version of slopcop that runs. Each install records the version that wrote it,
and what each file held, in `.slopcop-skill.json` in the skill folder.

A check also installs a skill that is new in its release. It does so in each
user-level directory above that already holds one of the skills, so a machine
set up before the skill shipped gets it on the first check after the upgrade:

```text
slopcop: installed the slopcop-build-or-adopt skill at ~/.claude/skills/slopcop-build-or-adopt: slopcop has added it since the skills here were installed. Read its SKILL.md to see when to use it. Release notes: https://github.com/BrokkAi/slopcop/releases/tag/v0.0.30
```

`slopcop update` does the same as soon as it has updated, and when slopcop is
already up to date.

A check installs nothing else:

- A directory with none of the skills stays empty. That covers a machine where
  init never ran or ran with `--no-skill`. `slopcop login` installs no skill.
- A skill you removed stays removed. Each skills directory has a
  `.slopcop-skills.json` that records the skills it has been offered, so a
  skill missing from a directory that was offered it is taken as removed, not
  as new. `slopcop init` puts it back.
- Copies in a checkout from the per-repository releases are updated, and none
  is added. A user-level copy that the checked repository tracks, as in a home
  directory kept in Git, is left as it is, and no skill is added next to it.
- Codex reads `~/.agents/skills`, so a Codex-specific copy under
  `CODEX_HOME/skills` is updated and no skill is added there.

[`slopcop doctor`](/agents/setup-check/) names a skill that is missing next to
the others, and whether a check will install it.

Only a release build (`vX.Y.Z`) updates or installs on a check. A development
build or a pre-release leaves installed copies alone, so only `slopcop init`
installs its skill, and the next release's check replaces that copy like any
older one.

An update names the version it replaces, the new one, and the files that
changed:

```text
slopcop: updated the slopcop skill at .claude/skills/slopcop from v0.0.9 to v0.0.10 (changed: SKILL.md). Reread it if you loaded the old one.
```

It removes the files the new skill no longer has. A check's `json` and `sarif`
reports carry the same update under `skillUpdated`, so an agent that ran the
check knows its loaded copy of the instructions is out of date and rereads
`SKILL.md` before acting on the report. A newly installed skill is listed
there too, as an entry with no `from`, so the agent learns the skill exists
and where to read it.

## Local edits are kept

A skill with local edits, one that matches neither its record nor any release,
is copied first to `skill-backups/<harness>-<time>` next to the slopcop
configuration, outside every skills directory so no harness loads it as a
second skill, and the notice says where. If you want to keep your own version
of the instructions, put it in a skill with another name; the `slopcop` skill
directory is managed by the CLI.
