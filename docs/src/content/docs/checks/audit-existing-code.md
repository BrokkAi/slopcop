---
title: Audit existing code
description: "Check the code already in a repository with slopcop audit, once, when an existing codebase starts using SlopCop. How it is split into check-sized slices, what it costs, and how to keep docs, scratch files and generated output out of it."
sidebar:
  order: 9
---

A check reports findings on the lines a change writes, so the first check of
an existing codebase says nothing about the code that was already there.
`slopcop audit` covers that code. It names files instead of a change: each
one is checked as it stands, and every line counts as written, so its
findings are listed as new.

Use it once, when a repository that already has code starts using SlopCop.
After that, each change is checked as it is made, by `slopcop check`, the
[Stop hook and push gate](/agents/stop-hook/) and
[pull request checks](/checks/pull-requests/). An audit of code those already
checked finds nothing more, so it is not something to schedule.

An audit uses the same hosted check as everything else. It is not a separate
scan: it sends ordinary check requests that name files, runs the same rules,
and its findings and ignores are the ones later checks see.

## See the plan first

```console
slopcop audit --plan
```

`--plan` sends no check. It prints how many files are in scope, the workspace
the checks would count against and, for the login's own workspace, what
they would cost it, where the bytes are by extension and by
top-level directory, and the slices the audit would send:

```text
Audit plan at 71f76b17ba29: 344 files, 3.5 MiB, in 8 checks. No check was sent.
Workspace: "Acme" (0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54), chosen by this checkout's mapping (`slopcop workspace map`). Each slice is one check. On the workspace's plan an audit counts as one change of the branch it runs on, however many slices it sends: its largest slice (512.0 KiB) sets the size and every 8 checks after the first 8 count once more, so on a branch not checked before 8 checks come to at most about 3 changes. The workspace has 112 of its 150 changes left this period, until 2027-01-01.
Each slice holds at most 300 files and 512.0 KiB.

By top-level directory:
  internal                        234 files    2.6 MiB  exclude with "internal/**"
  docs                             75 files  709.9 KiB  exclude with "docs/**"
  ...

Slices:
  01-docs-src                                      32 files  505.7 KiB
  02-internal-gitx-and-internal-attribution        72 files  506.6 KiB
  03-internal-cli                                  23 files  507.3 KiB
  ...
```

A slice is named for the module, or the directory two levels deep, that
holds most of its bytes, and for the next one too when the first holds less
than half. With a login, the plan asks the service the workspace's name and
what its plan has left; that request costs nothing.

Every slice is one hosted check, but the audit counts toward the workspace's
[plan](/account/credits/) as one change of the branch it runs on (on the
default branch, with that day's pushes), however many slices it sends. Every
slice is checked against the same commit, so its largest slice sets the size:
half a change under about 2 KB of analysed text, otherwise one change per
started 250 KB. Every 8 slices after the first 8 count once more. For the login's own workspace, the plan says about
how many changes that comes to at most on a branch not checked before, and
how many the workspace has left this month. On a branch checked before, its
earlier checks can bring the next block of 8 sooner, so count one more. For
another workspace, or when the service does not say, the plan
gives the number of checks only.

When the workspace has used its changes and has no change credits it may
spend, the service refuses the slices that would add to the audit's change;
when its plan is paused, it refuses every slice: `slopcop audit` fails them with `insufficient_credits` and
exits `4`, so a person decides before the audit goes on. See
[Plans](/account/credits/#when-the-changes-run-out).

## Leave out what no rule should check

An audit should see production code and the tests for that code, and
nothing else. A repository that is new to SlopCop usually tracks a lot
more: examples and demos, benchmarks and experiments, documentation and its
snippets, fixtures and recorded data, generated output, vendored code,
scratch notes. Example and demo code is the noisiest of these. It is written
to make one point, so it skips error handling and hardcodes keys and URLs on
purpose, and every finding in it is noise. Decide what to leave out before
the audit, since each megabyte of it is another check.

- **For good.** List the paths under `[check]` in `.slopcop/config.toml`.
  No rule checks them again, in an audit or in any later check. Each row of
  the plan's directory table gives the line that would exclude it. See
  [Exclude paths from checks](/checks/false-positives/#exclude-paths-from-checks).
  This is the place for everything above: it is noise in every later check
  too.
- **For this audit only.** Pass `--exclude <pattern>`, in the same gitignore
  syntax. Use it for production code you mean to audit in a later stage.

```toml
[check]
# Only production code and its tests are checked.
exclude = [
  "examples/**",
  "benchmarks/**",
  "docs/src/content/**",
  "tests/fixtures/**",
  "third_party/**",
]

[review]
# The reviewers still read the documentation, as prose.
non_code = ["docs/src/content/**"]
```

A path under `[check] exclude` is ignored by both halves of every later
check. Documentation is worth more than that: list it under
`[review] non_code` too, and the local reviewers read it as prose whenever a
change touches it, to catch a guide that no longer matches the code. See
[The three scopes](/checks/false-positives/#the-three-scopes).

Keep what the product ships in scope, whatever its extension: a prompt,
rubric or template the code embeds, a skill or config file it installs, and
the code of a documentation site you deploy. Exclude a docs site's content,
not the site, and prefer `/README.md` to `*.md`. The plan warns when an
excluded file is embedded by code it keeps (a Go `//go:embed`, a Rust
`include_str!` or `include_bytes!`, or a bundler's `?raw` import) and lists
them under `embeddedExcluded` in JSON. Tests that embed their fixtures are
not warned about.

The audit reads `.slopcop/config.toml` from the working tree, so an edit you
have not committed yet already counts: run `--plan` again and the excluded
files and the number of checks change. An excluded path is checked by no
rule, including the ones that find secret-like strings. Never exclude
production source or its tests to save a check; audit it in stages instead.

An audit runs the static check only, so it treats a path in the
[non-code review scope](/checks/false-positives/#the-three-scopes) like any
other excluded path: no slice holds it. Its documentation is reviewed when a
change touches it.

An audit also leaves out, on its own, what `.bifrostignore` excludes, binary
files, files the repository's attributes mark `linguist-generated` or
`linguist-vendored`, files over 500,000 bytes, and SlopCop's own files under
`.slopcop/`. The plan counts them.

## Slices

The service holds one check to 2,000 files and 4 MiB of source, shared with
any change the check carries. A slice is smaller by default, 300 files and
512 KiB, because each rule still has to finish inside its own time limit, and
a check that runs out of time answers `incomplete`. `--max-files` and
`--max-bytes` change the size of a slice: a larger one costs fewer checks and
is more likely to leave rules unanswered.

Without a module map, files are grouped by directory. A directory over the
limit is split one level deeper, and small ones share a slice. A small group
fills the room an earlier slice left, and when cutting groups at file
boundaries saves a check, the audit does that instead.

A module map makes the slices follow the architecture instead. Commit it as
`.slopcop/audit-modules.json`, or pass a file with `--modules`:

```json
{"modules": [
  {"name": "billing", "description": "Credits, webhooks and invoices; money moves here.",
   "paths": ["server/src/billing/**", "client/app/billing/**"]}
]}
```

`paths` are directory prefixes, or globs in which `*` also crosses `/`. A file
belongs to the first module that matches it, and slices follow the order of
the map, so list the riskiest modules first. Each slice says which modules it
covers. A map costs about the same number of checks as slicing by
directory: a slice that a module leaves part empty takes files from later
modules. The plan
lists the files no module matches under `unmapped`.

## Run it

```console
slopcop audit                       # the whole repository
slopcop audit server/src/billing    # one directory
slopcop audit --format json
```

The repository has to be added to the workspace first, with `slopcop enable`.
A single check adds a repository on its own; an audit does not, because it
sends several billed checks.

A run sends at most 8 checks (`--max-checks`), two at a time (`--parallel`),
then names the slices that are left. Send the next ones with `--rest`, which
sends the slices no earlier run sent, in plan order, up to `--max-checks`, or
rerun one by name with `--slice`:

```console
slopcop audit --rest
slopcop audit --slice 09-internal
```

A slice name belongs to one plan. `--slice` finds it only when the paths,
`--modules`, `--exclude`, `--max-bytes` and `--max-files` are the same as
when it was planned.

The CLI remembers, on this computer, which slices earlier runs sent and the
service answered. A run names those under `sentEarlier` and leaves them out of
`remaining`, and the plan marks each with when it was sent. A slice whose
files changed since, or a run with another policy selection, counts as never
sent. A slice still running when the run ends counts as sent; collect its
result with `--slice`.

A finding's `id` is new in every check, so a rerun of a slice gives its
findings new ids; ignores carry over. Its `commentKey` stays the same across
checks: use it to match findings between reports, and the latest `id` to
ignore one.

An audit reads the files as the working tree has them, against a base commit
the service can fetch, like a check. Audit a pushed, clean checkout. An
uncommitted change is sent with every slice and comes out of each slice's
budget.

An audit runs the hosted check alone. It starts no local review, and it never
approves a tree for push.

## The result

The human report prints each slice's check report under its name, then one
line for the whole audit. `--format json` prints:

| Field | Meaning |
| --- | --- |
| `status` | `findings`, `failed`, `incomplete`, `pending` or `clean`, for the slices sent; `nothing_sent` when `--rest` found every slice sent by earlier runs, which says nothing of their results |
| `workspace` | The workspace the checks counted against: `id`, `name`, the `source` that chose it, and, for the login's own workspace, `changes`: its plan and what is left of it this month. The plan's JSON also has `changesEstimate`, about the most the whole audit counts, in changes |
| `scope` | What the whole plan audits (`files`, `bytes`) and what it leaves out: `excludedFiles`, `skippedFiles`, and `skipped`, the largest of those with the reason |
| `summary.checks`, `summary.planned` | Checks sent by this run, and checks the whole audit takes |
| `summary.newFindings` | Findings across the slices sent |
| `summary.incomplete`, `summary.failed`, `summary.pending` | Slices that did not answer in full. A slice with findings and an unanswered rule counts as incomplete too |
| `summary.notStarted` | Pending slices the service rate-limited until `--timeout` ran out, so they never started. Send each again with `--slice` |
| `slices[]` | One entry per check: `name`, `modules`, `files`, `bytes`, `exit`, `status`, and `report`, the same document `slopcop check --format json` prints |
| `remaining` | The names of the slices no run has sent yet |
| `sentEarlier` | The names of the slices this run did not send because an earlier run did |

`--fail-on` defaults to `never`, so findings do not change the exit code:
they are what an audit is for. The exit is `0` when every slice sent answered
in full, `2` when one ended incomplete or failed, `3` when one is still
running, and `4` when the service refused and a person must act. Pass
`--fail-on` to exit `1` on findings. Never read an audit as clean while
`remaining` is not empty or a slice did not complete.

Findings are listed with `definite` certainty by default; `--certainty all`
adds `possible` and `heuristic` ones. Act on them as on any check's: fix the
real ones as ordinary changes, and run `slopcop ignore <id> --reason "..."`
for a false positive. An ignore made from an audit holds for later checks of that code.

## Let an agent run it

The `slopcop-audit` [skill](/agents/skill/) takes an agent through the whole
of it: sorting the codebase into the
[three scopes](/checks/false-positives/#the-three-scopes) as a
`.slopcop/config.toml` (production code and its tests to check, documentation
for the reviewers to read as prose, and the rest to ignore), proposing a
module map, agreeing the cost, running the audit, and triaging every finding
into a fix plan.

An agent that cannot run the CLI, such as one inside an app builder, audits
through the [MCP `audit` tool](/agents/app-builders/#audit-existing-code)
instead. It plans in the service and runs one slice per call, for GitHub
repositories.
