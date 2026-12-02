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

`--plan` sends nothing. It prints how many files are in scope, where the
bytes are by extension and by top-level directory, and the slices the audit
would send:

```text
Audit plan at 71f76b17ba29: 344 files, 3.5 MiB, in 9 checks. Nothing was sent.
Each slice holds at most 300 files and 512.0 KiB.

By top-level directory:
  internal                        234 files    2.6 MiB  exclude with "internal/**"
  docs                             75 files  709.9 KiB  exclude with "docs/**"
  ...

Slices:
  01-docs                                          32 files  435.7 KiB
  02-docs                                          60 files  407.2 KiB
  03-internal                                      27 files  141.2 KiB
  ...
```

Every slice is one hosted check, billed like any other, so the number of
checks is what the audit costs. See [Credits](/account/credits/).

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
  "docs/**",
  "tests/fixtures/**",
  "third_party/**",
]
```

The audit reads `.slopcop/config.toml` from the working tree, so an edit you
have not committed yet already counts: run `--plan` again and the excluded
files and the number of checks change. An excluded path is checked by no
rule, including the ones that find secret-like strings. Never exclude
production source or its tests to save a check; audit it in stages instead.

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
limit is split one level deeper, and small ones share a slice.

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
covers.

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
then names the slices that are left. Run the rest by name:

```console
slopcop audit --slice 09-internal
```

A slice name belongs to one plan. `--slice` finds it only when the paths,
`--modules`, `--exclude`, `--max-bytes` and `--max-files` are the same as
when it was planned.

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
| `status` | `findings`, `failed`, `incomplete`, `pending` or `clean`, for the slices sent |
| `scope` | What the whole plan audits (`files`, `bytes`) and what it leaves out: `excludedFiles`, `skippedFiles`, and `skipped`, the largest of those with the reason |
| `summary.checks`, `summary.planned` | Checks sent by this run, and checks the whole audit takes |
| `summary.newFindings` | Findings across the slices sent |
| `summary.incomplete`, `summary.failed`, `summary.pending` | Slices that did not answer in full. A slice with findings and an unanswered rule counts as incomplete too |
| `summary.notStarted` | Pending slices the service rate-limited until `--timeout` ran out, so they never started. Send each again with `--slice` |
| `slices[]` | One entry per check: `name`, `modules`, `files`, `bytes`, `exit`, `status`, and `report`, the same document `slopcop check --format json` prints |
| `remaining` | The names of the slices not sent yet |

`--fail-on` defaults to `never`, so findings do not change the exit code:
they are what an audit is for. The exit is `0` when every slice sent answered
in full, `2` when one ended incomplete or failed, `3` when one is still
running, and `4` when the service refused and a person must act. Pass
`--fail-on` to exit `1` on findings. Never read an audit as clean while
`remaining` is not empty or a slice did not complete.

Findings are listed with `definite` certainty by default; `--certainty all`
adds `possible` and `heuristic` ones. Act on them as on any check's: fix the
real ones as ordinary changes, and run `slopcop ignore <id>` for a false
positive. An ignore made from an audit holds for later checks of that code.

## Let an agent run it

The `slopcop-audit` [skill](/agents/skill/) takes an agent through the whole
of it: proposing what to exclude as a `.slopcop/config.toml`, proposing a
module map, agreeing the cost, running the audit, and triaging every finding
into a fix plan.

An agent that cannot run the CLI, such as one inside an app builder, audits
through the [MCP `audit` tool](/agents/app-builders/#audit-existing-code)
instead. It plans in the service and runs one slice per call, for GitHub
repositories.
